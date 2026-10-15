package sync

import (
	"encoding/json"
	"testing"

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
