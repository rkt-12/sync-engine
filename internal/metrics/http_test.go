package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestHTTPObserver_LabelsByRouteAndKeepsWebSocketsOutOfLatency(t *testing.T) {
	r := NewRegistry()
	observe := r.HTTPObserver()

	observe("GET", "GET /api/documents/{id}", 200, 20*time.Millisecond)
	observe("GET", "GET /api/documents/{id}", 404, 5*time.Millisecond)
	observe("GET", "/ws", 101, 3*time.Hour) // a session, not a latency
	observe("GET", "", 404, time.Millisecond)

	out := render(r)
	for _, want := range []string{
		`syncengine_http_requests_total{method="GET",route="GET /api/documents/{id}",status="200"} 1`,
		`syncengine_http_requests_total{method="GET",route="GET /api/documents/{id}",status="404"} 1`,
		`syncengine_http_requests_total{method="GET",route="/ws",status="101"} 1`,
		`syncengine_http_requests_total{method="GET",route="unmatched",status="404"} 1`,
		`syncengine_http_request_seconds_count{route="GET /api/documents/{id}"} 2`,
		`syncengine_http_request_seconds_count{route="unmatched"} 1`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, `syncengine_http_request_seconds_count{route="/ws"}`) {
		t.Error("a WebSocket session was recorded as a request latency")
	}
}

func TestRuntimeGaugesAreRegistered(t *testing.T) {
	r := NewRegistry()
	r.RegisterRuntime()
	out := render(r)
	for _, name := range []string{"go_goroutines ", "go_heap_alloc_bytes ", "go_gc_cycles_total "} {
		if !strings.Contains(out, name) {
			t.Errorf("missing %q in:\n%s", name, out)
		}
	}
}
