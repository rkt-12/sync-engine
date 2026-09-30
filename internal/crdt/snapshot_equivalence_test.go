package crdt

import (
	"bytes"
	"math/rand"
	"testing"
)

// randomLog builds a random operation log in a valid server order: every
// insert's parent already exists, deletes may target elements that are
// already tombstoned (a repeat delete) or that have not been inserted yet
// (delete-before-insert, which the log can legitimately contain), and some
// operations are repeated verbatim (retries).
func randomLog(rng *rand.Rand, docID string, n int) []Operation {
	var (
		log       []Operation
		elements  []ElementID
		future    []ElementID // reserved ids whose insert comes later
		counters  = map[uint64]uint64{}
		nextCount = func(client uint64) uint64 { counters[client]++; return counters[client] }
	)
	for len(log) < n {
		client := uint64(rng.Intn(4) + 1)
		switch r := rng.Float64(); {
		case r < 0.55 || len(elements) == 0: // insert
			parent := ElementID(RootID)
			if len(elements) > 0 && rng.Intn(4) > 0 {
				parent = elements[rng.Intn(len(elements))]
			}
			var op InsertOperation
			if len(future) > 0 && rng.Intn(3) == 0 { // fulfil a reserved id
				id := future[0]
				future = future[1:]
				op = insertOp(docID, id.ClientID, id.Counter, parent, rune('a'+rng.Intn(26)))
			} else {
				op = insertOp(docID, client, nextCount(client), parent, rune('a'+rng.Intn(26)))
			}
			elements = append(elements, op.ElementID)
			log = append(log, op)
		case r < 0.85: // delete an existing element (possibly again)
			target := elements[rng.Intn(len(elements))]
			log = append(log, deleteOp(docID, client, nextCount(client), target))
		case r < 0.92: // delete-before-insert
			id := ElementID{ClientID: client, Counter: nextCount(client)}
			future = append(future, id)
			log = append(log, deleteOp(docID, client, nextCount(client), id))
		default: // retry of an earlier operation
			if len(log) > 0 {
				log = append(log, log[rng.Intn(len(log))])
			}
		}
	}
	return log
}

func applyAll(t *testing.T, d *Document, ops []Operation) {
	t.Helper()
	for _, op := range ops {
		if err := d.Apply(op); err != nil {
			t.Fatalf("Apply(%+v) failed: %v", op, err)
		}
	}
}

// TestSnapshotEquivalence is Invariant 8:
//
//	Materialize(Restore(snapshot) + Replay(opsAfter)) == Materialize(Replay(allOps))
//
// and, stronger, the two documents have byte-identical snapshots, so the
// whole state (tombstones, applied set, pending deletes), not only the
// visible text, matches. Every possible snapshot point is tried, and the
// tail replay is also tried starting early, because a snapshot whose
// recorded sequence is too low merely repeats idempotent work.
func TestSnapshotEquivalence(t *testing.T) {
	const seeds = 300
	for seed := int64(0); seed < seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		log := randomLog(rng, "doc", 30+rng.Intn(50))

		full := NewDocument("doc")
		applyAll(t, full, log)
		wantText := full.Materialize()
		wantState, err := full.Snapshot()
		if err != nil {
			t.Fatal(err)
		}

		for cut := 0; cut <= len(log); cut++ {
			prefix := NewDocument("doc")
			applyAll(t, prefix, log[:cut])
			snap, err := prefix.Snapshot()
			if err != nil {
				t.Fatal(err)
			}

			restored, err := RestoreDocument(snap)
			if err != nil {
				t.Fatalf("seed %d cut %d: RestoreDocument failed: %v", seed, cut, err)
			}
			overlap := 0
			if cut > 0 {
				overlap = rng.Intn(cut + 1) // replay starts this many operations too early
			}
			applyAll(t, restored, log[cut-overlap:])

			if got := restored.Materialize(); got != wantText {
				t.Fatalf("seed %d cut %d overlap %d: text %q, want %q", seed, cut, overlap, got, wantText)
			}
			gotState, _ := restored.Snapshot()
			if !bytes.Equal(gotState, wantState) {
				t.Fatalf("seed %d cut %d overlap %d: full state differs from replaying the whole log", seed, cut, overlap)
			}
		}
	}
}
