package simulation

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"

	"sync-engine/internal/crdt"
	"sync-engine/internal/protocol"
)

// simConn is the server-side handle of one simulated connection. The room
// "sends" to it by enqueuing into inbox; the World decides when the client
// reads it, which is how delivery delay and ordering are simulated.
type simConn struct {
	id     string
	inbox  []protocol.Envelope
	closed bool // the server closed it (e.g. replaced by a newer connection)
}

func (c *simConn) ClientID() string { return c.id }
func (c *simConn) Enqueue(env protocol.Envelope) bool {
	if c.closed {
		return false
	}
	c.inbox = append(c.inbox, env)
	return true
}
func (c *simConn) Close(string) { c.closed = true }

type outKind int

const (
	outJoin outKind = iota // join_document, with or without an offset
	outSyncRequest
	outOperation
)

// outMsg is a client-to-server message in flight.
type outMsg struct {
	kind      outKind
	offset    int64 // outJoin (when withOffset) and outSyncRequest
	withOff   bool
	op        crdt.Operation
	messageID string
}

type clientState int

const (
	stateOffline clientState = iota
	stateSyncing
	stateLive
)

// simClient is a Go port of the web SyncClient's protocol behavior
// (web/src/lib/sync/client.ts): local-first edits, a pending map flushed
// after every catch-up, incremental reconnect from the last known server
// sequence, live operations held back while syncing. Keeping it faithful is
// the point: the simulation is only evidence about the real client if the
// model behaves like it.
type simClient struct {
	id    uint64
	sid   string
	clock *crdt.LogicalClock
	doc   *crdt.Document

	elems   []crdt.ElementID // every element this replica knows, for O(1) random picks
	lastOwn *crdt.ElementID  // last element this client inserted (sequential typing)

	pending  map[string]crdt.Operation // messageID -> operation not yet acknowledged
	state    clientState
	conn     *simConn
	outbox   []outMsg
	lastSeq  int64
	synced   bool // the replica already holds server state, so a reconnect can be incremental
	syncBuf  []crdt.Operation
	rejected int // operations the server refused (e.g. parent not yet there)
}

func newSimClient(id uint64, documentID string) *simClient {
	return &simClient{
		id:      id,
		sid:     fmt.Sprintf("%d", id),
		clock:   crdt.NewLogicalClock(),
		doc:     crdt.NewDocument(documentID),
		pending: make(map[string]crdt.Operation),
	}
}

func (c *simClient) messageID(op crdt.Operation) string {
	return fmt.Sprintf("%d-%d", c.id, op.ID().Counter)
}

// edit generates one local operation and applies it to the local replica
// at once (local-first), sending it if the client has a connection. A
// random known element is the parent, so inserts land anywhere in the
// document; with probability typing the client instead continues after its
// own last character, like a person typing a run of text. A delete targets
// a random known element, which may already be deleted: a repeated delete
// is a legal input and exercises idempotence.
func (c *simClient) edit(rng *rand.Rand, cfg WorldConfig) crdt.Operation {
	var op crdt.Operation
	if len(c.elems) > 0 && rng.Float64() < cfg.DeleteProbability {
		counter := c.clock.Next()
		op = crdt.DeleteOperation{
			OperationID:     crdt.OperationID{ClientID: c.id, Counter: counter},
			DocumentID:      c.doc.ID(),
			ClientID:        c.id,
			LogicalClock:    counter,
			TargetElementID: c.elems[rng.Intn(len(c.elems))],
		}
	} else {
		parent := crdt.ElementID(crdt.RootID)
		switch {
		case c.lastOwn != nil && rng.Float64() < cfg.TypingProbability:
			parent = *c.lastOwn
		case len(c.elems) > 0:
			parent = c.elems[rng.Intn(len(c.elems))]
		}
		counter := c.clock.Next()
		id := crdt.Identifier{ClientID: c.id, Counter: counter}
		op = crdt.InsertOperation{
			OperationID:     crdt.OperationID(id),
			DocumentID:      c.doc.ID(),
			ClientID:        c.id,
			LogicalClock:    counter,
			ParentElementID: parent,
			ElementID:       crdt.ElementID(id),
			Value:           rune(cfg.Alphabet[rng.Intn(len(cfg.Alphabet))]),
		}
		own := crdt.ElementID(id)
		c.lastOwn = &own
	}

	c.apply(op)
	mid := c.messageID(op)
	c.pending[mid] = op
	// Like the web client, send as soon as there is a connection, even
	// while still catching up; anything the server cannot take yet stays
	// pending and goes out again after the catch-up.
	if c.state != stateOffline {
		c.outbox = append(c.outbox, outMsg{kind: outOperation, op: op, messageID: mid})
	}
	return op
}

// apply applies op to the local replica and tracks new elements.
func (c *simClient) apply(op crdt.Operation) error {
	fresh := !c.doc.HasOperation(op.ID())
	if err := c.doc.Apply(op); err != nil {
		return err
	}
	if ins, ok := op.(crdt.InsertOperation); ok && fresh {
		c.elems = append(c.elems, ins.ElementID)
	}
	return nil
}

func (c *simClient) applyRemote(ops []crdt.Operation, report func(string)) {
	for _, op := range ops {
		c.clock.Observe(logicalClockOf(op))
		if err := c.apply(op); err != nil {
			report(fmt.Sprintf("client %d could not apply remote operation %v: %v", c.id, op.ID(), err))
		}
	}
}

func (c *simClient) advance(seq int64) {
	if seq > c.lastSeq {
		c.lastSeq = seq
	}
}

// receive handles one server message, as the web client's message handler does.
func (c *simClient) receive(env protocol.Envelope, report func(string)) {
	switch env.Type {
	case protocol.TypeInitialSync:
		ops, seq, err := protocol.DecodeInitialSync(env)
		if err != nil {
			report(fmt.Sprintf("client %d: bad initial_sync: %v", c.id, err))
			return
		}
		c.applyRemote(ops, report)
		c.advance(seq)
		c.finishSync(report)

	case protocol.TypeSyncResponse:
		ops, seq, hasMore, err := protocol.DecodeSyncResponse(env)
		if err != nil {
			report(fmt.Sprintf("client %d: bad sync_response: %v", c.id, err))
			return
		}
		c.applyRemote(ops, report)
		c.advance(seq)
		if hasMore {
			c.outbox = append(c.outbox, outMsg{kind: outSyncRequest, offset: c.lastSeq})
		} else if c.state == stateSyncing {
			c.finishSync(report)
		}

	case protocol.TypeOperation:
		op, err := protocol.DecodeOperation(env)
		if err != nil {
			report(fmt.Sprintf("client %d: bad operation: %v", c.id, err))
			return
		}
		c.live([]crdt.Operation{op}, report)

	case protocol.TypeOperationBatch:
		ops, err := protocol.DecodeOperationBatch(env)
		if err != nil {
			report(fmt.Sprintf("client %d: bad operation_batch: %v", c.id, err))
			return
		}
		c.live(ops, report)

	case protocol.TypeAcknowledgement:
		var ack protocol.AcknowledgementPayload
		if err := json.Unmarshal(env.Payload, &ack); err != nil {
			report(fmt.Sprintf("client %d: bad acknowledgement: %v", c.id, err))
			return
		}
		delete(c.pending, ack.AcknowledgedMessageID)
		// An ack may only move the known sequence once caught up. While
		// syncing, an ack for our own operation can arrive before the
		// catch-up reply; counting it would claim operations we have not
		// received, and a drop before the reply would skip them for good.
		if c.state != stateSyncing {
			c.advance(ack.ServerSequence)
		}
	}
	// presence_update and cursor_update carry nothing the document needs.
}

// live applies broadcast operations, holding them back while catching up
// (an insert's parent may still be in a page not yet received).
func (c *simClient) live(ops []crdt.Operation, report func(string)) {
	if c.state == stateSyncing {
		c.syncBuf = append(c.syncBuf, ops...)
		return
	}
	c.applyRemote(ops, report)
}

// finishSync: catch-up ended. Replay held-back operations, resend every
// still-pending operation in counter order, go live.
func (c *simClient) finishSync(report func(string)) {
	c.synced = true
	c.applyRemote(c.syncBuf, report)
	c.syncBuf = nil

	ids := make([]string, 0, len(c.pending))
	for mid := range c.pending {
		ids = append(ids, mid)
	}
	sort.Slice(ids, func(i, j int) bool { return c.pending[ids[i]].ID().Counter < c.pending[ids[j]].ID().Counter })
	for _, mid := range ids {
		c.outbox = append(c.outbox, outMsg{kind: outOperation, op: c.pending[mid], messageID: mid})
	}
	c.state = stateLive
}

// quiet reports whether the client has nothing left to do or receive.
func (c *simClient) quiet() bool {
	if c.state != stateLive || len(c.pending) != 0 || len(c.outbox) != 0 {
		return false
	}
	return c.conn == nil || len(c.conn.inbox) == 0
}
