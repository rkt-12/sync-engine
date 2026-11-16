package sync

import (
	"time"

	"sync-engine/internal/metrics"
)

// Metrics are the instruments the room and server record into. Every
// field may be nil (a nil instrument ignores updates), so a room built
// without WithMetrics, as in most tests, behaves exactly as before.
type Metrics struct {
	// Operations a client sent, by outcome: accepted (persisted and applied),
	// duplicate (already applied: a retry), rejected (failed validation, e.g.
	// a parent the room has not seen), error (the database or the replica failed).
	Operations *metrics.CounterVec // label: result
	// PersistSeconds is the time to append one operation to the log.
	PersistSeconds *metrics.Histogram
	// Broadcasts are messages handed to each other client in a room, by
	// kind (operation or ephemeral) and result (sent, or dropped because the
	// client's send buffer was full).
	Broadcasts *metrics.CounterVec // labels: kind, result
	// Cursors are cursor updates from clients: relayed to the room, or throttled.
	Cursors *metrics.CounterVec // label: result
	// Syncs are catch-ups the server answered: initial (the whole log) or incremental (after an offset).
	Syncs *metrics.CounterVec // label: kind
	// Snapshots are background snapshot writes, by result (saved or failed).
	Snapshots        *metrics.CounterVec // label: result
	SnapshotSeconds  *metrics.Histogram
	RoomOpenSeconds  *metrics.HistogramVec // label: source (snapshot or log)
	Reverts          *metrics.CounterVec   // label: result (applied, noop, error)
	ConnectionsTotal *metrics.Counter      // WebSocket connections that completed the join handshake
}

// NewMetrics registers the server's instruments on reg.
func NewMetrics(reg *metrics.Registry) *Metrics {
	return &Metrics{
		Operations:       reg.NewCounterVec("syncengine_operations_total", "Operations received from clients, by result.", "result"),
		PersistSeconds:   reg.NewHistogram("syncengine_operation_persist_seconds", "Time to append one operation to the log.", nil),
		Broadcasts:       reg.NewCounterVec("syncengine_broadcast_messages_total", "Messages sent to other clients in a room, by kind and result.", "kind", "result"),
		Cursors:          reg.NewCounterVec("syncengine_cursor_updates_total", "Cursor updates from clients, by result.", "result"),
		Syncs:            reg.NewCounterVec("syncengine_syncs_total", "Catch-up replies sent to joining clients, by kind.", "kind"),
		Snapshots:        reg.NewCounterVec("syncengine_snapshots_total", "Background snapshot writes, by result.", "result"),
		SnapshotSeconds:  reg.NewHistogram("syncengine_snapshot_save_seconds", "Time to write one snapshot.", nil),
		RoomOpenSeconds:  reg.NewHistogramVec("syncengine_room_open_seconds", "Time to rebuild a room's document, by what it recovered from.", nil, "source"),
		Reverts:          reg.NewCounterVec("syncengine_reverts_total", "Revert requests, by result.", "result"),
		ConnectionsTotal: reg.NewCounter("syncengine_connections_total", "WebSocket connections that completed the join handshake."),
	}
}

// RegisterGauges adds the live-state gauges for srv: open connections and open rooms.
func RegisterGauges(reg *metrics.Registry, srv *Server) {
	reg.NewGaugeFunc("syncengine_connections", "Open WebSocket connections.", func() float64 { return float64(srv.Connections.Count()) })
	reg.NewGaugeFunc("syncengine_rooms", "Open document rooms.", func() float64 { return float64(srv.Rooms.RoomCount()) })
}

// WithMetrics makes a room record into m.
func WithMetrics(m *Metrics) RoomOption {
	return func(r *DocumentRoom) {
		if m != nil {
			r.metrics = m
		}
	}
}

// since returns the seconds elapsed since start, for the histograms.
func since(start time.Time) float64 { return time.Since(start).Seconds() }
