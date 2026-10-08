package history

import (
	"errors"
	"testing"

	"sync-engine/internal/crdt"
)

func docFromLog(t *testing.T, log *memLog, k int) *crdt.Document {
	t.Helper()
	d := crdt.NewDocument("doc")
	for _, e := range log.entries[:k] {
		if err := d.Apply(e.Operation); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func applyPlan(t *testing.T, d *crdt.Document, plan []crdt.Operation) {
	t.Helper()
	for _, op := range plan {
		if err := d.Apply(op); err != nil {
			t.Fatalf("plan operation %+v rejected: %v", op, err)
		}
	}
}

// Whatever the history, reverting to any earlier version makes the
// document read exactly like that version, using only added operations.
func TestPlanRevert_ReadsLikeTheTargetVersion(t *testing.T) {
	for seed := int64(0); seed < 150; seed++ {
		log := randomLog(seed, 50)
		for _, k := range []int{0, 1, 7, 20, 33, 49, 50} {
			current := docFromLog(t, log, len(log.entries))
			target := docFromLog(t, log, k)
			wantText := target.Materialize()

			plan, err := PlanRevert(current, target, RevertClientID, current.MaxCounter()+1)
			if err != nil {
				t.Fatalf("seed %d target %d: %v", seed, k, err)
			}
			applyPlan(t, current, plan)
			if got := current.Materialize(); got != wantText {
				t.Fatalf("seed %d target %d: after revert %q, want %q", seed, k, got, wantText)
			}

			// Reverting again to the same version changes nothing.
			again, err := PlanRevert(current, target, RevertClientID, current.MaxCounter()+1)
			if err != nil || len(again) != 0 {
				t.Fatalf("seed %d target %d: second revert planned %d operations (err %v), want none", seed, k, len(again), err)
			}
		}
	}
}

func TestPlanRevert_NothingToDoWhenAlreadyThere(t *testing.T) {
	log := randomLog(5, 30)
	d := docFromLog(t, log, 30)
	plan, err := PlanRevert(d, docFromLog(t, log, 30), RevertClientID, d.MaxCounter()+1)
	if err != nil || len(plan) != 0 {
		t.Errorf("plan = %d operations (err %v), want none", len(plan), err)
	}
}

func TestPlanRevert_OperationsAreFreshAndAboveEveryExistingClock(t *testing.T) {
	log := randomLog(9, 40)
	current := docFromLog(t, log, 40)
	start := current.MaxCounter() + 1

	plan, err := PlanRevert(current, docFromLog(t, log, 10), RevertClientID, start)
	if err != nil || len(plan) == 0 {
		t.Fatalf("plan = %d operations, err %v; want a non-empty plan", len(plan), err)
	}
	seen := map[crdt.OperationID]bool{}
	for i, op := range plan {
		if op.ID().Counter != start+uint64(i) || op.ID().ClientID != RevertClientID {
			t.Errorf("operation %d has id %+v, want client %d counter %d", i, op.ID(), RevertClientID, start+uint64(i))
		}
		if seen[op.ID()] || current.HasOperation(op.ID()) {
			t.Errorf("operation id %+v is not new", op.ID())
		}
		seen[op.ID()] = true
	}
}

func TestPlanRevert_RefusesATargetThatIsNotAnEarlierVersion(t *testing.T) {
	current := crdt.NewDocument("doc")
	target := crdt.NewDocument("doc")
	target.Apply(insert(1, 1, crdt.ElementID(crdt.RootID), 'x')) // current never saw this

	if _, err := PlanRevert(current, target, RevertClientID, 1); !errors.Is(err, ErrNotAPrefix) {
		t.Errorf("error = %v, want ErrNotAPrefix", err)
	}
	if _, err := PlanRevert(current, crdt.NewDocument("other"), RevertClientID, 1); err == nil {
		t.Error("documents with different ids were accepted")
	}
}
