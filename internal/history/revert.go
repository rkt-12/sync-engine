package history

import (
	"errors"
	"fmt"

	"sync-engine/internal/crdt"
)

// RevertClientID is the CRDT client id under which the server authors
// the operations of a revert. Browser clients draw ids below 0x7fffffff,
// and it stays within JavaScript's safe-integer range so the operations
// can be broadcast to them.
const RevertClientID uint64 = 0x7fffffff

// ErrNotAPrefix is returned when the target contains an element the
// current document does not, so it cannot be an earlier version of it.
var ErrNotAPrefix = errors.New("history: target is not an earlier version of the current document")

// PlanRevert returns new operations which, applied to current, make it
// read the way target does. target must be an earlier version of
// current (the state at some log prefix), as StateAt returns.
//
// History is never rewritten: the CRDT cannot un-delete, so the plan
// only ever adds operations.
//   - A character visible now but not in target was typed after that
//     version: a delete operation tombstones it.
//   - A character in target but deleted since is re-created as a new
//     element with the same value, inserted directly after its
//     predecessor in target.
//   - A character visible in both is left alone, so edits to untouched
//     text, and other users' cursors in it, are not disturbed.
//
// Why the result reads exactly like target: the elements kept are the
// ones visible in both documents, and every document is the same tree
// of the same elements, so those appear in the same relative order in
// each. A re-created element is the newest child of its predecessor, so
// it sorts first among that predecessor's children (RGA orders siblings
// newest first) and lands immediately after it.
//
// Operation counters start at firstCounter, one per operation; the
// caller picks it above the document's MaxCounter. The plan is empty
// when current already reads as target.
//
// shortcut: characters are matched by identity, not by value, so text a
// revert re-created is replaced again by a later revert to another
// version, even if unchanged; upgrade to a value diff (LCS) if that churn
// matters. The cost is linear in the document, which an LCS is not.
func PlanRevert(current, target *crdt.Document, clientID, firstCounter uint64) ([]crdt.Operation, error) {
	if current.ID() != target.ID() {
		return nil, fmt.Errorf("history: documents differ: %q vs %q", current.ID(), target.ID())
	}
	docID := current.ID()

	// A document that already reads as target needs nothing. Without this
	// a repeated revert would swap characters re-created by the first one
	// for newer copies of themselves, since matching below is by identity.
	if current.Materialize() == target.Materialize() {
		return nil, nil
	}

	targetSeq := target.VisibleElements()
	inTarget := make(map[crdt.ElementID]struct{}, len(targetSeq))
	for _, el := range targetSeq {
		if !current.HasElement(el.ID) {
			return nil, fmt.Errorf("%w: element %+v", ErrNotAPrefix, el.ID)
		}
		inTarget[el.ID] = struct{}{}
	}

	counter := firstCounter
	next := func() uint64 { c := counter; counter++; return c }

	var ops []crdt.Operation

	currentVisible := current.VisibleElements()
	visibleNow := make(map[crdt.ElementID]struct{}, len(currentVisible))
	for _, el := range currentVisible {
		visibleNow[el.ID] = struct{}{}
		if _, keep := inTarget[el.ID]; !keep {
			c := next()
			ops = append(ops, crdt.DeleteOperation{
				OperationID:     crdt.OperationID{ClientID: clientID, Counter: c},
				DocumentID:      docID,
				ClientID:        clientID,
				LogicalClock:    c,
				TargetElementID: el.ID,
			})
		}
	}

	prev := crdt.ElementID(crdt.RootID)
	for _, el := range targetSeq {
		if _, stillThere := visibleNow[el.ID]; stillThere {
			prev = el.ID
			continue
		}
		c := next()
		id := crdt.Identifier{ClientID: clientID, Counter: c}
		ops = append(ops, crdt.InsertOperation{
			OperationID:     crdt.OperationID(id),
			DocumentID:      docID,
			ClientID:        clientID,
			LogicalClock:    c,
			ParentElementID: prev,
			ElementID:       crdt.ElementID(id),
			Value:           el.Value,
		})
		prev = crdt.ElementID(id)
	}
	return ops, nil
}
