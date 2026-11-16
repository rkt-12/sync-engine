package sync

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sync-engine/internal/crdt"
	"sync-engine/internal/history"
	"sync-engine/internal/metrics"
	"sync-engine/internal/protocol"
	"sync-engine/internal/store"
)

func scrape(reg *metrics.Registry) string {
	var b strings.Builder
	reg.Write(&b)
	return b.String()
}

// newMeteredRoom builds a room that records into a fresh registry.
func newMeteredRoom(t *testing.T, persister Persister, opts ...RoomOption) (*DocumentRoom, *Metrics, *metrics.Registry) {
	t.Helper()
	reg := metrics.NewRegistry()
	m := NewMetrics(reg)
	room, err := NewDocumentRoom(context.Background(), "doc-1", persister, append([]RoomOption{WithMetrics(m)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return room, m, reg
}

func TestMetrics_OperationsAreCountedByOutcome(t *testing.T) {
	persister := newFakePersister()
	room, m, _ := newMeteredRoom(t, persister)
	client := newFakeRoomClient("c")
	room.Join(client)
	ctx := context.Background()

	op := insertOp(1, 1, crdt.ElementID(crdt.RootID), "doc-1", 'a')
	room.HandleOperation(ctx, client, op, "m1")                                                                    // accepted
	room.HandleOperation(ctx, client, op, "m1-retry")                                                              // the same operation again: a retry
	room.HandleOperation(ctx, client, insertOp(2, 1, crdt.ElementID(crdt.RootID), "other", 'x'), "m2")             // wrong document: rejected
	room.HandleOperation(ctx, client, insertOp(3, 5, crdt.ElementID{ClientID: 9, Counter: 9}, "doc-1", 'y'), "m3") // unknown parent: rejected

	got := map[string]uint64{}
	for _, r := range []string{"accepted", "duplicate", "rejected", "error"} {
		got[r] = m.Operations.With(r).Value()
	}
	if got["accepted"] != 1 || got["duplicate"] != 1 || got["rejected"] != 2 || got["error"] != 0 {
		t.Errorf("outcomes = %v, want accepted 1, duplicate 1, rejected 2, error 0", got)
	}
	if m.PersistSeconds.Count() != 2 {
		t.Errorf("persist timings = %d, want 2 (the accepted operation and the retry; rejected ones never reach the log)", m.PersistSeconds.Count())
	}
}

type failingPersister struct{ *fakePersister }

func (failingPersister) AppendOperation(context.Context, crdt.Operation) (int64, error) {
	return 0, errors.New("database unavailable")
}

func TestMetrics_AStorageFailureIsAnErrorNotARejection(t *testing.T) {
	room, m, _ := newMeteredRoom(t, failingPersister{newFakePersister()})
	client := newFakeRoomClient("c")
	room.Join(client)
	room.HandleOperation(context.Background(), client, insertOp(1, 1, crdt.ElementID(crdt.RootID), "doc-1", 'a'), "m")
	if m.Operations.With("error").Value() != 1 || m.Operations.With("rejected").Value() != 0 {
		t.Errorf("error=%d rejected=%d, want 1 and 0", m.Operations.With("error").Value(), m.Operations.With("rejected").Value())
	}
}

func TestMetrics_BatchesCountEachOperation(t *testing.T) {
	room, m, _ := newMeteredRoom(t, newFakePersister())
	client := newFakeRoomClient("c")
	room.Join(client)
	a := insertOp(1, 1, crdt.ElementID(crdt.RootID), "doc-1", 'a')
	b := insertOp(1, 2, a.ElementID, "doc-1", 'b')
	if err := room.HandleOperationBatch(context.Background(), client, []crdt.Operation{a, b}, "batch"); err != nil {
		t.Fatal(err)
	}
	if m.Operations.With("accepted").Value() != 2 {
		t.Errorf("accepted = %d, want 2", m.Operations.With("accepted").Value())
	}
}

func TestMetrics_BroadcastsAreCountedSentOrDropped(t *testing.T) {
	room, m, _ := newMeteredRoom(t, newFakePersister())
	sender, ok, slow := newFakeRoomClient("sender"), newFakeRoomClient("ok"), newFakeRoomClient("slow")
	slow.enqueueFails = true
	room.Join(sender)
	room.Join(ok)
	room.Join(slow)

	// An ephemeral message (a cursor) the slow client cannot take is dropped and counted, and the client stays connected.
	room.HandleCursorUpdate(sender, cursorAt(1))
	if m.Broadcasts.With("ephemeral", "sent").Value() == 0 || m.Broadcasts.With("ephemeral", "dropped").Value() != 1 {
		t.Errorf("ephemeral sent=%d dropped=%d, want sent > 0 and dropped 1",
			m.Broadcasts.With("ephemeral", "sent").Value(), m.Broadcasts.With("ephemeral", "dropped").Value())
	}
	if slow.isClosed() {
		t.Error("a slow client was closed for a dropped ephemeral message")
	}

	// An operation it cannot take is dropped, counted, and the client is closed.
	room.HandleOperation(context.Background(), sender, insertOp(1, 1, crdt.ElementID(crdt.RootID), "doc-1", 'a'), "m")
	if m.Broadcasts.With("operation", "sent").Value() != 1 || m.Broadcasts.With("operation", "dropped").Value() != 1 {
		t.Errorf("operation broadcast sent=%d dropped=%d, want 1 and 1",
			m.Broadcasts.With("operation", "sent").Value(), m.Broadcasts.With("operation", "dropped").Value())
	}
	if !slow.isClosed() {
		t.Error("a client that cannot keep up with operations was not closed")
	}
}

func TestMetrics_CursorsRelayedAndThrottled(t *testing.T) {
	room, m, _ := newMeteredRoom(t, newFakePersister())
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	room.now = clock.now
	a, b := newFakeRoomClient("a"), newFakeRoomClient("b")
	room.Join(a)
	room.Join(b)

	for i := uint64(1); i <= 5; i++ {
		room.HandleCursorUpdate(a, cursorAt(i))
	}
	if m.Cursors.With("relayed").Value() != 1 || m.Cursors.With("throttled").Value() != 4 {
		t.Errorf("relayed=%d throttled=%d, want 1 and 4", m.Cursors.With("relayed").Value(), m.Cursors.With("throttled").Value())
	}
}

func TestMetrics_SyncsSnapshotsRoomOpenAndReverts(t *testing.T) {
	ctx := context.Background()
	persister, snaps := newFakePersister(), newFakeSnapshotStore()
	room, m, _ := newMeteredRoom(t, persister, WithSnapshots(snaps, 3), WithHistory(persister))
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "abcdef")
	room.snapWG.Wait()

	if m.Snapshots.With("saved").Value() == 0 || m.SnapshotSeconds.Count() == 0 {
		t.Error("snapshot saves were not counted and timed")
	}
	if m.RoomOpenSeconds.With("log").Count() != 1 {
		t.Errorf("room open timings from the log = %d, want 1", m.RoomOpenSeconds.With("log").Count())
	}

	room.SendInitialSync(ctx, client)
	room.HandleSyncRequest(ctx, client, 2)
	if m.Syncs.With("initial").Value() != 1 || m.Syncs.With("incremental").Value() != 1 {
		t.Errorf("syncs initial=%d incremental=%d, want 1 and 1", m.Syncs.With("initial").Value(), m.Syncs.With("incremental").Value())
	}

	if _, err := room.Revert(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := room.Revert(ctx, 3); err != nil { // already there
		t.Fatal(err)
	}
	if _, err := room.Revert(ctx, 999); !errors.Is(err, history.ErrBeyondLatest) {
		t.Fatalf("error = %v", err)
	}
	if m.Reverts.With("applied").Value() != 1 || m.Reverts.With("noop").Value() != 1 {
		t.Errorf("reverts applied=%d noop=%d, want 1 and 1", m.Reverts.With("applied").Value(), m.Reverts.With("noop").Value())
	}

	// A room recovered from a snapshot is timed under its own source.
	reg2 := metrics.NewRegistry()
	m2 := NewMetrics(reg2)
	if _, err := NewDocumentRoom(ctx, "doc-1", persister, WithSnapshots(snaps, 3), WithMetrics(m2)); err != nil {
		t.Fatal(err)
	}
	if m2.RoomOpenSeconds.With("snapshot").Count() != 1 {
		t.Errorf("room open from a snapshot not timed: %s", scrape(reg2))
	}
}

func TestMetrics_SnapshotFailuresAreCounted(t *testing.T) {
	room, m, _ := newMeteredRoom(t, newFakePersister(), WithSnapshots(failingSnapshots{}, 2))
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "abc")
	room.snapWG.Wait()
	if m.Snapshots.With("failed").Value() == 0 || m.Snapshots.With("saved").Value() != 0 {
		t.Errorf("failed=%d saved=%d", m.Snapshots.With("failed").Value(), m.Snapshots.With("saved").Value())
	}
}

// A room built without WithMetrics must work exactly as before.
func TestMetrics_RoomsWithoutMetricsStillWork(t *testing.T) {
	room := newTestRoom(t, newFakePersister(), "doc-1")
	client := newFakeRoomClient("c")
	room.Join(client)
	if err := room.HandleOperation(context.Background(), client, insertOp(1, 1, crdt.ElementID(crdt.RootID), "doc-1", 'a'), "m"); err != nil {
		t.Fatal(err)
	}
}

// End to end against real Postgres and a real WebSocket: the scrape shows what happened.
func TestEndToEnd_MetricsScrapeReflectsRealTraffic(t *testing.T) {
	_, pool := testServer(t)
	docID := e2eDocumentID(t)
	createDoc(t, store.NewDocumentStore(pool), docID)

	reg := metrics.NewRegistry()
	srv := NewServer(store.NewOperationStore(pool), store.NewDocumentStore(pool), time.Minute, WithMetrics(NewMetrics(reg)))
	RegisterGauges(reg, srv)
	httpSrv := httptest.NewServer(http.HandlerFunc(srv.ServeWS))
	defer httpSrv.Close()

	alice := dialTestServer(t, httpSrv.URL, docID, "alice")
	alice.receiveType(protocol.TypeInitialSync)
	bob := dialTestServer(t, httpSrv.URL, docID, "bob")
	bob.receiveType(protocol.TypeInitialSync)

	op := crdt.InsertOperation{
		OperationID: crdt.OperationID{ClientID: 1, Counter: 1}, DocumentID: docID, ClientID: 1, LogicalClock: 1,
		ParentElementID: crdt.ElementID(crdt.RootID), ElementID: crdt.ElementID{ClientID: 1, Counter: 1}, Value: 'z',
	}
	env, _ := protocol.NewOperationEnvelope(docID, "alice", "m1", op)
	alice.send(env)
	alice.receiveType(protocol.TypeAcknowledgement)
	bob.receiveType(protocol.TypeOperation)

	out := scrape(reg)
	for _, want := range []string{
		"syncengine_connections 2\n",
		"syncengine_rooms 1\n",
		"syncengine_connections_total 2\n",
		`syncengine_operations_total{result="accepted"} 1` + "\n",
		`syncengine_syncs_total{kind="initial"} 2` + "\n",
		`syncengine_broadcast_messages_total{kind="operation",result="sent"} 1` + "\n",
		"syncengine_operation_persist_seconds_count 1\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("scrape lacks %q:\n%s", strings.TrimSpace(want), out)
		}
	}
}
