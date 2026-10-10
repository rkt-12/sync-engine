package sync

import (
	"context"
	"errors"
	"testing"

	"sync-engine/internal/crdt"
	"sync-engine/internal/history"
	"sync-engine/internal/protocol"
)

func newRevertRoom(t *testing.T, persister *fakePersister, extra ...RoomOption) *DocumentRoom {
	t.Helper()
	opts := append([]RoomOption{WithHistory(persister)}, extra...)
	room, err := NewDocumentRoom(context.Background(), "doc-1", persister, opts...)
	if err != nil {
		t.Fatalf("NewDocumentRoom failed: %v", err)
	}
	return room
}

func TestRoomRevert_AppendsOperationsKeepsHistoryAndBroadcasts(t *testing.T) {
	ctx := context.Background()
	persister := newFakePersister()
	room := newRevertRoom(t, persister)
	author, watcher := newFakeRoomClient("author"), newFakeRoomClient("watcher")
	room.Join(author)
	room.Join(watcher)
	typeText(t, room, author, 1, 1, crdt.ElementID(crdt.RootID), "hello") // seq 1..5

	before := append([]crdt.Operation(nil), persister.opsByDoc["doc-1"]...)

	res, err := room.Revert(ctx, 2) // back to "he"
	if err != nil {
		t.Fatalf("Revert failed: %v", err)
	}
	if res.Appended != 3 { // three characters typed after version 2 are deleted
		t.Errorf("appended %d operations, want 3", res.Appended)
	}
	if got := room.document.Materialize(); got != "he" {
		t.Errorf("text after revert = %q, want %q", got, "he")
	}

	// History is untouched: the original operations are still the first five, unchanged.
	after := persister.opsByDoc["doc-1"]
	if len(after) != 5+res.Appended {
		t.Fatalf("log has %d operations, want %d", len(after), 5+res.Appended)
	}
	for i, op := range before {
		if after[i] != op {
			t.Errorf("history entry %d was changed by the revert", i+1)
		}
	}
	if res.LatestSequence != int64(len(after)) {
		t.Errorf("LatestSequence = %d, want %d", res.LatestSequence, len(after))
	}

	// Every connected client, the author included, hears about it as a batch.
	for name, c := range map[string]*fakeRoomClient{"author": author, "watcher": watcher} {
		got := false
		for _, env := range c.received() {
			got = got || env.Type == protocol.TypeOperationBatch
		}
		if !got {
			t.Errorf("%s received no operation_batch for the revert", name)
		}
	}

	// A room rebuilt from the log reads the same.
	rebuilt := newRevertRoom(t, persister)
	if got := rebuilt.document.Materialize(); got != "he" {
		t.Errorf("rebuilt room text = %q, want %q", got, "he")
	}
}

func TestRoomRevert_CanBeRevertedItself(t *testing.T) {
	ctx := context.Background()
	persister := newFakePersister()
	room := newRevertRoom(t, persister)
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "hello")

	if _, err := room.Revert(ctx, 2); err != nil { // "he"
		t.Fatal(err)
	}
	if _, err := room.Revert(ctx, 5); err != nil { // undo the revert: back to "hello"
		t.Fatal(err)
	}
	if got := room.document.Materialize(); got != "hello" {
		t.Errorf("text = %q, want %q", got, "hello")
	}
}

func TestRoomRevert_ToTheCurrentVersionDoesNothing(t *testing.T) {
	persister := newFakePersister()
	room := newRevertRoom(t, persister)
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "abc")
	seen := len(client.received())

	res, err := room.Revert(context.Background(), 3)
	if err != nil || res.Appended != 0 || res.LatestSequence != 3 {
		t.Errorf("Revert = (%+v, %v), want nothing appended, latest 3", res, err)
	}
	if len(client.received()) != seen {
		t.Error("a no-op revert broadcast something")
	}
}

func TestRoomRevert_Errors(t *testing.T) {
	ctx := context.Background()
	persister := newFakePersister()
	room := newRevertRoom(t, persister)
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "abc")

	if _, err := room.Revert(ctx, 99); !errors.Is(err, history.ErrBeyondLatest) {
		t.Errorf("revert beyond the log: error = %v, want ErrBeyondLatest", err)
	}
	if _, err := room.Revert(ctx, -1); err == nil {
		t.Error("negative sequence accepted")
	}
	if got := room.document.Materialize(); got != "abc" {
		t.Errorf("a failed revert changed the text to %q", got)
	}

	bare, _ := NewDocumentRoom(ctx, "doc-2", newFakePersister())
	if _, err := bare.Revert(ctx, 0); !errors.Is(err, ErrHistoryUnavailable) {
		t.Errorf("room without history: error = %v, want ErrHistoryUnavailable", err)
	}
}

func TestRoomRevert_WorksTogetherWithSnapshots(t *testing.T) {
	ctx := context.Background()
	persister, snaps := newFakePersister(), newFakeSnapshotStore()
	room := newRevertRoom(t, persister, WithSnapshots(snaps, 3))
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "abcdefgh") // snapshots along the way
	room.snapWG.Wait()

	if _, err := room.Revert(ctx, 4); err != nil { // version 4 reaches back past newer snapshots
		t.Fatal(err)
	}
	room.snapWG.Wait()
	if got := room.document.Materialize(); got != "abcd" {
		t.Errorf("text = %q, want %q", got, "abcd")
	}

	rebuilt := newRevertRoom(t, persister, WithSnapshots(snaps, 3))
	a, _ := room.document.Snapshot()
	b, _ := rebuilt.document.Snapshot()
	if string(a) != string(b) {
		t.Error("room rebuilt from snapshot + log differs from the room that performed the revert")
	}
}
