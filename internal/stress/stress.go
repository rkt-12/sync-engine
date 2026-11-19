// Package stress drives a running sync server with many real WebSocket
// clients at once and measures it. Unlike internal/simulation (a model in
// one thread), this talks to the real network stack, the real room and
// whatever database is behind it, so it measures throughput and latency
// as well as checking correctness.
//
// Each client joins one shared document, then types operations as fast as
// the in-flight window allows, applying every broadcast it receives. When
// everyone has everything, all replicas must be identical.
package stress

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"sync-engine/internal/crdt"
	"sync-engine/internal/protocol"
)

// Config describes one stress run.
type Config struct {
	URL          string // WebSocket URL of the server, e.g. ws://localhost:8080/ws
	DocumentID   string // a fresh document; the run expects it to start empty
	Clients      int
	OpsPerClient int
	Window       int           // most operations a client keeps unacknowledged at once
	Timeout      time.Duration // overall limit for the run
	Seed         int64
}

// Result is what a run measured.
type Result struct {
	Clients, TotalOps int
	Elapsed           time.Duration // first operation sent to every client holding every operation
	OpsPerSecond      float64
	AckP50, AckP95    time.Duration // time from sending an operation to its acknowledgement
	AckP99, AckMax    time.Duration
	Converged         bool
	Text              string // the document every client ended with
	Violations        []string
}

type client struct {
	id     uint64
	sid    string
	conn   *websocket.Conn
	doc    *crdt.Document
	rng    *rand.Rand
	window chan struct{}

	mu       sync.Mutex // guards doc, elems, applied and sentAt: the reader and the writer both touch them
	elems    []crdt.ElementID
	applied  int
	sentAt   map[string]time.Time
	latency  []time.Duration
	joined   chan struct{}
	failures []string
}

func (c *client) fail(format string, args ...any) {
	c.mu.Lock()
	c.failures = append(c.failures, fmt.Sprintf("client %d: ", c.id)+fmt.Sprintf(format, args...))
	c.mu.Unlock()
}

func (c *client) apply(op crdt.Operation) {
	if c.doc.HasOperation(op.ID()) {
		return
	}
	if err := c.doc.Apply(op); err != nil {
		c.failures = append(c.failures, fmt.Sprintf("client %d: applying %v: %v", c.id, op.ID(), err))
		return
	}
	c.applied++
	if ins, ok := op.(crdt.InsertOperation); ok {
		c.elems = append(c.elems, ins.ElementID)
	}
}

// readLoop applies everything the server sends until the connection closes.
func (c *client) readLoop() {
	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		env, err := protocol.Decode(raw)
		if err != nil {
			c.fail("undecodable message: %v", err)
			continue
		}
		switch env.Type {
		case protocol.TypeInitialSync:
			ops, _, err := protocol.DecodeInitialSync(env)
			c.mu.Lock()
			if err != nil {
				c.failures = append(c.failures, fmt.Sprintf("client %d: bad initial_sync: %v", c.id, err))
			}
			for _, op := range ops {
				c.apply(op)
			}
			c.mu.Unlock()
			close(c.joined)
		case protocol.TypeOperation:
			op, err := protocol.DecodeOperation(env)
			if err != nil {
				c.fail("bad operation: %v", err)
				continue
			}
			c.mu.Lock()
			c.apply(op)
			c.mu.Unlock()
		case protocol.TypeAcknowledgement:
			var ack protocol.AcknowledgementPayload
			if err := json.Unmarshal(env.Payload, &ack); err != nil {
				c.fail("bad acknowledgement: %v", err)
				continue
			}
			now := time.Now()
			c.mu.Lock()
			if sent, ok := c.sentAt[ack.AcknowledgedMessageID]; ok {
				c.latency = append(c.latency, now.Sub(sent))
				delete(c.sentAt, ack.AcknowledgedMessageID)
			}
			c.mu.Unlock()
			<-c.window
		case protocol.TypeError:
			c.fail("server error: %s", env.Payload)
			<-c.window // the operation was refused, so its slot is free
		}
	}
}

// typeOps sends n operations, never more than the window unacknowledged.
func (c *client) typeOps(n int) {
	for i := 0; i < n; i++ {
		c.window <- struct{}{}

		c.mu.Lock()
		parent := crdt.ElementID(crdt.RootID)
		if len(c.elems) > 0 {
			parent = c.elems[c.rng.Intn(len(c.elems))]
		}
		id := crdt.Identifier{ClientID: c.id, Counter: uint64(i) + 1}
		op := crdt.InsertOperation{
			OperationID: crdt.OperationID(id), DocumentID: c.doc.ID(), ClientID: c.id, LogicalClock: id.Counter,
			ParentElementID: parent, ElementID: crdt.ElementID(id), Value: rune('a' + c.rng.Intn(26)),
		}
		c.apply(op)
		mid := fmt.Sprintf("%d-%d", c.id, id.Counter)
		c.sentAt[mid] = time.Now()
		c.mu.Unlock()

		env, err := protocol.NewOperationEnvelope(c.doc.ID(), c.sid, mid, op)
		if err == nil {
			err = c.conn.WriteMessage(websocket.TextMessage, mustEncode(env))
		}
		if err != nil {
			c.fail("sending operation %d: %v", i+1, err)
			return
		}
	}
}

func mustEncode(env protocol.Envelope) []byte {
	data, err := protocol.Encode(env)
	if err != nil {
		panic(fmt.Sprintf("stress: encoding an envelope it just built: %v", err))
	}
	return data
}

// Run executes one stress run against cfg.URL. A non-nil error means the
// run could not be carried out (cannot connect, timed out); a run that
// completed but broke an invariant returns a Result with Violations.
func Run(ctx context.Context, cfg Config) (Result, error) {
	if cfg.Window <= 0 {
		cfg.Window = 64
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	clients := make([]*client, cfg.Clients)
	for i := range clients {
		conn, _, err := websocket.DefaultDialer.DialContext(ctx, cfg.URL, nil)
		if err != nil {
			return Result{}, fmt.Errorf("stress: client %d cannot connect to %s: %w", i+1, cfg.URL, err)
		}
		c := &client{
			id: uint64(i + 1), sid: fmt.Sprintf("stress-%d", i+1), conn: conn,
			doc: crdt.NewDocument(cfg.DocumentID), rng: rand.New(rand.NewSource(cfg.Seed + int64(i))),
			window: make(chan struct{}, cfg.Window), sentAt: make(map[string]time.Time), joined: make(chan struct{}),
		}
		clients[i] = c
		defer conn.Close()

		joinEnv := protocol.Envelope{
			Type: protocol.TypeJoinDocument, ProtocolVersion: protocol.CurrentProtocolVersion,
			DocumentID: cfg.DocumentID, ClientID: c.sid, Payload: json.RawMessage(`{}`),
		}
		if err := conn.WriteMessage(websocket.TextMessage, mustEncode(joinEnv)); err != nil {
			return Result{}, fmt.Errorf("stress: client %d join: %w", i+1, err)
		}
		go c.readLoop()
	}
	for _, c := range clients {
		select {
		case <-c.joined:
		case <-ctx.Done():
			return Result{}, fmt.Errorf("stress: timed out waiting for clients to join: %w", ctx.Err())
		}
	}

	total := cfg.Clients * cfg.OpsPerClient
	start := time.Now()
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.typeOps(cfg.OpsPerClient)
		}()
	}
	wg.Wait()

	// Everyone must now receive everyone else's operations, and every send must be acknowledged.
	for {
		done := true
		for _, c := range clients {
			c.mu.Lock()
			// Holding every operation is not enough: the last acknowledgements
			// may still be on the wire, and the run is not finished (nor its
			// latency measured) until every operation sent has been acknowledged.
			if c.applied < total || len(c.sentAt) > 0 {
				done = false
			}
			c.mu.Unlock()
		}
		if done {
			break
		}
		select {
		case <-ctx.Done():
			return Result{}, fmt.Errorf("stress: timed out before every client held every operation: %w", ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	elapsed := time.Since(start)

	res := Result{Clients: cfg.Clients, TotalOps: total, Elapsed: elapsed, OpsPerSecond: float64(total) / elapsed.Seconds(), Converged: true}
	var all []time.Duration
	var reference []byte
	for i, c := range clients {
		c.mu.Lock()
		res.Violations = append(res.Violations, c.failures...)
		all = append(all, c.latency...)
		state, err := c.doc.Snapshot()
		text := c.doc.Materialize()
		c.mu.Unlock()
		if err != nil {
			return Result{}, err
		}
		if i == 0 {
			reference = state
			res.Text = text
		} else if string(state) != string(reference) {
			res.Converged = false
			res.Violations = append(res.Violations, fmt.Sprintf("client %d holds a different document from client 1", c.id))
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	res.AckP50, res.AckP95, res.AckP99, res.AckMax = pct(all, 0.50), pct(all, 0.95), pct(all, 0.99), pct(all, 1)
	if len(all) != total {
		res.Violations = append(res.Violations, fmt.Sprintf("%d acknowledgements for %d operations", len(all), total))
	}
	return res, nil
}

func pct(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(float64(len(sorted)-1) * p)
	return sorted[i]
}
