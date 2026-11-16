package sync

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/gorilla/websocket"

	"sync-engine/internal/protocol"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	// TODO(Section 24, project brief): real origin validation before
	// production use. Accepting all origins is acceptable for local
	// development and the test suite, not for a deployed server.
	CheckOrigin: func(r *http.Request) bool { return true },
}

// joinDeadline bounds how long a newly-upgraded connection has to send
// its join_document message before the server gives up on it.
const joinDeadline = 10 * time.Second

// DocumentCreator is the subset of *store.DocumentStore this package
// depends on, satisfied structurally the same way Persister is. A join
// for a document ID that has never been seen before must not fail with
// an opaque foreign-key error the first time an operation is persisted
// -- so ServeWS ensures the document row exists before joining the
// room.
type DocumentCreator interface {
	CreateDocumentIfNotExists(ctx context.Context, id, title string) error
}

// Server ties together everything this package builds: it upgrades an
// HTTP request to a WebSocket connection, requires join_document as the
// first message, ensures the document exists, joins the corresponding
// DocumentRoom (creating it via RoomManager if needed), sends
// initial_sync, and then runs the connection's read/write pumps until
// it disconnects.
type Server struct {
	Connections *ConnectionManager
	Rooms       *RoomManager
	documents   DocumentCreator
}

// NewServer constructs a Server backed by persister and documents, with
// rooms torn down roomGracePeriod after becoming empty (see
// RoomManager).
func NewServer(persister Persister, documents DocumentCreator, roomGracePeriod time.Duration, roomOpts ...RoomOption) *Server {
	return &Server{
		Connections: NewConnectionManager(),
		Rooms:       NewRoomManager(persister, roomGracePeriod, roomOpts...),
		documents:   documents,
	}
}

// ServeWS is an http.HandlerFunc-compatible method that upgrades the
// request to a WebSocket connection and runs it to completion. Register
// it on whatever path your HTTP router uses for the sync endpoint (e.g.
// "/ws").
func (s *Server) ServeWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already wrote an appropriate HTTP error response
	}

	conn.SetReadDeadline(time.Now().Add(joinDeadline))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		conn.Close()
		return
	}

	env, err := protocol.Decode(raw)
	if err != nil || env.Type != protocol.TypeJoinDocument {
		if errEnv, buildErr := buildErrorEnvelope(errFirstMessageMustBeJoin); buildErr == nil {
			if data, encErr := protocol.Encode(errEnv); encErr == nil {
				conn.WriteMessage(websocket.TextMessage, data)
			}
		}
		conn.Close()
		return
	}

	client := NewClient(env.ClientID, conn)
	s.Connections.Register(client)

	ctx := r.Context()

	if err := s.documents.CreateDocumentIfNotExists(ctx, env.DocumentID, ""); err != nil {
		slog.Error("failed to ensure document exists", "document_id", env.DocumentID, "client_id", env.ClientID, "error", err)
		s.Connections.Unregister(client)
		client.Close("failed to join document")
		return
	}

	room, err := s.Rooms.GetOrCreateRoom(ctx, env.DocumentID)
	if err != nil {
		slog.Error("failed to join document", "document_id", env.DocumentID, "client_id", env.ClientID, "error", err)
		s.Connections.Unregister(client)
		client.Close("failed to join document")
		return
	}
	room.Join(client)
	room.metrics.ConnectionsTotal.Inc()

	go client.WritePump()

	if after := incrementalJoinOffset(env); after != nil {
		if err := room.HandleSyncRequest(ctx, client, *after); err != nil {
			slog.Error("sending incremental sync failed", "document_id", env.DocumentID, "client_id", env.ClientID, "error", err)
		}
	} else if err := room.SendInitialSync(ctx, client); err != nil {
		slog.Error("sending initial_sync failed", "document_id", env.DocumentID, "client_id", env.ClientID, "error", err)
	}

	// Blocks until the connection ends.
	client.ReadPump(ctx, func(ctx context.Context, from *Client, env protocol.Envelope) {
		HandleEnvelope(ctx, room, from, env)
	})

	room.Leave(client)
	s.Rooms.NotifyClientLeft(env.DocumentID)
	s.Connections.Unregister(client)
	client.Close("connection closed")
}

// errFirstMessageMustBeJoin is wrapped into the error envelope sent when
// a connection's first message isn't join_document.
var errFirstMessageMustBeJoin = errors.New("the first message on a new connection must be join_document")

// incrementalJoinOffset returns the sequence a reconnecting client already
// holds, or nil when the join asks for (or malformed input falls back to)
// a full initial_sync.
func incrementalJoinOffset(join protocol.Envelope) *int64 {
	if len(join.Payload) == 0 {
		return nil
	}
	var payload protocol.JoinDocumentPayload
	if err := json.Unmarshal(join.Payload, &payload); err != nil {
		return nil
	}
	if payload.LastKnownServerSequence == nil || *payload.LastKnownServerSequence < 0 {
		return nil
	}
	return payload.LastKnownServerSequence
}
