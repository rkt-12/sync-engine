package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"sync-engine/internal/crdt"
	"sync-engine/internal/history"
	"sync-engine/internal/store"
	"sync-engine/internal/sync"
)

// ---- fakes for the handler tests (no database) ----

type fakeDocs map[string]store.Document

func (f fakeDocs) GetDocument(_ context.Context, id string) (store.Document, bool, error) {
	d, ok := f[id]
	return d, ok, nil
}
func (f fakeDocs) ListDocuments(context.Context) ([]store.Document, error) {
	out := []store.Document{}
	for _, d := range f {
		out = append(out, d)
	}
	return out, nil
}
func (f fakeDocs) CreateDocument(_ context.Context, id, title string) error {
	f[id] = store.Document{ID: id, Title: title, CreatedAt: time.Unix(1700000000, 0).UTC()}
	return nil
}

// fakeLog is a log where entry i has sequence i+1: the text "abc" typed in order.
type fakeLog struct{ entries []store.HistoryEntry }

func typedLog(text string) *fakeLog {
	l := &fakeLog{}
	parent := crdt.ElementID(crdt.RootID)
	for i, ch := range text {
		id := crdt.Identifier{ClientID: 1, Counter: uint64(i + 1)}
		op := crdt.InsertOperation{
			OperationID: crdt.OperationID(id), DocumentID: "d1", ClientID: 1, LogicalClock: id.Counter,
			ParentElementID: parent, ElementID: crdt.ElementID(id), Value: ch,
		}
		l.entries = append(l.entries, store.HistoryEntry{Sequence: int64(i + 1), Operation: op, CreatedAt: time.Unix(1700000000, 0).UTC()})
		parent = op.ElementID
	}
	return l
}

func (l *fakeLog) LoadHistory(_ context.Context, _ string, after, upTo int64, limit int) ([]store.HistoryEntry, bool, error) {
	var out []store.HistoryEntry
	for _, e := range l.entries {
		if e.Sequence <= after || (upTo > 0 && e.Sequence > upTo) {
			continue
		}
		if len(out) == limit {
			return out, true, nil
		}
		out = append(out, e)
	}
	return out, false, nil
}
func (l *fakeLog) LatestSequence(context.Context, string) (int64, error) {
	return int64(len(l.entries)), nil
}

type fakeReverter struct {
	gotDoc string
	gotSeq int64
	result sync.RevertResult
	err    error
}

func (f *fakeReverter) Revert(_ context.Context, doc string, seq int64) (sync.RevertResult, error) {
	f.gotDoc, f.gotSeq = doc, seq
	return f.result, f.err
}

func testServer(docs fakeDocs, log *fakeLog, rev *fakeReverter) http.Handler {
	mux := http.NewServeMux()
	New(docs, log, nil, rev).Register(mux)
	return mux
}

func do(t *testing.T, h http.Handler, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var parsed map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &parsed) // lists are checked separately
	return rec, parsed
}

func TestAPI_CreateGetAndList(t *testing.T) {
	docs := fakeDocs{}
	h := testServer(docs, typedLog(""), &fakeReverter{})

	rec, body := do(t, h, "POST", "/api/documents", `{"id":"notes-1","title":"Notes"}`)
	if rec.Code != http.StatusCreated || body["id"] != "notes-1" || body["title"] != "Notes" {
		t.Fatalf("create = %d %v", rec.Code, body)
	}
	if rec, _ := do(t, h, "POST", "/api/documents", `{"id":"notes-1"}`); rec.Code != http.StatusConflict {
		t.Errorf("duplicate create = %d, want 409", rec.Code)
	}
	rec, body = do(t, h, "POST", "/api/documents", `{"title":"Untitled"}`)
	if rec.Code != http.StatusCreated || len(body["id"].(string)) != 16 {
		t.Errorf("create without id = %d %v, want a generated 16-character id", rec.Code, body)
	}

	rec, body = do(t, h, "GET", "/api/documents/notes-1", "")
	if rec.Code != http.StatusOK || body["latestSequence"] != float64(0) {
		t.Errorf("get = %d %v", rec.Code, body)
	}
	if rec, _ := do(t, h, "GET", "/api/documents/missing", ""); rec.Code != http.StatusNotFound {
		t.Errorf("get missing = %d, want 404", rec.Code)
	}

	rec, _ = do(t, h, "GET", "/api/documents", "")
	var list []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 2 {
		t.Errorf("list = %d documents (%v), want 2", len(list), err)
	}
}

func TestAPI_CreateValidatesInput(t *testing.T) {
	h := testServer(fakeDocs{}, typedLog(""), &fakeReverter{})
	for name, body := range map[string]string{
		"bad id chars":  `{"id":"a/b"}`,
		"leading dot":   `{"id":".hidden"}`,
		"too long":      `{"id":"` + strings.Repeat("x", 129) + `"}`,
		"unknown field": `{"id":"ok","admin":true}`,
		"not json":      `nope`,
	} {
		if rec, _ := do(t, h, "POST", "/api/documents", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
}

func TestAPI_HistoryPagination(t *testing.T) {
	docs := fakeDocs{"d1": {ID: "d1"}}
	h := testServer(docs, typedLog("abcde"), &fakeReverter{})

	_, body := do(t, h, "GET", "/api/documents/d1/history?limit=2", "")
	entries := body["entries"].([]any)
	if len(entries) != 2 || body["hasMore"] != true || body["nextAfter"] != float64(2) {
		t.Fatalf("page 1 = %v", body)
	}
	first := entries[0].(map[string]any)
	if first["sequence"] != float64(1) || first["type"] != "insert" || first["value"] != "a" {
		t.Errorf("first entry = %v", first)
	}

	_, body = do(t, h, "GET", "/api/documents/d1/history?after=4&limit=10", "")
	if len(body["entries"].([]any)) != 1 || body["hasMore"] != false {
		t.Errorf("last page = %v", body)
	}
	for _, q := range []string{"limit=0", "limit=5000", "limit=x", "after=-1"} {
		if rec, _ := do(t, h, "GET", "/api/documents/d1/history?"+q, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("?%s: status %d, want 400", q, rec.Code)
		}
	}
}

func TestAPI_VersionAtSequence(t *testing.T) {
	h := testServer(fakeDocs{"d1": {ID: "d1"}}, typedLog("hello"), &fakeReverter{})

	for seq, want := range map[string]string{"0": "", "2": "he", "5": "hello"} {
		rec, body := do(t, h, "GET", "/api/documents/d1/versions/"+seq, "")
		if rec.Code != http.StatusOK || body["text"] != want {
			t.Errorf("version %s = %d %v, want text %q", seq, rec.Code, body, want)
		}
	}
	if rec, _ := do(t, h, "GET", "/api/documents/d1/versions/6", ""); rec.Code != http.StatusNotFound {
		t.Errorf("version beyond the log = %d, want 404", rec.Code)
	}
	for _, bad := range []string{"-1", "abc", "1.5"} {
		if rec, _ := do(t, h, "GET", "/api/documents/d1/versions/"+bad, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("version %q = %d, want 400", bad, rec.Code)
		}
	}
}

func TestAPI_Revert(t *testing.T) {
	rev := &fakeReverter{result: sync.RevertResult{Appended: 3, LatestSequence: 8}}
	h := testServer(fakeDocs{"d1": {ID: "d1"}}, typedLog("hello"), rev)

	rec, body := do(t, h, "POST", "/api/documents/d1/revert", `{"toSequence":2}`)
	if rec.Code != http.StatusOK || body["appended"] != float64(3) || body["latestSequence"] != float64(8) {
		t.Fatalf("revert = %d %v", rec.Code, body)
	}
	if rev.gotDoc != "d1" || rev.gotSeq != 2 {
		t.Errorf("reverter called with (%q, %d), want (d1, 2)", rev.gotDoc, rev.gotSeq)
	}

	for name, b := range map[string]string{"missing": `{}`, "negative": `{"toSequence":-1}`, "wrong type": `{"toSequence":"2"}`} {
		if rec, _ := do(t, h, "POST", "/api/documents/d1/revert", b); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
	if rec, _ := do(t, h, "POST", "/api/documents/nope/revert", `{"toSequence":1}`); rec.Code != http.StatusNotFound {
		t.Errorf("revert of a missing document = %d, want 404", rec.Code)
	}

	rev.err = history.ErrBeyondLatest
	if rec, _ := do(t, h, "POST", "/api/documents/d1/revert", `{"toSequence":99}`); rec.Code != http.StatusNotFound {
		t.Errorf("revert beyond the log = %d, want 404", rec.Code)
	}
}

func TestAPI_InternalErrorsDoNotLeakDetails(t *testing.T) {
	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, nil)))
	defer slog.SetDefault(old)

	rev := &fakeReverter{err: os.ErrPermission}
	h := testServer(fakeDocs{"d1": {ID: "d1"}}, typedLog("a"), rev)
	rec, body := do(t, h, "POST", "/api/documents/d1/revert", `{"toSequence":0}`)
	if rec.Code != http.StatusInternalServerError || body["error"] != "internal error" {
		t.Errorf("= %d %v, want 500 with a generic message", rec.Code, body)
	}

	// The detail the client must not see is in the server log, with the request that caused it.
	var line map[string]any
	if err := json.Unmarshal(logged.Bytes(), &line); err != nil {
		t.Fatalf("no JSON log line for the internal error: %v (%q)", err, logged.String())
	}
	if line["level"] != "ERROR" || line["method"] != "POST" || line["path"] != "/api/documents/d1/revert" ||
		!strings.Contains(line["error"].(string), "permission") {
		t.Errorf("log line = %v", line)
	}
}

// ---- end to end against real Postgres: real stores, a real room ----

func TestAPI_EndToEndWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:postgres@localhost:5432/sync_engine_test?sslmode=disable"
	}
	pool, err := store.Connect(ctx, dsn)
	if err != nil {
		t.Skipf("skipping: no reachable test database: %v", err)
	}
	t.Cleanup(pool.Close)
	_, thisFile, _, _ := runtime.Caller(0)
	if err := store.Migrate(ctx, pool, os.DirFS(filepath.Join(filepath.Dir(thisFile), "..", "..", "migrations"))); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	docs, ops, snaps := store.NewDocumentStore(pool), store.NewOperationStore(pool), store.NewSnapshotStore(pool)
	rooms := sync.NewRoomManager(ops, time.Minute, sync.WithSnapshots(snaps, 1000), sync.WithHistory(ops))
	mux := http.NewServeMux()
	New(docs, ops, snaps, rooms).Register(mux)

	id := "api-e2e-" + time.Now().UTC().Format("20060102T150405.000000000")
	if rec, _ := do(t, mux, "POST", "/api/documents", `{"id":"`+id+`","title":"E2E"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}

	parent := crdt.ElementID(crdt.RootID)
	for i, ch := range "hello" {
		eid := crdt.Identifier{ClientID: 1, Counter: uint64(i + 1)}
		op := crdt.InsertOperation{
			OperationID: crdt.OperationID(eid), DocumentID: id, ClientID: 1, LogicalClock: eid.Counter,
			ParentElementID: parent, ElementID: crdt.ElementID(eid), Value: ch,
		}
		if _, err := ops.AppendOperation(ctx, op); err != nil {
			t.Fatal(err)
		}
		parent = op.ElementID
	}

	_, doc := do(t, mux, "GET", "/api/documents/"+id, "")
	latest := int64(doc["latestSequence"].(float64))
	if latest < 5 {
		t.Fatalf("latestSequence = %d", latest)
	}
	firstSeq := latest - 4 // sequence of "h"

	_, v := do(t, mux, "GET", "/api/documents/"+id+"/versions/"+itoa(firstSeq+1), "")
	if v["text"] != "he" {
		t.Errorf("version after two characters = %v, want he", v["text"])
	}

	rec, res := do(t, mux, "POST", "/api/documents/"+id+"/revert", `{"toSequence":`+itoa(firstSeq+1)+`}`)
	if rec.Code != http.StatusOK || res["appended"] != float64(3) {
		t.Fatalf("revert = %d %v", rec.Code, res)
	}

	_, v = do(t, mux, "GET", "/api/documents/"+id+"/versions/"+itoa(int64(res["latestSequence"].(float64))), "")
	if v["text"] != "he" {
		t.Errorf("current text after revert = %v, want he", v["text"])
	}
	_, v = do(t, mux, "GET", "/api/documents/"+id+"/versions/"+itoa(latest), "")
	if v["text"] != "hello" {
		t.Errorf("the old version is gone: %v, want hello (history must not change)", v["text"])
	}

	_, h := do(t, mux, "GET", "/api/documents/"+id+"/history?limit=100", "")
	if got := len(h["entries"].([]any)); got != 8 {
		t.Errorf("history has %d entries, want 5 typed + 3 revert", got)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(bytes.TrimSpace(b))
}
