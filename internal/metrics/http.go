package metrics

import (
	"runtime"
	"time"
)

// wsRoute is the route pattern of the WebSocket endpoint. A WebSocket stays
// open for as long as the user does, so its "duration" is a session length,
// not a latency; it is counted as a request but kept out of the latency
// histogram, where it would swamp every real request.
const wsRoute = "/ws"

// HTTPObserver registers the HTTP request instruments and returns the
// function that records one finished request. route must be the matched
// route pattern (such as "GET /api/documents/{id}"), never the raw path:
// document ids in paths would otherwise create one time series each.
func (r *Registry) HTTPObserver() func(method, route string, status int, d time.Duration) {
	requests := r.NewCounterVec("syncengine_http_requests_total", "HTTP requests, by method, matched route and status.", "method", "route", "status")
	seconds := r.NewHistogramVec("syncengine_http_request_seconds", "HTTP request latency by matched route (WebSocket sessions excluded).", nil, "route")
	return func(method, route string, status int, d time.Duration) {
		if route == "" {
			route = "unmatched"
		}
		requests.With(method, route, statusString(status)).Inc()
		if route != wsRoute {
			seconds.With(route).Observe(d.Seconds())
		}
	}
}

func statusString(code int) string {
	b := [3]byte{byte('0' + code/100%10), byte('0' + code/10%10), byte('0' + code%10)}
	return string(b[:])
}

// RegisterRuntime adds basic Go runtime gauges: goroutines, live heap bytes and completed GC cycles.
func (r *Registry) RegisterRuntime() {
	r.NewGaugeFunc("go_goroutines", "Number of goroutines.", func() float64 { return float64(runtime.NumGoroutine()) })
	r.NewGaugeFunc("go_heap_alloc_bytes", "Bytes of allocated heap objects.", func() float64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return float64(m.HeapAlloc)
	})
	r.NewGaugeFunc("go_gc_cycles_total", "Completed garbage-collection cycles.", func() float64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return float64(m.NumGC)
	})
}
