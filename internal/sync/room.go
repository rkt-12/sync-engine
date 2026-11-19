package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"sync-engine/internal/crdt"
	"sync-engine/internal/history"
	"sync-engine/internal/protocol"
	"sync-engine/internal/store"
)

// cursorMinInterval is the shortest gap between two cursor updates from
// one client that the room relays. Typing and arrow-key repeat can fire
// dozens of selection changes a second; peers only need a smooth
// position, and every relayed update costs a write to every other client.
const cursorMinInterval = 50 * time.Millisecond

// snapshotSaveTimeout bounds one background snapshot write.
const snapshotSaveTimeout = 10 * time.Second

// SnapshotStore is what a room needs to persist and recover snapshots;
// *store.SnapshotStore satisfies it. Snapshots are an optimization only:
// the operation log stays the source of truth (Invariant 8).
type SnapshotStore interface {
	SaveSnapshot(ctx context.Context, documentID string, state []byte, includedUpToSeq int64) error
	LoadSnapshots(ctx context.Context, documentID string) ([]store.Snapshot, error)
}

// WithHistory gives the room read access to its document's log, which
// Revert needs to reconstruct a past version.
func WithHistory(src history.Source) RoomOption {
	return func(r *DocumentRoom) { r.history = src }
}

// RoomOption configures a DocumentRoom.
type RoomOption func(*DocumentRoom)

// WithSnapshots makes a room start from the newest valid snapshot and
// save a new one after every `every` persisted operations. every <= 0
// keeps loading snapshots but never saves any.
func WithSnapshots(snapshots SnapshotStore, every int) RoomOption {
	return func(r *DocumentRoom) {
		r.snapshots = snapshots
		r.snapshotEvery = every
	}
}

// loadPageSize bounds how many rows a single LoadOperationsAfter call
// fetches while reconstructing a document's full history
const loadPageSize = 1000

// EncodedEnqueuer is an optional capability of a RoomClient: accepting a
// message that has already been encoded. When every recipient has it, a
// broadcast is encoded once rather than once per recipient, which was the
// largest cost of the server's hot path (see docs/performance.md).
type EncodedEnqueuer interface {
	EnqueueEncoded(data []byte) bool
}

// sharedEnvelope delivers one envelope to many clients, encoding it at
// most once and only if some recipient can take encoded bytes.
type sharedEnvelope struct {
	env     protocol.Envelope
	data    []byte
	err     error
	encoded bool
}

func (s *sharedEnvelope) deliver(c RoomClient) bool {
	if e, ok := c.(EncodedEnqueuer); ok {
		if !s.encoded {
			s.data, s.err = protocol.Encode(s.env)
			s.encoded = true
		}
		if s.err == nil {
			return e.EnqueueEncoded(s.data)
		}
	}
	return c.Enqueue(s.env)
}

// RoomClient is the interface DocumentRoom uses to interact with a connected client
type RoomClient interface {
	// ClientID returns this client's protocol-level identifier
	ClientID() string

	// Enqueue attempts to hand env to this client for delivery and never blocks
	Enqueue(env protocol.Envelope) (ok bool)

	// Close disconnects the client with a human-readable reason.
	Close(reason string)
}

// DocumentRoom owns exactly one document's in-memory CRDT replica and
// the set of clients currently connected to it.
type DocumentRoom struct {
	documentID string
	persister  Persister

	mu       sync.Mutex
	document *crdt.Document
	clients  map[string]RoomClient

	// cursors is each connected client's last reported cursor. It is
	// ephemeral room memory only: never persisted, never part of the
	// document (Invariant 9), and gone when the client leaves.
	cursors      map[string]protocol.CursorUpdatePayload
	cursorSentAt map[string]time.Time // when each client's cursor was last relayed
	now          func() time.Time     // replaced in tests

	// Snapshotting. The invariant: document holds exactly the operations
	// with sequence_id <= lastSeq, which is what a snapshot records.
	history       history.Source
	metrics       *Metrics // never nil; its instruments may be
	snapshots     SnapshotStore
	snapshotEvery int
	lastSeq       int64
	opsSinceSnap  int
	snapSaving    bool // a background save is in flight; skip taking another
	snapUnsafe    bool // an operation was persisted but not applied; never snapshot this room again
	snapWG        sync.WaitGroup
}

// NewDocumentRoom constructs a room for documentID and rebuilds its
// CRDT state: from the newest restorable snapshot plus the operations
// after it when snapshots are configured, otherwise (or if no snapshot
// can be used) by replaying the whole log.
func NewDocumentRoom(ctx context.Context, documentID string, persister Persister, opts ...RoomOption) (*DocumentRoom, error) {
	r := &DocumentRoom{
		documentID: documentID,
		persister:  persister,
		clients:    make(map[string]RoomClient),
		cursors:    make(map[string]protocol.CursorUpdatePayload),

		cursorSentAt: make(map[string]time.Time),
		now:          time.Now,
		metrics:      &Metrics{},
	}
	for _, opt := range opts {
		opt(r)
	}

	start := time.Now()
	var info recoveryInfo
	doc, seq, err := r.recover(ctx, &info)
	if err != nil {
		return nil, err
	}
	r.document = doc
	r.lastSeq = seq

	source := "log"
	if info.snapshotVersion > 0 {
		source = "snapshot"
	}
	r.metrics.RoomOpenSeconds.With(source).Observe(since(start))
	slog.Info("room opened",
		"document_id", documentID,
		"recovered_from", source,
		"snapshot_version", info.snapshotVersion,
		"snapshot_seq", info.snapshotSeq,
		"replayed_operations", info.replayed,
		"last_seq", seq,
		"duration_ms", float64(time.Since(start).Microseconds())/1000,
	)
	return r, nil
}

// recoveryInfo records how a room's state was rebuilt, for the log.
type recoveryInfo struct {
	snapshotVersion int64 // 0 when no snapshot was used
	snapshotSeq     int64
	replayed        int // operations applied on top of the snapshot, or from the whole log
}

// recover returns the document state and the highest sequence it includes.
func (r *DocumentRoom) recover(ctx context.Context, info *recoveryInfo) (*crdt.Document, int64, error) {
	if r.snapshots != nil {
		doc, seq, err := r.recoverFromSnapshot(ctx, info)
		if err == nil {
			return doc, seq, nil
		}
		*info = recoveryInfo{} // nothing from a failed attempt counts
		// A snapshot is only an optimization, so any problem with it
		// (corrupt, wrong document, replay failure) falls back to the log.
		// Having no snapshot yet is the normal case and not worth a log line.
		if !errors.Is(err, errNoUsableSnapshot) {
			slog.Warn("snapshots unusable, replaying the full log", "document_id", r.documentID, "error", err)
		}
	}

	ops, highest, err := loadOperationsAfter(ctx, r.persister, r.documentID, 0)
	if err != nil {
		return nil, 0, fmt.Errorf("room: loading operations for document %q: %w", r.documentID, err)
	}
	doc := crdt.NewDocument(r.documentID)
	if err := doc.ApplyBatch(ops); err != nil {
		return nil, 0, fmt.Errorf("room: replaying operations for document %q: %w", r.documentID, err)
	}
	info.replayed = len(ops)
	return doc, highest, nil
}

var errNoUsableSnapshot = errors.New("no usable snapshot")

// recoverFromSnapshot tries the stored snapshots newest first and
// replays only the operations after the first one that restores cleanly.
// It returns an error (and the caller does a full replay) when none do,
// or when replaying after the chosen one fails.
func (r *DocumentRoom) recoverFromSnapshot(ctx context.Context, info *recoveryInfo) (*crdt.Document, int64, error) {
	snaps, err := r.snapshots.LoadSnapshots(ctx, r.documentID)
	if err != nil {
		return nil, 0, err
	}
	for _, snap := range snaps {
		doc, err := crdt.RestoreDocument(snap.State)
		if err == nil && doc.ID() != r.documentID {
			err = fmt.Errorf("snapshot is for document %q", doc.ID())
		}
		if err != nil {
			slog.Warn("skipping unusable snapshot", "document_id", r.documentID, "snapshot_version", snap.Version, "error", err)
			continue
		}
		ops, highest, err := loadOperationsAfter(ctx, r.persister, r.documentID, snap.IncludedUpToSeq)
		if err != nil {
			return nil, 0, err
		}
		if err := doc.ApplyBatch(ops); err != nil {
			return nil, 0, fmt.Errorf("replaying after snapshot v%d: %w", snap.Version, err)
		}
		*info = recoveryInfo{snapshotVersion: snap.Version, snapshotSeq: snap.IncludedUpToSeq, replayed: len(ops)}
		return doc, max(highest, snap.IncludedUpToSeq), nil
	}
	return nil, 0, errNoUsableSnapshot
}

// loadAllOperations pages through every persisted operation for documentID via Persister.
func loadAllOperations(ctx context.Context, persister Persister, documentID string) ([]crdt.Operation, int64, error) {
	return loadOperationsAfter(ctx, persister, documentID, 0)
}

// loadOperationsAfter pages through every operation with sequence_id > after.
func loadOperationsAfter(ctx context.Context, persister Persister, documentID string, after int64) ([]crdt.Operation, int64, error) {
	var all []crdt.Operation
	for {
		page, highest, hasMore, err := persister.LoadOperationsAfter(ctx, documentID, after, loadPageSize)
		if err != nil {
			return nil, 0, err
		}
		all = append(all, page...)
		if !hasMore {
			return all, highest, nil
		}
		after = highest
	}
}

// Join registers client in the room and sets up presence: the newcomer
// is told who is already here (and where their cursors are), and everyone
// else is told the newcomer joined. The server is the only source of
// presence, so a client cannot claim another client's id or announce
// someone's departure.
func (r *DocumentRoom) Join(client RoomClient) {
	r.mu.Lock()
	defer r.mu.Unlock()

	id := client.ClientID()
	if old, exists := r.clients[id]; exists {
		old.Close("duplicate connection: replaced by a newer connection for the same client")
	}

	for peerID := range r.clients {
		if peerID == id {
			continue
		}
		r.sendPresence(client, peerID, protocol.PresenceJoined)
		if cursor, ok := r.cursors[peerID]; ok {
			r.sendCursor(client, peerID, cursor)
		}
	}
	r.clients[id] = client
	delete(r.cursors, id) // a replacing connection starts without a stale cursor
	delete(r.cursorSentAt, id)

	if env, err := protocol.NewPresenceEnvelope(r.documentID, id, protocol.PresenceJoined); err == nil {
		r.broadcastEnvelope(client, env, false)
	}
}

// Leave unregisters client, but only if it is still the currently
// registered client for its ClientID, and tells the others it left.
func (r *DocumentRoom) Leave(client RoomClient) {
	r.mu.Lock()
	defer r.mu.Unlock()

	id := client.ClientID()
	if current, exists := r.clients[id]; exists && current == client {
		delete(r.clients, id)
		delete(r.cursors, id)
		delete(r.cursorSentAt, id)
		if env, err := protocol.NewPresenceEnvelope(r.documentID, id, protocol.PresenceLeft); err == nil {
			r.broadcastEnvelope(client, env, false)
		}
	}
}

// HandleCursorUpdate records from's cursor and relays it to the others
// (at most one relay per cursorMinInterval per client).
// The relayed envelope is rebuilt with the connection's own id, never the
// one the sender wrote in its envelope. Ephemeral and lossy (Invariant 9):
// it touches no persistence, and a slow client misses it instead of being closed.
func (r *DocumentRoom) HandleCursorUpdate(from RoomClient, cursor protocol.CursorUpdatePayload) {
	r.mu.Lock()
	defer r.mu.Unlock()

	id := from.ClientID()
	if current, ok := r.clients[id]; !ok || current != from {
		return // a replaced or departed connection no longer speaks for this id
	}
	// The latest position is always remembered, so a newcomer sees where
	// the client is now; only the relay to existing peers is throttled.
	// Dropping is safe: a later update supersedes it, and the web client
	// throttles with a trailing send, so its final position still arrives.
	r.cursors[id] = cursor
	now := r.now()
	if now.Sub(r.cursorSentAt[id]) < cursorMinInterval {
		r.metrics.Cursors.With("throttled").Inc()
		return
	}
	r.cursorSentAt[id] = now
	r.metrics.Cursors.With("relayed").Inc()
	if env, err := protocol.NewCursorEnvelope(r.documentID, id, cursor); err == nil {
		r.broadcastEnvelope(from, env, false)
	}
}

func (r *DocumentRoom) sendPresence(to RoomClient, aboutClientID string, status protocol.PresenceStatus) {
	if env, err := protocol.NewPresenceEnvelope(r.documentID, aboutClientID, status); err == nil {
		to.Enqueue(env) // dropping presence for a slow client is fine
	}
}

func (r *DocumentRoom) sendCursor(to RoomClient, aboutClientID string, cursor protocol.CursorUpdatePayload) {
	if env, err := protocol.NewCursorEnvelope(r.documentID, aboutClientID, cursor); err == nil {
		to.Enqueue(env)
	}
}

// IsEmpty reports whether the room currently has no connected clients
func (r *DocumentRoom) IsEmpty() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.clients) == 0
}

// SendInitialSync loads the document's full operation history
func (r *DocumentRoom) SendInitialSync(ctx context.Context, to RoomClient) error {
	ops, highest, err := loadAllOperations(ctx, r.persister, r.documentID)
	if err != nil {
		return fmt.Errorf("room: loading operations for initial_sync: %w", err)
	}
	env, err := protocol.NewInitialSyncEnvelope(r.documentID, ops, highest)
	if err != nil {
		return fmt.Errorf("room: building initial_sync envelope: %w", err)
	}
	r.metrics.Syncs.With("initial").Inc()
	if !to.Enqueue(env) {
		to.Close("slow consumer: could not deliver initial_sync")
	}
	return nil
}

// HandleOperation persists op, applies it to the room's in-memory
// replica, acknowledges it to the originating client, and broadcasts it
// to every other connected client.
func (r *DocumentRoom) HandleOperation(ctx context.Context, from RoomClient, op crdt.Operation, messageID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Validate before persisting: a persisted operation is permanent and
	// is replayed whenever this room is rebuilt, so one the engine would
	// reject (wrong document, unknown parent, duplicate element) must
	// never reach the log -- it would make the document unloadable.
	retry := r.document.HasOperation(op.ID())
	if err := r.document.Validate(op); err != nil {
		r.metrics.Operations.With("rejected").Inc()
		return fmt.Errorf("room: rejecting operation: %w", err)
	}

	sequenceID, err := r.appendTimed(ctx, op)
	if err != nil {
		r.metrics.Operations.With("error").Inc()
		return fmt.Errorf("room: persisting operation: %w", err)
	}

	if err := r.document.Apply(op); err != nil {
		// Persisted but not reflected in this room's in-memory cache.
		r.snapUnsafe = true
		r.metrics.Operations.With("error").Inc()
		return fmt.Errorf("room: applying operation to in-memory replica (persisted as seq=%d): %w", sequenceID, err)
	}
	r.noteApplied(sequenceID)
	r.countAccepted(retry)

	r.acknowledge(from, messageID, sequenceID)
	r.broadcastOperation(from, messageID, op)
	return nil
}

// noteApplied records that the operation persisted as sequenceID is now
// reflected in the in-memory replica, and saves a snapshot when enough
// operations have accumulated. The caller holds r.mu.
func (r *DocumentRoom) noteApplied(sequenceID int64) {
	r.lastSeq = max(r.lastSeq, sequenceID)
	r.opsSinceSnap++
	if r.snapshots == nil || r.snapshotEvery <= 0 || r.opsSinceSnap < r.snapshotEvery || r.snapSaving || r.snapUnsafe {
		return
	}

	// Encode under the lock so the bytes and lastSeq describe the same
	// moment; the slow database write happens outside it.
	state, err := r.document.Snapshot()
	if err != nil {
		slog.Error("encoding snapshot failed", "document_id", r.documentID, "error", err)
		return
	}
	seq := r.lastSeq
	r.opsSinceSnap = 0
	r.snapSaving = true
	r.snapWG.Add(1)
	go func() {
		defer r.snapWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), snapshotSaveTimeout)
		defer cancel()
		start := time.Now()
		err := r.snapshots.SaveSnapshot(ctx, r.documentID, state, seq)
		r.metrics.SnapshotSeconds.Observe(since(start))
		if err != nil {
			r.metrics.Snapshots.With("failed").Inc()
			slog.Error("saving snapshot failed", "document_id", r.documentID, "seq", seq, "error", err)
		} else {
			r.metrics.Snapshots.With("saved").Inc()
			slog.Debug("snapshot saved", "document_id", r.documentID, "seq", seq, "bytes", len(state),
				"duration_ms", float64(time.Since(start).Microseconds())/1000)
		}
		r.mu.Lock()
		r.snapSaving = false
		r.mu.Unlock()
	}()
}

// HandleOperationBatch is HandleOperation's counterpart for a batch of
// operations arriving together (e.g. offline edits flushed on reconnect)
func (r *DocumentRoom) HandleOperationBatch(ctx context.Context, from RoomClient, ops []crdt.Operation, messageID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Check the whole batch up front, so a single foreign operation
	// rejects the batch before any of it is persisted.
	for i, op := range ops {
		if err := r.checkDocument(op); err != nil {
			return fmt.Errorf("room: operation %d of %d in batch: %w", i+1, len(ops), err)
		}
	}

	// Each operation is validated against the replica as it stands after
	// the earlier operations in the batch, since a batch may insert a
	// character and then build on it. If a later operation is rejected,
	// the earlier ones stay persisted and applied: they were valid, so
	// the log stays replayable, and the sender retries the unacked batch
	// idempotently.
	var lastSequence int64
	for i, op := range ops {
		retry := r.document.HasOperation(op.ID())
		if err := r.document.Validate(op); err != nil {
			r.metrics.Operations.With("rejected").Inc()
			return fmt.Errorf("room: rejecting operation %d of %d in batch: %w", i+1, len(ops), err)
		}
		sequenceID, err := r.appendTimed(ctx, op)
		if err != nil {
			r.metrics.Operations.With("error").Inc()
			return fmt.Errorf("room: persisting operation %d of %d in batch: %w", i+1, len(ops), err)
		}
		if err := r.document.Apply(op); err != nil {
			r.snapUnsafe = true
			r.metrics.Operations.With("error").Inc()
			return fmt.Errorf("room: applying operation %d of %d in batch (persisted as seq=%d): %w", i+1, len(ops), sequenceID, err)
		}
		r.noteApplied(sequenceID)
		r.countAccepted(retry)
		lastSequence = sequenceID
	}

	r.acknowledge(from, messageID, lastSequence)

	if len(ops) == 0 {
		return nil
	}
	broadcastEnv, err := protocol.NewOperationBatchEnvelope(r.documentID, from.ClientID(), messageID, ops)
	if err != nil {
		return fmt.Errorf("room: building broadcast batch envelope: %w", err)
	}
	r.broadcastEnvelope(from, broadcastEnv, true)
	return nil
}

// checkDocument rejects an operation addressed to a document other than
// this room's. Without it, a client joined to one document could append
// operations to another document's log.
func (r *DocumentRoom) checkDocument(op crdt.Operation) error {
	if op.Document() != r.documentID {
		return fmt.Errorf("room: operation for document %q sent to room %q: %w", op.Document(), r.documentID, crdt.ErrDocumentMismatch)
	}
	return nil
}

// HandleSyncRequest answers a client's catch-up request.
func (r *DocumentRoom) HandleSyncRequest(ctx context.Context, from RoomClient, lastKnownServerSequence int64) error {
	const syncPageSize = 500
	ops, highest, hasMore, err := r.persister.LoadOperationsAfter(ctx, r.documentID, lastKnownServerSequence, syncPageSize)
	if err != nil {
		return fmt.Errorf("room: loading operations for sync_request: %w", err)
	}
	env, err := protocol.NewSyncResponseEnvelope(r.documentID, ops, highest, hasMore)
	if err != nil {
		return fmt.Errorf("room: building sync_response envelope: %w", err)
	}
	r.metrics.Syncs.With("incremental").Inc()
	if !from.Enqueue(env) {
		from.Close("slow consumer: could not deliver sync_response")
	}
	return nil
}

// BroadcastEphemeral relays a presence_update or cursor_update envelope
// to every other client in the room.
func (r *DocumentRoom) BroadcastEphemeral(from RoomClient, env protocol.Envelope) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.broadcastEnvelope(from, env, false)
}

// acknowledge sends an acknowledgement envelope to the originating client, closing it if delivery fails
func (r *DocumentRoom) acknowledge(from RoomClient, messageID string, sequenceID int64) {
	payload, err := json.Marshal(protocol.AcknowledgementPayload{
		AcknowledgedMessageID: messageID,
		ServerSequence:        sequenceID,
	})
	if err != nil {
		return
	}
	env := protocol.Envelope{
		Type:            protocol.TypeAcknowledgement,
		ProtocolVersion: protocol.CurrentProtocolVersion,
		MessageID:       messageID,
		Payload:         payload,
	}
	if !from.Enqueue(env) {
		from.Close("slow consumer: could not deliver acknowledgement")
	}
}

// broadcastOperation builds and sends a single-operation broadcast envelope to every client except the originator.
func (r *DocumentRoom) broadcastOperation(from RoomClient, messageID string, op crdt.Operation) {
	env, err := protocol.NewOperationEnvelope(r.documentID, from.ClientID(), messageID, op)
	if err != nil {
		return
	}
	r.broadcastEnvelope(from, env, true)
}

// broadcastEnvelope sends env to every client except from.
func (r *DocumentRoom) broadcastEnvelope(from RoomClient, env protocol.Envelope, closeOnFailure bool) {
	kind := "ephemeral" // presence and cursors: may be dropped
	if closeOnFailure {
		kind = "operation" // a client that cannot keep up with these is closed
	}
	shared := &sharedEnvelope{env: env}
	for id, client := range r.clients {
		if id == from.ClientID() {
			continue
		}
		if shared.deliver(client) {
			r.metrics.Broadcasts.With(kind, "sent").Inc()
			continue
		}
		r.metrics.Broadcasts.With(kind, "dropped").Inc()
		if closeOnFailure {
			client.Close("slow consumer: could not deliver broadcast")
		}
	}
}

// appendTimed appends op to the log and records how long that took.
func (r *DocumentRoom) appendTimed(ctx context.Context, op crdt.Operation) (int64, error) {
	start := time.Now()
	seq, err := r.persister.AppendOperation(ctx, op)
	r.metrics.PersistSeconds.Observe(since(start))
	return seq, err
}

// countAccepted records an operation that was persisted and applied; one the room had already applied is a retry.
func (r *DocumentRoom) countAccepted(retry bool) {
	if retry {
		r.metrics.Operations.With("duplicate").Inc()
		return
	}
	r.metrics.Operations.With("accepted").Inc()
}

// ErrHistoryUnavailable is returned by Revert on a room built without WithHistory.
var ErrHistoryUnavailable = errors.New("room: history is not configured")

// RevertResult describes a completed revert.
type RevertResult struct {
	Appended       int   // operations added to the log; 0 when the document already read that way
	LatestSequence int64 // highest sequence in the log afterwards
}

// Revert makes the document read the way it did once the operations up
// to toSequence had been applied. It never edits or removes history: the
// difference is written as new operations (history.PlanRevert), persisted
// and applied like any edit, then broadcast to every connected client, so
// the revert is itself a point in the log that can be reverted.
//
// If it fails part-way, the operations already written stay: each was
// valid, and calling Revert again plans only what is still missing.
func (r *DocumentRoom) Revert(ctx context.Context, toSequence int64) (RevertResult, error) {
	if r.history == nil {
		return RevertResult{}, ErrHistoryUnavailable
	}

	// The past is immutable, so the target is built outside the lock and
	// editing is not held up while it is reconstructed.
	var snaps history.Snapshots
	if r.snapshots != nil {
		snaps = r.snapshots
	}
	target, err := history.StateAt(ctx, r.history, snaps, r.documentID, toSequence)
	if err != nil {
		return RevertResult{}, fmt.Errorf("room: reading version %d: %w", toSequence, err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	first := r.document.MaxCounter() + 1
	plan, err := history.PlanRevert(r.document, target, history.RevertClientID, first)
	if err != nil {
		return RevertResult{}, fmt.Errorf("room: planning revert to %d: %w", toSequence, err)
	}

	for i, op := range plan {
		if err := r.document.Validate(op); err != nil {
			return RevertResult{}, fmt.Errorf("room: revert operation %d of %d rejected: %w", i+1, len(plan), err)
		}
		sequenceID, err := r.appendTimed(ctx, op)
		if err != nil {
			r.metrics.Reverts.With("error").Inc()
			return RevertResult{}, fmt.Errorf("room: persisting revert operation %d of %d: %w", i+1, len(plan), err)
		}
		if err := r.document.Apply(op); err != nil {
			r.snapUnsafe = true
			r.metrics.Reverts.With("error").Inc()
			return RevertResult{}, fmt.Errorf("room: applying revert operation %d of %d (persisted as seq=%d): %w", i+1, len(plan), sequenceID, err)
		}
		r.noteApplied(sequenceID)
	}

	if len(plan) > 0 {
		messageID := fmt.Sprintf("revert-%d-%d", toSequence, first)
		env, err := protocol.NewOperationBatchEnvelope(r.documentID, "server", messageID, plan)
		if err != nil {
			return RevertResult{}, fmt.Errorf("room: building revert broadcast: %w", err)
		}
		shared := &sharedEnvelope{env: env}
		for _, client := range r.clients {
			if shared.deliver(client) {
				r.metrics.Broadcasts.With("operation", "sent").Inc()
				continue
			}
			r.metrics.Broadcasts.With("operation", "dropped").Inc()
			client.Close("slow consumer: could not deliver revert")
		}
		r.metrics.Reverts.With("applied").Inc()
	} else {
		r.metrics.Reverts.With("noop").Inc()
	}
	return RevertResult{Appended: len(plan), LatestSequence: r.lastSeq}, nil
}

// StateSnapshot returns the serialized state of the room's in-memory
// document, for comparing replicas byte for byte (used by the simulator).
func (r *DocumentRoom) StateSnapshot() ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.document.Snapshot()
}

// WaitForSnapshots blocks until any in-flight background snapshot write
// has finished. Tests and the simulator use it to get a deterministic
// moment to "crash" at.
func (r *DocumentRoom) WaitForSnapshots() { r.snapWG.Wait() }
