package history

import (
	"context"
	"errors"
	"math/rand"
	"testing"

	"sync-engine/internal/crdt"
	"sync-engine/internal/store"
)

// memLog is an in-memory operation log; entry i has sequence i+1.
type memLog struct{ entries []store.HistoryEntry }

func (m *memLog) LoadHistory(_ context.Context, _ string, after, upTo int64, limit int) ([]store.HistoryEntry, bool, error) {
	var out []store.HistoryEntry
	for _, e := range m.entries {
		if e.Sequence <= after || (upTo > 0 && e.Sequence > upTo) {
			continue
		}
		if len(out) == limit {
			return out, true, nil
		}
		out = append(out, e)
	}
	return out, false, nil
}

func (m *memLog) LatestSequence(context.Context, string) (int64, error) {
	return int64(len(m.entries)), nil
}

type memSnapshots []store.Snapshot // newest first

func (m memSnapshots) LoadSnapshots(context.Context, string) ([]store.Snapshot, error) { return m, nil }

func insert(client, counter uint64, parent crdt.ElementID, value rune) crdt.InsertOperation {
	id := crdt.Identifier{ClientID: client, Counter: counter}
	return crdt.InsertOperation{
		OperationID: crdt.OperationID(id), DocumentID: "doc", ClientID: client, LogicalClock: counter,
		ParentElementID: parent, ElementID: crdt.ElementID(id), Value: value,
	}
}

func del(client, counter uint64, target crdt.ElementID) crdt.DeleteOperation {
	return crdt.DeleteOperation{
		OperationID: crdt.OperationID{ClientID: client, Counter: counter}, DocumentID: "doc",
		ClientID: client, LogicalClock: counter, TargetElementID: target,
	}
}

// randomLog types, deletes and sometimes branches, in a valid order.
func randomLog(seed int64, n int) *memLog {
	rng := rand.New(rand.NewSource(seed))
	log := &memLog{}
	var elements []crdt.ElementID
	counter := map[uint64]uint64{}
	for len(log.entries) < n {
		client := uint64(rng.Intn(3) + 1)
		counter[client]++
		var op crdt.Operation
		if len(elements) == 0 || rng.Float64() < 0.65 {
			parent := crdt.ElementID(crdt.RootID)
			if len(elements) > 0 && rng.Intn(5) > 0 {
				parent = elements[rng.Intn(len(elements))]
			}
			in := insert(client, counter[client], parent, rune('a'+rng.Intn(26)))
			elements = append(elements, in.ElementID)
			op = in
		} else {
			op = del(client, counter[client], elements[rng.Intn(len(elements))])
		}
		log.entries = append(log.entries, store.HistoryEntry{Sequence: int64(len(log.entries) + 1), Operation: op})
	}
	return log
}

func prefixText(t *testing.T, log *memLog, k int) string {
	t.Helper()
	d := crdt.NewDocument("doc")
	for _, e := range log.entries[:k] {
		if err := d.Apply(e.Operation); err != nil {
			t.Fatal(err)
		}
	}
	return d.Materialize()
}

func snapshotAt(t *testing.T, log *memLog, k int) store.Snapshot {
	t.Helper()
	d := crdt.NewDocument("doc")
	for _, e := range log.entries[:k] {
		if err := d.Apply(e.Operation); err != nil {
			t.Fatal(err)
		}
	}
	state, err := d.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return store.Snapshot{Version: int64(k), State: state, IncludedUpToSeq: int64(k)}
}

func TestStateAt_EveryVersionMatchesReplayingThePrefix(t *testing.T) {
	ctx := context.Background()
	for seed := int64(0); seed < 40; seed++ {
		log := randomLog(seed, 60)
		// Snapshots at 20 and 45; newest first, as the store returns them.
		snaps := memSnapshots{snapshotAt(t, log, 45), snapshotAt(t, log, 20)}

		for k := 0; k <= len(log.entries); k++ {
			want := prefixText(t, log, k)
			for name, s := range map[string]Snapshots{"no snapshots": nil, "with snapshots": snaps} {
				doc, err := StateAt(ctx, log, s, "doc", int64(k))
				if err != nil {
					t.Fatalf("seed %d seq %d (%s): %v", seed, k, name, err)
				}
				if got := doc.Materialize(); got != want {
					t.Fatalf("seed %d seq %d (%s): %q, want %q", seed, k, name, got, want)
				}
			}
		}
	}
}

func TestStateAt_NeverUsesASnapshotNewerThanTheRequestedVersion(t *testing.T) {
	log := randomLog(7, 30)
	snaps := memSnapshots{snapshotAt(t, log, 25)}

	doc, err := StateAt(context.Background(), log, snaps, "doc", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := doc.Materialize(), prefixText(t, log, 10); got != want {
		t.Errorf("version 10 = %q, want %q (a snapshot at 25 must not leak in)", got, want)
	}
}

func TestStateAt_CorruptSnapshotFallsBackToTheLog(t *testing.T) {
	log := randomLog(3, 30)
	snaps := memSnapshots{{Version: 1, State: []byte("garbage"), IncludedUpToSeq: 20}}

	doc, err := StateAt(context.Background(), log, snaps, "doc", 30)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := doc.Materialize(), prefixText(t, log, 30); got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

func TestStateAt_RejectsSequencesOutsideTheLog(t *testing.T) {
	log := randomLog(1, 5)
	if _, err := StateAt(context.Background(), log, nil, "doc", 6); !errors.Is(err, ErrBeyondLatest) {
		t.Errorf("sequence 6 of 5: error = %v, want ErrBeyondLatest", err)
	}
	if _, err := StateAt(context.Background(), log, nil, "doc", -1); err == nil {
		t.Error("negative sequence accepted")
	}
}
