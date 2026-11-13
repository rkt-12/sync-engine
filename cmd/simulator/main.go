// Command simulator runs the end-to-end simulation (internal/simulation):
// many clients editing one document against the real server room, with
// optional offline edits, partitions, zombie connections and server
// restarts, then checks that nothing was lost and everything converged.
//
//	simulator -clients 100 -ops 100000 -chaos
//
// It exits 1 if any run breaks an invariant, printing the seed so the run
// can be reproduced exactly.
package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"runtime/pprof"
	"time"

	"sync-engine/internal/logging"
	"sync-engine/internal/simulation"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("simulator", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfg := simulation.WorldConfig{}
	fs.Int64Var(&cfg.Seed, "seed", 1, "first seed (a run is fully determined by its seed and flags)")
	runs := fs.Int("runs", 1, "number of consecutive seeds to run, starting at -seed")
	fs.IntVar(&cfg.NumClients, "clients", 10, "number of clients")
	fs.IntVar(&cfg.NumOperations, "ops", 10000, "total edits across all clients")
	fs.Float64Var(&cfg.DeleteProbability, "delete", 0.25, "chance an edit is a delete")
	fs.Float64Var(&cfg.TypingProbability, "typing", 0.5, "chance an insert continues after the client's own last character")
	fs.IntVar(&cfg.SnapshotEvery, "snapshot-every", 0, "server snapshots every N operations (0 = off)")
	fs.Float64Var(&cfg.DisconnectProbability, "disconnect", 0, "per-step chance a connection drops")
	fs.Float64Var(&cfg.ReconnectProbability, "reconnect", 0, "per-step chance an offline client reconnects")
	fs.Float64Var(&cfg.PartitionProbability, "partition", 0, "per-step chance a group of clients is cut off")
	fs.Float64Var(&cfg.HealProbability, "heal", 0, "per-step chance every offline client reconnects")
	fs.Float64Var(&cfg.ZombieProbability, "zombie", 0, "chance a dropped connection stays registered on the server")
	fs.Float64Var(&cfg.RestartProbability, "restart", 0, "per-step chance the server restarts")
	cpuProfile := fs.String("cpuprofile", "", "write a CPU profile of the runs to this file (inspect with go tool pprof)")
	memProfile := fs.String("memprofile", "", "write a heap profile, taken after the runs, to this file")
	logLevel := fs.String("log-level", "error", "server log level during the runs: debug, info, warn or error (chaos runs restart the server hundreds of times, so the default is quiet)")
	chaos := fs.Bool("chaos", false, "turn on every fault with moderate defaults (and snapshots every 1000 operations if unset)")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	logger, err := logging.New(stderr, *logLevel, "text")
	if err != nil {
		fmt.Fprintln(stderr, "simulator:", err)
		return 2
	}
	slog.SetDefault(logger)
	if cfg.NumClients < 1 || cfg.NumOperations < 0 || *runs < 1 {
		fmt.Fprintln(stderr, "simulator: -clients and -runs must be at least 1, -ops at least 0")
		return 2
	}
	if *chaos {
		applyChaos(&cfg, fs)
	}

	if *cpuProfile != "" {
		f, err := os.Create(*cpuProfile)
		if err != nil {
			fmt.Fprintf(stderr, "simulator: %v\n", err)
			return 2
		}
		defer f.Close()
		if err := pprof.StartCPUProfile(f); err != nil {
			fmt.Fprintf(stderr, "simulator: %v\n", err)
			return 2
		}
		defer pprof.StopCPUProfile()
	}
	if *memProfile != "" {
		defer func() {
			f, err := os.Create(*memProfile)
			if err != nil {
				fmt.Fprintf(stderr, "simulator: %v\n", err)
				return
			}
			defer f.Close()
			runtime.GC() // so the profile shows live memory, not garbage
			if err := pprof.WriteHeapProfile(f); err != nil {
				fmt.Fprintf(stderr, "simulator: %v\n", err)
			}
		}()
	}

	fmt.Fprintf(stdout, "clients=%d ops=%d runs=%d first-seed=%d snapshot-every=%d\n",
		cfg.NumClients, cfg.NumOperations, *runs, cfg.Seed, cfg.SnapshotEvery)

	failed := 0
	var total time.Duration
	var peakSys uint64
	firstSeed := cfg.Seed
	for i := 0; i < *runs; i++ {
		cfg.Seed = firstSeed + int64(i)
		start := time.Now()
		res := simulation.RunWorld(cfg)
		elapsed := time.Since(start)
		total += elapsed

		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		peakSys = max(peakSys, mem.Sys)

		ok := res.Converged && len(res.Violations) == 0
		verdict := "ok"
		if !ok {
			verdict = "FAILED"
			failed++
		}
		s := res.Stats
		fmt.Fprintf(stdout, "seed=%d %s in %s: edits=%d log=%d rejected=%d disconnects=%d reconnects=%d partitions=%d restarts=%d final-length=%d\n",
			cfg.Seed, verdict, elapsed.Round(time.Millisecond), s.Edits, s.LogLength, s.Rejected, s.Disconnects, s.Reconnects, s.Partitions, s.Restarts, len(res.Text))
		for _, v := range res.Violations {
			fmt.Fprintf(stdout, "  violation: %s\n", v)
		}
		if !ok {
			fmt.Fprintf(stdout, "  reproduce with: simulator %s\n", reproduce(cfg))
		}
	}

	fmt.Fprintf(stdout, "%d run(s), %d failed, %s total, peak process memory %d MiB\n",
		*runs, failed, total.Round(time.Millisecond), peakSys>>20)
	if failed > 0 {
		return 1
	}
	return 0
}

// applyChaos fills in moderate fault rates for any fault flag the user did not set.
func applyChaos(cfg *simulation.WorldConfig, fs *flag.FlagSet) {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	def := func(name string, p *float64, v float64) {
		if !set[name] {
			*p = v
		}
	}
	def("disconnect", &cfg.DisconnectProbability, 0.002)
	def("reconnect", &cfg.ReconnectProbability, 0.01)
	def("partition", &cfg.PartitionProbability, 0.0005)
	def("heal", &cfg.HealProbability, 0.002)
	def("zombie", &cfg.ZombieProbability, 0.3)
	def("restart", &cfg.RestartProbability, 0.0005)
	if !set["snapshot-every"] {
		cfg.SnapshotEvery = 1000
	}
}

// reproduce renders the flags that recreate cfg exactly.
func reproduce(cfg simulation.WorldConfig) string {
	return fmt.Sprintf("-seed %d -clients %d -ops %d -delete %v -typing %v -snapshot-every %d -disconnect %v -reconnect %v -partition %v -heal %v -zombie %v -restart %v",
		cfg.Seed, cfg.NumClients, cfg.NumOperations, cfg.DeleteProbability, cfg.TypingProbability, cfg.SnapshotEvery,
		cfg.DisconnectProbability, cfg.ReconnectProbability, cfg.PartitionProbability, cfg.HealProbability,
		cfg.ZombieProbability, cfg.RestartProbability)
}
