package logging

import (
	"context"
	"net/http"
)

type routeKey struct{}

// Mux is an http.ServeMux that tells AccessLog which route pattern served a
// request. The access log and the metrics must label requests by pattern
// ("GET /api/documents/{id}"), never by raw path: a path carries the
// document id, so labelling by path would create a time series per document.
//
// (http.Request.Pattern would give this, but needs Go 1.23 and go.mod says 1.22.)
type Mux struct{ *http.ServeMux }

func NewMux() *Mux { return &Mux{http.NewServeMux()} }

// HandleFunc registers h for pattern and records pattern as the route of requests it serves.
func (m *Mux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.ServeMux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if route, ok := r.Context().Value(routeKey{}).(*string); ok {
			*route = pattern
		}
		h(w, r)
	})
}

// withRouteSlot gives the request a place for the Mux to record its route.
func withRouteSlot(r *http.Request) (*http.Request, *string) {
	route := new(string)
	return r.WithContext(context.WithValue(r.Context(), routeKey{}, route)), route
}
