package simulation

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"

	"sync-engine/internal/crdt"
	"sync-engine/internal/sync"
)

// WorldConfig configures one end-to-end simulation (RunWorld).
//
// Unlike Run, which only checks the CRDT in isolation, a World drives the
// real server room (sync.DocumentRoom) with clients that follow the web
// client's protocol, connected through queues the scheduler controls. That
// is what lets it exercise delivery delay, lost messages, reconnects and
// restarts against the code that would run in production.
type WorldConfig struct {
	Seed          int64
	NumClients    int
	NumOperations int // local edits generated across all clients in total
	DocumentID    string
	Alphabet      string

	DeleteProbability float64 // chance an edit is a delete
	TypingProbability float64 // chance an insert continues after the client's own last character

	// SnapshotEvery > 0 makes the server room snapshot every that many
	// persisted operations, and recover from snapshots after a restart.
	SnapshotEvery int

	// Faults, all per scheduler step. Zero disables each.
	DisconnectProbability float64 // a connected client's connection drops (the client keeps editing offline)
	ReconnectProbability  float64 // an offline client reconnects
	ZombieProbability     float64 // when a connection drops, the server does not notice (half-open socket) until the client returns
	PartitionProbability  float64 // a group of clients is cut off at once
	HealProbability       float64 // a partition ends: every offline client reconnects
	RestartProbability    float64 // the server process restarts: the room is rebuilt from the log, every connection drops
}

// WorldStats counts what happened during a run.
type WorldStats struct {
	Steps       int
	Edits       int
	LogLength   int // operations in the durable log at the end
	Rejected    int // client operations the server refused at least once (e.g. parent not yet there)
	Disconnects int
	Reconnects  int
	Partitions  int
	Restarts    int
}

// WorldResult is the outcome of RunWorld. A run is correct when Violations is empty.
type WorldResult struct {
	Config     WorldConfig
	Converged  bool
	Violations []string
	Stats      WorldStats
	Text       string // the final document text
}

// deferredSync is a join whose catch-up reply is still to be produced.
type deferredSync struct {
	client *simClient
	conn   *simConn
	msg    outMsg
}

// World is the simulated system: one server room, N clients, a scheduler.
type World struct {
	cfg  WorldConfig
	rng  *rand.Rand
	ctx  context.Context
	disk *memPersister
	snap *memSnapshots
	room *sync.DocumentRoom

	clients   []*simClient
	deferred  []deferredSync                // catch-ups the server has not answered yet (see deliverToServer)
	generated map[crdt.OperationID]struct{} // every operation any client created
	stats     WorldStats
	violation []string
}

func (w *World) report(msg string) {
	if len(w.violation) < 50 { // enough to diagnose; a broken run can produce millions
		w.violation = append(w.violation, msg)
	}
}

func (w *World) roomOptions() []sync.RoomOption {
	if w.cfg.SnapshotEvery <= 0 {
		return nil
	}
	return []sync.RoomOption{sync.WithSnapshots(w.snap, w.cfg.SnapshotEvery)}
}

func (w *World) newRoom() *sync.DocumentRoom {
	room, err := sync.NewDocumentRoom(w.ctx, w.cfg.DocumentID, w.disk, w.roomOptions()...)
	if err != nil {
		panic(fmt.Sprintf("simulation: building the server room failed: %v", err))
	}
	return room
}

// RunWorld executes one seeded, deterministic simulation and checks it.
func RunWorld(cfg WorldConfig) WorldResult {
	if cfg.Alphabet == "" {
		cfg.Alphabet = "abcdefghij"
	}
	if cfg.DocumentID == "" {
		cfg.DocumentID = "sim-world"
	}
	w := &World{
		cfg:       cfg,
		rng:       rand.New(rand.NewSource(cfg.Seed)),
		ctx:       context.Background(),
		disk:      newMemPersister(),
		snap:      &memSnapshots{},
		generated: make(map[crdt.OperationID]struct{}),
	}
	w.room = w.newRoom()

	for i := 0; i < cfg.NumClients; i++ {
		w.clients = append(w.clients, newSimClient(uint64(i+1), cfg.DocumentID))
	}
	for _, c := range w.clients {
		w.connect(c)
	}

	for w.stats.Edits < cfg.NumOperations {
		w.step()
	}
	w.drain()
	return w.check()
}

// step performs one random scheduler action.
func (w *World) step() {
	w.stats.Steps++
	w.injectFaults()

	c := w.clients[w.rng.Intn(len(w.clients))]
	switch r := w.rng.Float64(); {
	case r < 0.35:
		w.edit(c)
	case r < 0.60:
		w.deliverToClient(c)
	case r < 0.85:
		w.deliverToServer(c)
	default:
		w.answerDeferred()
	}
}

func (w *World) edit(c *simClient) {
	op := c.edit(w.rng, w.cfg)
	w.generated[op.ID()] = struct{}{}
	w.stats.Edits++
}

// connect opens a connection for c; the join is in flight until the server handles it.
func (w *World) connect(c *simClient) {
	c.conn = &simConn{id: c.sid}
	c.state = stateSyncing
	c.syncBuf = nil
	c.outbox = []outMsg{{kind: outJoin, withOff: c.synced, offset: c.lastSeq}}
}

// disconnect drops c's connection. Messages in flight in either direction
// are lost, as on a real socket (and with ZombieProbability the server
// keeps the dead connection registered until the client rejoins); the client keeps its replica and its
// pending operations, and carries on editing offline.
func (w *World) disconnect(c *simClient) {
	if c.conn == nil {
		return
	}
	if w.rng.Float64() >= w.cfg.ZombieProbability {
		w.room.Leave(c.conn)
	} // else the old connection lingers in the room, to be replaced when the client rejoins
	c.conn = nil
	c.outbox = nil
	c.syncBuf = nil
	c.state = stateOffline
}

// restartServer simulates the server process dying and coming back. The
// durable log and snapshots survive (they are Postgres), and everything in
// memory is gone: the room, its connection set, every in-flight message.
// Every client sees its connection drop. When rooms are configured with
// snapshots the new room recovers from the newest snapshot plus the tail of
// the log; otherwise it replays the whole log.
//
// A restart lands between scheduler steps, never in the middle of a
// handler, so it models a crash between two messages, not a torn write;
// what a handler does when the database fails part-way is covered by the
// room's own tests.
func (w *World) restartServer() {
	w.stats.Restarts++
	w.room.WaitForSnapshots() // let a background snapshot write finish, so recovery sees what the room saved
	for _, c := range w.clients {
		if c.conn != nil {
			c.conn = nil
			c.outbox = nil
			c.syncBuf = nil
			c.state = stateOffline
		}
	}
	w.deferred = nil
	if w.cfg.SnapshotEvery > 0 {
		// Snapshots are only an optimization: losing or damaging the newest
		// one must cost speed, never correctness.
		switch r := w.rng.Float64(); {
		case r < 0.2:
			w.snap.dropNewest()
		case r < 0.3:
			w.snap.corruptNewest()
		}
	}
	w.room = w.newRoom()
	w.checkRecovery()
}

// checkRecovery verifies Invariant 8 at the moment of a restart: the room
// rebuilt from a snapshot plus the tail holds exactly the state a replay of
// the whole log gives.
func (w *World) checkRecovery() {
	reference := crdt.NewDocument(w.cfg.DocumentID)
	if err := reference.ApplyBatch(w.disk.all()); err != nil {
		w.report(fmt.Sprintf("restart %d: the log cannot be replayed: %v", w.stats.Restarts, err))
		return
	}
	want, _ := reference.Snapshot()
	got, err := w.room.StateSnapshot()
	if err != nil || !bytes.Equal(got, want) {
		w.report(fmt.Sprintf("restart %d: the recovered room differs from a replay of the log (%d operations)", w.stats.Restarts, len(w.disk.all())))
	}
}

func (w *World) deliverToClient(c *simClient) {
	if c.conn == nil || len(c.conn.inbox) == 0 {
		return
	}
	env := c.conn.inbox[0]
	c.conn.inbox = c.conn.inbox[1:]
	c.receive(env, w.report)
}

// answerDeferred produces the catch-up reply for one waiting join.
func (w *World) answerDeferred() {
	if len(w.deferred) == 0 {
		return
	}
	i := w.rng.Intn(len(w.deferred))
	d := w.deferred[i]
	w.deferred[i] = w.deferred[len(w.deferred)-1]
	w.deferred = w.deferred[:len(w.deferred)-1]
	if d.client.conn != d.conn {
		return // the connection died before the server got to it
	}
	var err error
	if d.msg.withOff {
		err = w.room.HandleSyncRequest(w.ctx, d.conn, d.msg.offset)
	} else {
		err = w.room.SendInitialSync(w.ctx, d.conn)
	}
	if err != nil {
		w.report(fmt.Sprintf("client %d: server failed to answer join: %v", d.client.id, err))
	}
}

func (w *World) deliverToServer(c *simClient) {
	if c.conn == nil || len(c.outbox) == 0 {
		return
	}
	msg := c.outbox[0]
	c.outbox = c.outbox[1:]

	switch msg.kind {
	case outJoin:
		// The real server registers the connection and only afterwards
		// reads the log for the catch-up (ServeWS: room.Join, then
		// SendInitialSync), so other clients' operations can be persisted
		// and broadcast to this connection in between. Splitting the two
		// steps lets the scheduler interleave them, which is the situation
		// the client's hold-back of live operations exists for.
		w.room.Join(c.conn)
		w.deferred = append(w.deferred, deferredSync{client: c, conn: c.conn, msg: msg})
	case outSyncRequest:
		if err := w.room.HandleSyncRequest(w.ctx, c.conn, msg.offset); err != nil {
			w.report(fmt.Sprintf("client %d: server failed to answer sync_request: %v", c.id, err))
		}
	case outOperation:
		if err := w.room.HandleOperation(w.ctx, c.conn, msg.op, msg.messageID); err != nil {
			c.rejected++
			w.stats.Rejected++
		}
	}
}

// drain stops generating edits and runs the system until it is quiet:
// every client connected, caught up, with nothing pending or in flight.
func (w *World) drain() {
	for _, c := range w.clients {
		if c.conn == nil {
			w.connect(c)
		}
	}
	const maxRounds = 1_000_000
	for round := 0; round < maxRounds; round++ {
		progressed := false
		if len(w.deferred) > 0 {
			w.answerDeferred()
			progressed = true
		}
		for _, i := range w.rng.Perm(len(w.clients)) {
			c := w.clients[i]
			if c.conn != nil && len(c.outbox) > 0 {
				w.deliverToServer(c)
				progressed = true
			}
			if c.conn != nil && len(c.conn.inbox) > 0 {
				w.deliverToClient(c)
				progressed = true
			}
		}
		if !progressed {
			return
		}
	}
	w.report("system did not become quiet after the edits stopped")
}

// check verifies the end state against the system's invariants.
func (w *World) check() WorldResult {
	res := WorldResult{Config: w.cfg, Stats: w.stats}
	res.Stats.LogLength = len(w.disk.all())

	for _, c := range w.clients {
		if !c.quiet() {
			w.report(fmt.Sprintf("client %d is not settled: state=%d pending=%d outbox=%d", c.id, c.state, len(c.pending), len(c.outbox)))
		}
	}

	// Invariant 3: nothing a client created is missing from the durable log.
	for id := range w.generated {
		if _, ok := w.disk.seqOf[id]; !ok {
			w.report(fmt.Sprintf("operation %v was generated but never reached the log", id))
			break
		}
	}
	if len(w.generated) != res.Stats.LogLength {
		w.report(fmt.Sprintf("log holds %d operations, clients generated %d", res.Stats.LogLength, len(w.generated)))
	}

	// The log is the source of truth: replaying it from nothing gives the reference state.
	reference := crdt.NewDocument(w.cfg.DocumentID)
	if err := reference.ApplyBatch(w.disk.all()); err != nil {
		w.report(fmt.Sprintf("the log cannot be replayed: %v", err))
	}
	refState, _ := reference.Snapshot()
	res.Text = reference.Materialize()

	// Invariant 2: every replica, and the server, hold exactly that state.
	res.Converged = true
	if serverState, err := w.room.StateSnapshot(); err != nil || !bytes.Equal(serverState, refState) {
		res.Converged = false
		w.report("the server's in-memory document differs from a replay of its log")
	}
	for _, c := range w.clients {
		state, _ := c.doc.Snapshot()
		if !bytes.Equal(state, refState) {
			res.Converged = false
			w.report(fmt.Sprintf("client %d diverged: text %q vs log replay %q", c.id, shorten(c.doc.Materialize()), shorten(res.Text)))
		}
	}

	res.Violations = w.violation
	return res
}

func shorten(s string) string {
	if len(s) > 60 {
		return s[:60] + "..."
	}
	return s
}
