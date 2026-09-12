package crdt

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestSnapshot_ContainsTombstonesAppliedOpsAndPendingDeletes(t *testing.T) {
	d := NewDocument("doc")
	a := insertOp("doc", 1, 1, ElementID(RootID), 'a')
	mustApply(t, d, a)
	mustApply(t, d, deleteOp("doc", 1, 2, a.ElementID))                        // tombstone
	mustApply(t, d, deleteOp("doc", 2, 5, ElementID{ClientID: 3, Counter: 9})) // delete-before-insert

	data, err := d.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot failed: %v", err)
	}
	var got snapshotState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("snapshot is not valid JSON: %v", err)
	}
	if got.Version != SnapshotVersion || got.DocumentID != "doc" {
		t.Errorf("header = (%d, %q), want (%d, %q)", got.Version, got.DocumentID, SnapshotVersion, "doc")
	}
	if len(got.Elements) != 1 || !got.Elements[0].Deleted {
		t.Errorf("elements = %+v, want one tombstoned element", got.Elements)
	}
	if len(got.AppliedOps) != 3 {
		t.Errorf("appliedOps = %d entries, want 3 (insert + 2 deletes)", len(got.AppliedOps))
	}
	if len(got.PendingTombstones) != 1 {
		t.Errorf("pendingTombstones = %d entries, want 1", len(got.PendingTombstones))
	}
}

func TestSnapshot_IsDeterministicAcrossApplicationOrder(t *testing.T) {
	a := insertOp("doc", 1, 1, ElementID(RootID), 'a')
	b := insertOp("doc", 2, 1, ElementID(RootID), 'b') // concurrent sibling of a
	c := insertOp("doc", 1, 2, a.ElementID, 'c')
	del := deleteOp("doc", 2, 2, b.ElementID)

	first := NewDocument("doc")
	for _, op := range []Operation{a, b, c, del} {
		mustApply(t, first, op)
	}
	second := NewDocument("doc")
	for _, op := range []Operation{b, del, a, c} { // different arrival order, same operations
		mustApply(t, second, op)
	}

	s1, err1 := first.Snapshot()
	s2, err2 := second.Snapshot()
	if err1 != nil || err2 != nil {
		t.Fatalf("Snapshot failed: %v, %v", err1, err2)
	}
	if !bytes.Equal(s1, s2) {
		t.Errorf("snapshots differ for equivalent documents:\n%s\n%s", s1, s2)
	}
}

func TestSnapshot_EmptyDocument(t *testing.T) {
	data, err := NewDocument("empty").Snapshot()
	if err != nil {
		t.Fatalf("Snapshot failed: %v", err)
	}
	want := `{"version":1,"documentId":"empty","elements":[],"appliedOps":[],"pendingTombstones":[]}`
	if string(data) != want {
		t.Errorf("snapshot = %s, want %s", data, want)
	}
}

func mustApply(t *testing.T, d *Document, op Operation) {
	t.Helper()
	if err := d.Apply(op); err != nil {
		t.Fatalf("Apply(%+v) failed: %v", op, err)
	}
}
