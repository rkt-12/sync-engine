package crdt

// VisibleElement is one non-tombstoned character together with its identity.
type VisibleElement struct {
	ID    ElementID
	Value rune
}

// VisibleElements returns every non-tombstoned element in document
// order. Unlike VisibleSequence it also carries the characters, which
// is what a revert needs to re-create text that was deleted since.
func (d *Document) VisibleElements() []VisibleElement {
	var out []VisibleElement
	d.walk(ElementID(RootID), func(id ElementID, el *element) {
		if !el.deleted {
			out = append(out, VisibleElement{ID: id, Value: el.value})
		}
	})
	return out
}

// HasElement reports whether an element with this id exists, deleted or not.
func (d *Document) HasElement(id ElementID) bool {
	_, ok := d.elements[id]
	return ok
}

// MaxCounter returns the highest counter among every operation applied
// to the document, or 0 when there are none. A server-authored operation
// uses MaxCounter()+1 so its logical clock is above everything the
// document has seen (Invariant 12).
//
// This relies on the project convention that an operation's logical
// clock equals its identifier's counter, as the client and the
// simulator both produce.
func (d *Document) MaxCounter() uint64 {
	var max uint64
	for id := range d.appliedOps {
		if id.Counter > max {
			max = id.Counter
		}
	}
	return max
}
