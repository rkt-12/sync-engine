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

// RestoreDocument rebuilds a Document from Snapshot output. A snapshot
// is read back from storage, so it is validated like any untrusted
// input: a corrupt one must be rejected (the caller falls back to
// replaying the log) and never produce a half-valid document.
//
// Checked: format version; a document id; no duplicate elements; every
// parent present (or root); every element reachable from the root, which
// rules out parent cycles.
func RestoreDocument(data []byte) (*Document, error) {
	var state snapshotState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("%w: decoding: %v", ErrInvalidSnapshot, err)
	}
	if state.Version != SnapshotVersion {
		return nil, fmt.Errorf("%w: version %d, this build reads version %d", ErrInvalidSnapshot, state.Version, SnapshotVersion)
	}
	if state.DocumentID == "" {
		return nil, fmt.Errorf("%w: missing document id", ErrInvalidSnapshot)
	}

	d := NewDocument(state.DocumentID)
	for _, e := range state.Elements {
		id := ElementID(e.ID)
		if id.IsRoot() {
			return nil, fmt.Errorf("%w: element has the root id", ErrInvalidSnapshot)
		}
		if _, dup := d.elements[id]; dup {
			return nil, fmt.Errorf("%w: duplicate element %+v", ErrInvalidSnapshot, e.ID)
		}
		d.elements[id] = &element{id: id, parent: ElementID(e.Parent), value: e.Value, deleted: e.Deleted}
	}
	for _, e := range state.Elements {
		parent := ElementID(e.Parent)
		if _, ok := d.elements[parent]; !ok && !parent.IsRoot() {
			return nil, fmt.Errorf("%w: element %+v has unknown parent %+v", ErrInvalidSnapshot, e.ID, e.Parent)
		}
		// Sibling order is a pure function of the identifiers, so the
		// arrival order of this loop does not matter.
		d.insertSorted(parent, ElementID(e.ID))
	}
	reachable := 0
	d.walk(ElementID(RootID), func(ElementID, *element) { reachable++ })
	if reachable != len(d.elements) {
		return nil, fmt.Errorf("%w: %d of %d elements are unreachable from the root (parent cycle)", ErrInvalidSnapshot, len(d.elements)-reachable, len(d.elements))
	}

	for _, id := range state.AppliedOps {
		d.appliedOps[OperationID(id)] = struct{}{}
	}
	for _, id := range state.PendingTombstones {
		d.pendingTombstones[ElementID(id)] = struct{}{}
	}
	return d, nil
}
