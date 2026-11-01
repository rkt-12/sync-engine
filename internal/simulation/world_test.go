package simulation

import (
	"reflect"
	"testing"
)

// seeds returns how many seeds a scenario runs: all of them normally, a
// tenth under -short so the quick suite stays quick.
func seeds(n int64) int64 {
	if testing.Short() {
		return max(n/10, 5)
	}
	return n
}

func baseWorld(seed int64) WorldConfig {
	return WorldConfig{
		Seed:              seed,
		NumClients:        6,
		NumOperations:     300,
		DocumentID:        "world-doc",
		Alphabet:          "abcdefghij",
		DeleteProbability: 0.25,
		TypingProbability: 0.5,
	}
}

func mustPass(t *testing.T, cfg WorldConfig) WorldResult {
	t.Helper()
	res := RunWorld(cfg)
	if !res.Converged || len(res.Violations) != 0 {
		t.Fatalf("seed %d: converged=%v, violations:\n  %v\nconfig: %+v\nstats: %+v",
			cfg.Seed, res.Converged, res.Violations, cfg, res.Stats)
	}
	return res
}

func TestWorld_ClientsAndServerConverge(t *testing.T) {
	for seed := int64(0); seed < seeds(200); seed++ {
		res := mustPass(t, baseWorld(seed))
		if res.Stats.LogLength != 300 {
			t.Fatalf("seed %d: log holds %d operations, want 300 (one per edit)", seed, res.Stats.LogLength)
		}
	}
}

func TestWorld_IsDeterministicForTheSameSeed(t *testing.T) {
	a, b := RunWorld(baseWorld(42)), RunWorld(baseWorld(42))
	if a.Text != b.Text || !reflect.DeepEqual(a.Stats, b.Stats) {
		t.Fatalf("two runs of the same seed differ:\n%+v\n%+v", a.Stats, b.Stats)
	}
	if other := RunWorld(baseWorld(43)); other.Text == a.Text {
		t.Error("different seeds produced the same document")
	}
}

func TestWorld_ProducesARealDocument(t *testing.T) {
	res := mustPass(t, baseWorld(7))
	if len(res.Text) == 0 {
		t.Error("expected a non-empty document")
	}
}

// Many clients, few operations each: nearly every edit is concurrent with
// someone else's, the hardest case for ordering.
func TestWorld_ManyClientsFewOperationsHighContention(t *testing.T) {
	for seed := int64(0); seed < seeds(100); seed++ {
		cfg := baseWorld(seed)
		cfg.NumClients = 20
		cfg.NumOperations = 120
		cfg.DeleteProbability = 0.4
		mustPass(t, cfg)
	}
}

func TestWorld_SnapshottingServerStillConverges(t *testing.T) {
	for seed := int64(0); seed < seeds(50); seed++ {
		cfg := baseWorld(seed)
		cfg.SnapshotEvery = 25
		mustPass(t, cfg)
	}
}

func faulty(seed int64) WorldConfig {
	cfg := baseWorld(seed)
	cfg.NumOperations = 400
	cfg.DisconnectProbability = 0.03
	cfg.ReconnectProbability = 0.06
	return cfg
}

func sum(results []WorldResult, f func(WorldStats) int) int {
	total := 0
	for _, r := range results {
		total += f(r.Stats)
	}
	return total
}

func TestWorld_OfflineEditsAndReconnectsConverge(t *testing.T) {
	var results []WorldResult
	for seed := int64(0); seed < seeds(200); seed++ {
		results = append(results, mustPass(t, faulty(seed)))
	}
	if sum(results, func(s WorldStats) int { return s.Disconnects }) < 2*len(results) || sum(results, func(s WorldStats) int { return s.Reconnects }) < 2*len(results) {
		t.Fatalf("the scenario barely exercised faults: %d disconnects, %d reconnects",
			sum(results, func(s WorldStats) int { return s.Disconnects }), sum(results, func(s WorldStats) int { return s.Reconnects }))
	}
}

func TestWorld_PartitionsAndHealingConverge(t *testing.T) {
	var results []WorldResult
	for seed := int64(0); seed < seeds(200); seed++ {
		cfg := baseWorld(seed)
		cfg.NumClients = 10
		cfg.NumOperations = 500
		cfg.PartitionProbability = 0.01
		cfg.HealProbability = 0.02
		results = append(results, mustPass(t, cfg))
	}
	if sum(results, func(s WorldStats) int { return s.Partitions }) < len(results) {
		t.Fatalf("only %d partitions across all runs", sum(results, func(s WorldStats) int { return s.Partitions }))
	}
}

func TestWorld_ZombieConnectionsAreReplacedOnRejoin(t *testing.T) {
	for seed := int64(0); seed < seeds(150); seed++ {
		cfg := faulty(seed)
		cfg.ZombieProbability = 0.5
		mustPass(t, cfg)
	}
}

func TestWorld_EverythingAtOnceWithSnapshots(t *testing.T) {
	for seed := int64(0); seed < seeds(150); seed++ {
		cfg := faulty(seed)
		cfg.NumClients = 12
		cfg.NumOperations = 600
		cfg.PartitionProbability = 0.005
		cfg.HealProbability = 0.02
		cfg.ZombieProbability = 0.3
		cfg.SnapshotEvery = 30
		mustPass(t, cfg)
	}
}

func restarting(seed int64) WorldConfig {
	cfg := faulty(seed)
	cfg.RestartProbability = 0.01
	return cfg
}

func TestWorld_ServerRestartsLoseNothing(t *testing.T) {
	var results []WorldResult
	for seed := int64(0); seed < seeds(200); seed++ {
		results = append(results, mustPass(t, restarting(seed)))
	}
	if n := sum(results, func(s WorldStats) int { return s.Restarts }); n < 2*len(results) {
		t.Fatalf("only %d restarts across all runs", n)
	}
}

func TestWorld_RestartsRecoverFromSnapshotsEvenWhenTheyAreLostOrCorrupt(t *testing.T) {
	var results []WorldResult
	for seed := int64(0); seed < seeds(200); seed++ {
		cfg := restarting(seed)
		cfg.SnapshotEvery = 15
		results = append(results, mustPass(t, cfg))
	}
	if n := sum(results, func(s WorldStats) int { return s.Restarts }); n < 2*len(results) {
		t.Fatalf("only %d restarts across all runs", n)
	}
}

func TestWorld_RestartsDuringPartitionsAndZombies(t *testing.T) {
	for seed := int64(0); seed < seeds(150); seed++ {
		cfg := restarting(seed)
		cfg.NumClients = 12
		cfg.NumOperations = 600
		cfg.PartitionProbability = 0.005
		cfg.HealProbability = 0.02
		cfg.ZombieProbability = 0.4
		cfg.SnapshotEvery = 20
		mustPass(t, cfg)
	}
}
