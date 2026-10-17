package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"sync-engine/internal/protocol"
)

// presenceOf returns (clientId, status) for each presence_update a client received, in order.
func presenceOf(c *fakeRoomClient) [][2]string {
	var out [][2]string
	for _, env := range c.received() {
		if env.Type != protocol.TypePresenceUpdate {
			continue
		}
		var p protocol.PresenceUpdatePayload
		_ = json.Unmarshal(env.Payload, &p)
		out = append(out, [2]string{env.ClientID, string(p.Status)})
	}
	return out
}

func cursorsOf(c *fakeRoomClient) []protocol.Envelope {
	var out []protocol.Envelope
	for _, env := range c.received() {
		if env.Type == protocol.TypeCursorUpdate {
			out = append(out, env)
		}
	}
	return out
}

func TestRoomPresence_JoinTellsNewcomerWhoIsHereAndOthersWhoCame(t *testing.T) {
	room := newTestRoom(t, newFakePersister(), "doc-1")
	a, b, c := newFakeRoomClient("a"), newFakeRoomClient("b"), newFakeRoomClient("c")

	room.Join(a)
	if got := presenceOf(a); len(got) != 0 {
		t.Errorf("the first client was told about presence: %v", got)
	}
	room.Join(b)
	room.Join(c)

	if got := presenceOf(a); len(got) != 2 || got[0] != [2]string{"b", "joined"} || got[1] != [2]string{"c", "joined"} {
		t.Errorf("a heard %v, want b then c joining", got)
	}
	if got := presenceOf(b); len(got) != 2 || got[0] != [2]string{"a", "joined"} || got[1] != [2]string{"c", "joined"} {
		t.Errorf("b heard %v, want a already here, then c joining", got)
	}
	got := presenceOf(c)
	if len(got) != 2 || !(got[0] == [2]string{"a", "joined"} && got[1] == [2]string{"b", "joined"} ||
		got[0] == [2]string{"b", "joined"} && got[1] == [2]string{"a", "joined"}) {
		t.Errorf("c heard %v, want a and b already present", got)
	}
}

func TestRoomPresence_LeaveIsAnnouncedOnce(t *testing.T) {
	room := newTestRoom(t, newFakePersister(), "doc-1")
	a, b := newFakeRoomClient("a"), newFakeRoomClient("b")
	room.Join(a)
	room.Join(b)

	room.Leave(b)
	room.Leave(b) // already gone

	got := presenceOf(a)
	if len(got) != 2 || got[1] != [2]string{"b", "left"} {
		t.Errorf("a heard %v, want b joined then left exactly once", got)
	}
}

func TestRoomPresence_ReplacedConnectionDoesNotAnnounceALeave(t *testing.T) {
	room := newTestRoom(t, newFakePersister(), "doc-1")
	watcher, oldB, newB := newFakeRoomClient("watcher"), newFakeRoomClient("b"), newFakeRoomClient("b")
	room.Join(watcher)
	room.Join(oldB)
	room.Join(newB)  // same id: replaces oldB
	room.Leave(oldB) // the old connection's pump finishing afterwards

	for _, p := range presenceOf(watcher) {
		if p[1] == "left" {
			t.Errorf("watcher saw %v: a reconnect must not look like a departure", p)
		}
	}
}

func TestRoomCursor_RelayedWithTheConnectionsIdNotTheSendersClaim(t *testing.T) {
	room := newTestRoom(t, newFakePersister(), "doc-1")
	a, b := newFakeRoomClient("a"), newFakeRoomClient("b")
	room.Join(a)
	room.Join(b)

	room.HandleCursorUpdate(a, protocol.CursorUpdatePayload{AfterElementIDClient: 7, AfterElementIDCounter: 3})

	got := cursorsOf(b)
	if len(got) != 1 || got[0].ClientID != "a" {
		t.Fatalf("b received %+v, want one cursor attributed to a", got)
	}
	var p protocol.CursorUpdatePayload
	_ = json.Unmarshal(got[0].Payload, &p)
	if p.AfterElementIDClient != 7 || p.AfterElementIDCounter != 3 {
		t.Errorf("cursor payload = %+v, want {7 3}", p)
	}
	if len(cursorsOf(a)) != 0 {
		t.Error("the sender received its own cursor back")
	}
}

func TestRoomCursor_NewcomerGetsExistingCursorsAndLeaverTakesTheirsAway(t *testing.T) {
	room := newTestRoom(t, newFakePersister(), "doc-1")
	a := newFakeRoomClient("a")
	room.Join(a)
	room.HandleCursorUpdate(a, protocol.CursorUpdatePayload{AfterElementIDClient: 1, AfterElementIDCounter: 4})

	late := newFakeRoomClient("late")
	room.Join(late)
	if got := cursorsOf(late); len(got) != 1 || got[0].ClientID != "a" {
		t.Fatalf("latecomer got %+v, want a's current cursor", got)
	}

	room.Leave(a)
	later := newFakeRoomClient("later")
	room.Join(later)
	if len(cursorsOf(later)) != 0 {
		t.Error("a departed client's cursor was handed to a newcomer")
	}
}

func TestRoomCursor_IgnoredFromAReplacedConnection(t *testing.T) {
	room := newTestRoom(t, newFakePersister(), "doc-1")
	watcher, oldB, newB := newFakeRoomClient("watcher"), newFakeRoomClient("b"), newFakeRoomClient("b")
	room.Join(watcher)
	room.Join(oldB)
	room.Join(newB)

	room.HandleCursorUpdate(oldB, protocol.CursorUpdatePayload{AfterElementIDClient: 1, AfterElementIDCounter: 1})
	if len(cursorsOf(watcher)) != 0 {
		t.Error("a cursor from a replaced connection was relayed")
	}
}

func TestDecodeCursorUpdate_RejectsHalfRootIds(t *testing.T) {
	for name, tc := range map[string]struct {
		c  protocol.CursorUpdatePayload
		ok bool
	}{
		"root":         {protocol.CursorUpdatePayload{}, true},
		"real element": {protocol.CursorUpdatePayload{AfterElementIDClient: 2, AfterElementIDCounter: 9}, true},
		"zero client":  {protocol.CursorUpdatePayload{AfterElementIDCounter: 9}, false},
		"zero counter": {protocol.CursorUpdatePayload{AfterElementIDClient: 2}, false},
	} {
		env, _ := protocol.NewCursorEnvelope("d", "c", tc.c)
		_, err := protocol.DecodeCursorUpdate(env)
		if (err == nil) != tc.ok {
			t.Errorf("%s: error = %v, want ok=%v", name, err, tc.ok)
		}
	}
	if _, err := protocol.DecodeCursorUpdate(protocol.Envelope{Type: protocol.TypeCursorUpdate, Payload: []byte(`"nope"`)}); err == nil {
		t.Error("a non-object payload was accepted")
	}
}

// fakeClock is a settable clock for the throttle tests.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func cursorAt(counter uint64) protocol.CursorUpdatePayload {
	return protocol.CursorUpdatePayload{AfterElementIDClient: 1, AfterElementIDCounter: counter}
}

func TestRoomCursor_ThrottlesPerClient(t *testing.T) {
	room := newTestRoom(t, newFakePersister(), "doc-1")
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	room.now = clock.now
	a, b, watcher := newFakeRoomClient("a"), newFakeRoomClient("b"), newFakeRoomClient("watcher")
	room.Join(a)
	room.Join(b)
	room.Join(watcher)

	for i := uint64(1); i <= 10; i++ { // ten updates inside one interval
		room.HandleCursorUpdate(a, cursorAt(i))
		clock.advance(time.Millisecond)
	}
	if got := len(cursorsOf(watcher)); got != 1 {
		t.Errorf("watcher got %d cursor updates from a burst of 10, want 1", got)
	}

	// The throttle is per client: b is not held back by a's burst.
	room.HandleCursorUpdate(b, cursorAt(1))
	if got := len(cursorsOf(watcher)); got != 2 {
		t.Errorf("after b's first update watcher has %d cursor updates, want 2", got)
	}

	// Once the interval has passed, a is relayed again.
	clock.advance(cursorMinInterval)
	room.HandleCursorUpdate(a, cursorAt(99))
	if got := len(cursorsOf(watcher)); got != 3 {
		t.Errorf("after the interval watcher has %d cursor updates, want 3", got)
	}
}

func TestRoomCursor_ADroppedUpdateIsStillRememberedForNewcomers(t *testing.T) {
	room := newTestRoom(t, newFakePersister(), "doc-1")
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	room.now = clock.now
	a := newFakeRoomClient("a")
	room.Join(a)

	room.HandleCursorUpdate(a, cursorAt(1))
	room.HandleCursorUpdate(a, cursorAt(2)) // inside the interval: not relayed

	late := newFakeRoomClient("late")
	room.Join(late)
	got := cursorsOf(late)
	if len(got) != 1 {
		t.Fatalf("latecomer got %d cursors, want 1", len(got))
	}
	var p protocol.CursorUpdatePayload
	_ = json.Unmarshal(got[0].Payload, &p)
	if p.AfterElementIDCounter != 2 {
		t.Errorf("latecomer was shown counter %d, want the newest (2)", p.AfterElementIDCounter)
	}
}

// Invariant 9: presence and cursors never reach the operation log or the document.
func TestRoomPresence_NeverTouchesTheOperationLogOrDocument(t *testing.T) {
	persister := newFakePersister()
	snaps := newFakeSnapshotStore()
	room, err := NewDocumentRoom(context.Background(), "doc-1", persister, WithSnapshots(snaps, 1))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := room.document.Snapshot()

	a, b := newFakeRoomClient("a"), newFakeRoomClient("b")
	for i := 0; i < 20; i++ {
		room.Join(a)
		room.Join(b)
		room.HandleCursorUpdate(a, cursorAt(uint64(i+1)))
		room.HandleCursorUpdate(b, protocol.CursorUpdatePayload{})
		room.Leave(a)
		room.Leave(b)
	}
	room.snapWG.Wait()

	if n := len(persister.opsByDoc["doc-1"]); n != 0 {
		t.Errorf("%d operations were written to the log by presence traffic", n)
	}
	if after, _ := room.document.Snapshot(); !bytes.Equal(before, after) {
		t.Error("presence traffic changed the document")
	}
	if got, _ := snaps.LoadSnapshots(context.Background(), "doc-1"); len(got) != 0 {
		t.Errorf("presence traffic triggered %d snapshots", len(got))
	}
	if room.lastSeq != 0 || room.opsSinceSnap != 0 {
		t.Errorf("room sequence bookkeeping moved (lastSeq %d, opsSinceSnap %d)", room.lastSeq, room.opsSinceSnap)
	}
}
