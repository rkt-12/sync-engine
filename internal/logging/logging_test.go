package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestNew_LevelsAndFormats(t *testing.T) {
	var buf bytes.Buffer
	logger, err := New(&buf, "warn", "json")
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("hidden")
	logger.Warn("shown", "document_id", "d1", "seq", 7)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected only the warn line, got:\n%s", buf.String())
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("JSON format did not produce JSON: %v\n%s", err, lines[0])
	}
	if rec["msg"] != "shown" || rec["document_id"] != "d1" || rec["seq"] != float64(7) || rec["level"] != "WARN" {
		t.Errorf("record = %v", rec)
	}

	buf.Reset()
	text, _ := New(&buf, "debug", "text")
	text.Debug("hello", "k", "v")
	if !strings.Contains(buf.String(), "level=DEBUG") || !strings.Contains(buf.String(), "k=v") {
		t.Errorf("text output = %q", buf.String())
	}
}

func TestNew_RejectsUnknownSettings(t *testing.T) {
	if _, err := New(&bytes.Buffer{}, "loud", "text"); err == nil {
		t.Error("an unknown level was accepted")
	}
	if _, err := New(&bytes.Buffer{}, "info", "xml"); err == nil {
		t.Error("an unknown format was accepted")
	}
	if _, err := New(&bytes.Buffer{}, "", ""); err != nil {
		t.Errorf("empty settings should mean the defaults, got %v", err)
	}
}

// captureDefault routes the default logger to a buffer for one test.
func captureDefault(t *testing.T, level string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	logger, err := New(&buf, level, "json")
	if err != nil {
		t.Fatal(err)
	}
	old := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestAccessLog_RecordsMethodPathStatusAndDuration(t *testing.T) {
	buf := captureDefault(t, "info")
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}), nil)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/documents", nil))

	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("not one JSON line: %v\n%s", err, buf.String())
	}
	if rec["method"] != "POST" || rec["path"] != "/api/documents" || rec["status"] != float64(418) {
		t.Errorf("record = %v", rec)
	}
	if _, ok := rec["duration_ms"].(float64); !ok {
		t.Errorf("no numeric duration_ms in %v", rec)
	}
}

func TestAccessLog_DefaultsToStatus200AndQuietsHealthChecks(t *testing.T) {
	buf := captureDefault(t, "info")
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }), nil)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
	if buf.Len() != 0 {
		t.Errorf("a health check logged at info: %s", buf.String())
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	if !strings.Contains(buf.String(), `"status":200`) {
		t.Errorf("implicit 200 not recorded: %s", buf.String())
	}
}

// The middleware must not break WebSocket upgrades, which hijack the connection.
func TestAccessLog_LeavesWebSocketUpgradesWorking(t *testing.T) {
	buf := captureDefault(t, "info")
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(AccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte("hello"))
		conn.Close()
	}), nil))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatalf("WebSocket upgrade through AccessLog failed: %v", err)
	}
	defer conn.Close()
	if _, msg, err := conn.ReadMessage(); err != nil || string(msg) != "hello" {
		t.Fatalf("read = (%q, %v)", msg, err)
	}
	conn.Close()
	srv.Close() // waits for the handler, so the log line exists
	if !strings.Contains(buf.String(), `"status":101`) {
		t.Errorf("upgrade not logged as 101: %s", buf.String())
	}
}

func TestAccessLog_ObserverGetsTheMatchedRoutePatternNotTheRawPath(t *testing.T) {
	captureDefault(t, "info")
	type seen struct {
		method, route string
		status        int
	}
	var got []seen
	mux := NewMux()
	mux.HandleFunc("GET /api/documents/{id}", func(w http.ResponseWriter, r *http.Request) {})
	h := AccessLog(mux, func(method, route string, status int, _ time.Duration) {
		got = append(got, seen{method, route, status})
	})

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/documents/secret-doc-123", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/nope", nil))

	want := []seen{{"GET", "GET /api/documents/{id}", 200}, {"GET", "", 404}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("observed %+v, want %+v (a document id must never become a label)", got, want)
	}
}
