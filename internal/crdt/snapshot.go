package crdt

import (
	"encoding/json"
	"fmt"
	"sort"
)

// SnapshotVersion is the format version written into every snapshot.
// Restore (Phase 8, part 3) refuses a version it does not know.
const SnapshotVersion = 1

// snapshotState is the serialized form of a Document: everything needed
// to rebuild it exactly, and nothing derived. The children index is
// derived (sibling order is a pure function of the identifiers), so it
// is not stored.
type snapshotState struct {
	Version           int               `json:"version"`
	DocumentID        string            `json:"documentId"`
	Elements          []snapshotElement `json:"elements"`
	AppliedOps        []Identifier      `json:"appliedOps"`
	PendingTombstones []Identifier      `json:"pendingTombstones"`
}

type snapshotElement struct {
	ID      Identifier `json:"id"`
	Parent  Identifier `json:"parent"`
	Value   rune       `json:"value"`
	Deleted bool       `json:"deleted"`
}

// Snapshot serializes the document's complete state, tombstones, the
// applied-operation set and pending deletes included. The output is
// deterministic: two documents that hold the same operations produce
// identical bytes whatever order those operations arrived in, because
// every collection is sorted by identifier. That makes "equivalent
// state" checkable as plain byte equality (Invariant 8).
//
// Snapshot only reads the document; the caller must hold whatever lock
// protects it.
func (d *Document) Snapshot() ([]byte, error) {
	state := snapshotState{
		Version:           SnapshotVersion,
		DocumentID:        d.id,
		Elements:          make([]snapshotElement, 0, len(d.elements)),
		AppliedOps:        make([]Identifier, 0, len(d.appliedOps)),
		PendingTombstones: make([]Identifier, 0, len(d.pendingTombstones)),
	}
	for id, el := range d.elements {
		state.Elements = append(state.Elements, snapshotElement{
			ID: Identifier(id), Parent: Identifier(el.parent), Value: el.value, Deleted: el.deleted,
		})
	}
	for id := range d.appliedOps {
		state.AppliedOps = append(state.AppliedOps, Identifier(id))
	}
	for id := range d.pendingTombstones {
		state.PendingTombstones = append(state.PendingTombstones, Identifier(id))
	}

	sort.Slice(state.Elements, func(i, j int) bool { return state.Elements[i].ID.Less(state.Elements[j].ID) })
	sortIdentifiers(state.AppliedOps)
	sortIdentifiers(state.PendingTombstones)

	data, err := json.Marshal(state)
	if err != nil {
		return nil, fmt.Errorf("crdt: encoding snapshot of document %q: %w", d.id, err)
	}
	return data, nil
}

func sortIdentifiers(ids []Identifier) {
	sort.Slice(ids, func(i, j int) bool { return ids[i].Less(ids[j]) })
}
