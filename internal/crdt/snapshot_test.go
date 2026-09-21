package crdt

import (
	"bytes"
	"encoding/json"
	"errors"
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

func TestRestoreDocument_RoundTripKeepsEverything(t *testing.T) {
	d := NewDocument("doc")
	a := insertOp("doc", 1, 1, ElementID(RootID), 'a')
	b := insertOp("doc", 2, 1, ElementID(RootID), 'b')
	c := insertOp("doc", 1, 2, a.ElementID, 'c')
	for _, op := range []Operation{a, b, c, deleteOp("doc", 2, 2, b.ElementID), deleteOp("doc", 3, 7, ElementID{ClientID: 4, Counter: 4})} {
		mustApply(t, d, op)
	}

	data, _ := d.Snapshot()
	restored, err := RestoreDocument(data)
	if err != nil {
		t.Fatalf("RestoreDocument failed: %v", err)
	}
	if restored.Materialize() != d.Materialize() {
		t.Errorf("Materialize = %q, want %q", restored.Materialize(), d.Materialize())
	}
	again, _ := restored.Snapshot()
	if !bytes.Equal(again, data) {
		t.Errorf("re-snapshot of a restored document differs:\n%s\n%s", again, data)
	}

	// The restored document keeps working: duplicates stay no-ops, and a
	// pending delete still fires when its target finally arrives.
	mustApply(t, restored, a)
	late := insertOp("doc", 4, 4, ElementID(RootID), 'z')
	mustApply(t, restored, late)
	if got := restored.Materialize(); got != "ac" {
		t.Errorf("after applying the awaited insert, Materialize = %q, want %q (z deleted by the pending tombstone)", got, "ac")
	}
}

func TestRestoreDocument_RejectsCorruptSnapshots(t *testing.T) {
	cases := map[string]string{
		"not json":        `{`,
		"wrong version":   `{"version":99,"documentId":"d","elements":[],"appliedOps":[],"pendingTombstones":[]}`,
		"no document id":  `{"version":1,"documentId":"","elements":[],"appliedOps":[],"pendingTombstones":[]}`,
		"root as element": `{"version":1,"documentId":"d","elements":[{"id":{"clientId":0,"counter":0},"parent":{"clientId":0,"counter":0},"value":97,"deleted":false}],"appliedOps":[],"pendingTombstones":[]}`,
		"duplicate":       `{"version":1,"documentId":"d","elements":[{"id":{"clientId":1,"counter":1},"parent":{"clientId":0,"counter":0},"value":97,"deleted":false},{"id":{"clientId":1,"counter":1},"parent":{"clientId":0,"counter":0},"value":98,"deleted":false}],"appliedOps":[],"pendingTombstones":[]}`,
		"unknown parent":  `{"version":1,"documentId":"d","elements":[{"id":{"clientId":1,"counter":1},"parent":{"clientId":9,"counter":9},"value":97,"deleted":false}],"appliedOps":[],"pendingTombstones":[]}`,
		"parent cycle":    `{"version":1,"documentId":"d","elements":[{"id":{"clientId":1,"counter":1},"parent":{"clientId":1,"counter":2},"value":97,"deleted":false},{"id":{"clientId":1,"counter":2},"parent":{"clientId":1,"counter":1},"value":98,"deleted":false}],"appliedOps":[],"pendingTombstones":[]}`,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := RestoreDocument([]byte(data)); !errors.Is(err, ErrInvalidSnapshot) {
				t.Errorf("RestoreDocument error = %v, want ErrInvalidSnapshot", err)
			}
		})
	}
}
