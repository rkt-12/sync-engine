package sync

import (
	"context"
	"sync"
	"testing"

	"sync-engine/internal/crdt"
	"sync-engine/internal/store"
)

// fakeSnapshotStore is an in-memory SnapshotStore, newest snapshot first.
type fakeSnapshotStore struct {
	mu    sync.Mutex
	snaps map[string][]store.Snapshot
}

func newFakeSnapshotStore() *fakeSnapshotStore {
	return &fakeSnapshotStore{snaps: make(map[string][]store.Snapshot)}
}

func (f *fakeSnapshotStore) SaveSnapshot(_ context.Context, documentID string, state []byte, seq int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	version := int64(len(f.snaps[documentID]) + 1)
	f.snaps[documentID] = append([]store.Snapshot{{Version: version, State: state, IncludedUpToSeq: seq}}, f.snaps[documentID]...)
	return nil
}

func (f *fakeSnapshotStore) LoadSnapshots(_ context.Context, documentID string) ([]store.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.Snapshot(nil), f.snaps[documentID]...), nil
}

// typeText sends text through the room one character at a time, each
// character a child of the previous one, and returns the room's text.
func typeText(t *testing.T, room *DocumentRoom, from RoomClient, clientID uint64, startCounter uint64, parent crdt.ElementID, text string) crdt.ElementID {
	t.Helper()
	for i, ch := range text {
		op := insertOp(clientID, startCounter+uint64(i), parent, room.documentID, ch)
		if err := room.HandleOperation(context.Background(), from, op, "m"); err != nil {
			t.Fatalf("HandleOperation failed: %v", err)
		}
		parent = op.ElementID
	}
	return parent
}

func TestDocumentRoom_SavesSnapshotEveryNOperations(t *testing.T) {
	persister, snaps := newFakePersister(), newFakeSnapshotStore()
	room, err := NewDocumentRoom(context.Background(), "doc-1", persister, WithSnapshots(snaps, 5))
	if err != nil {
		t.Fatal(err)
	}
	client := newFakeRoomClient("c")
	room.Join(client)

	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "abcdefghijkl") // 12 ops
	room.snapWG.Wait()

	got, _ := snaps.LoadSnapshots(context.Background(), "doc-1")
	if len(got) == 0 {
		t.Fatal("no snapshot saved after 12 operations with every=5")
	}
	if got[0].IncludedUpToSeq <= 0 || got[0].IncludedUpToSeq > 12 {
		t.Errorf("newest snapshot covers seq %d, want 1..12", got[0].IncludedUpToSeq)
	}
}

func TestNewDocumentRoom_RecoversFromSnapshotAndReplaysOnlyTheTail(t *testing.T) {
	persister, snaps := newFakePersister(), newFakeSnapshotStore()
	ctx := context.Background()
	room, _ := NewDocumentRoom(ctx, "doc-1", persister, WithSnapshots(snaps, 4))
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "hello world") // 11 ops
	room.snapWG.Wait()

	// A different persister proves recovery really starts from the
	// snapshot: it only knows the operations after it.
	snap, _ := snaps.LoadSnapshots(ctx, "doc-1")
	tailOnly := newFakePersister()
	tailOnly.nextSeq = snap[0].IncludedUpToSeq // so the tail keeps its original sequence numbers
	for _, op := range persister.opsByDoc["doc-1"][snap[0].IncludedUpToSeq:] {
		tailOnly.AppendOperation(ctx, op)
	}

	rebuilt, err := NewDocumentRoom(ctx, "doc-1", tailOnly, WithSnapshots(snaps, 4))
	if err != nil {
		t.Fatalf("NewDocumentRoom failed: %v", err)
	}
	if got := rebuilt.document.Materialize(); got != "hello world" {
		t.Errorf("recovered text = %q, want %q", got, "hello world")
	}
}

func TestNewDocumentRoom_FallsBackToTheLogWhenSnapshotIsCorrupt(t *testing.T) {
	persister, snaps := newFakePersister(), newFakeSnapshotStore()
	ctx := context.Background()
	room, _ := NewDocumentRoom(ctx, "doc-1", persister)
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "abc")

	snaps.SaveSnapshot(ctx, "doc-1", []byte("not a snapshot"), 3)

	rebuilt, err := NewDocumentRoom(ctx, "doc-1", persister, WithSnapshots(snaps, 4))
	if err != nil {
		t.Fatalf("NewDocumentRoom failed: %v", err)
	}
	if got := rebuilt.document.Materialize(); got != "abc" {
		t.Errorf("text after fallback = %q, want %q", got, "abc")
	}
}

func TestNewDocumentRoom_SkipsACorruptNewestSnapshotForAnOlderOne(t *testing.T) {
	persister, snaps := newFakePersister(), newFakeSnapshotStore()
	ctx := context.Background()
	room, _ := NewDocumentRoom(ctx, "doc-1", persister)
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "abcd")

	good := crdt.NewDocument("doc-1")
	good.ApplyBatch(persister.opsByDoc["doc-1"][:2])
	state, _ := good.Snapshot()
	snaps.SaveSnapshot(ctx, "doc-1", state, 2)
	snaps.SaveSnapshot(ctx, "doc-1", []byte("garbage"), 4) // newest, unusable

	rebuilt, err := NewDocumentRoom(ctx, "doc-1", persister, WithSnapshots(snaps, 0))
	if err != nil {
		t.Fatal(err)
	}
	if got := rebuilt.document.Materialize(); got != "abcd" {
		t.Errorf("text = %q, want %q (older snapshot + tail)", got, "abcd")
	}
}

func TestNewDocumentRoom_IgnoresASnapshotOfAnotherDocument(t *testing.T) {
	persister, snaps := newFakePersister(), newFakeSnapshotStore()
	ctx := context.Background()
	other := crdt.NewDocument("someone-else")
	other.Apply(insertOp(9, 1, crdt.ElementID(crdt.RootID), "someone-else", 'X'))
	state, _ := other.Snapshot()
	snaps.SaveSnapshot(ctx, "doc-1", state, 1)

	room, err := NewDocumentRoom(ctx, "doc-1", persister, WithSnapshots(snaps, 0))
	if err != nil {
		t.Fatal(err)
	}
	if got := room.document.Materialize(); got != "" {
		t.Errorf("text = %q, want empty (foreign snapshot must be ignored)", got)
	}
}
