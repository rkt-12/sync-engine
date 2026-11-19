// Command stress drives a running sync server with many real WebSocket
// clients and reports throughput and acknowledgement latency, then checks
// that every client ended with the same document.
//
//	stress -url ws://localhost:8080/ws -clients 50 -ops 200
//
// It writes into a fresh document (-doc, default stress-<timestamp>) in
// whatever database the server uses; delete the document afterwards if
// that database matters.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"sync-engine/internal/stress"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("stress", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := stress.Config{}
	fs.StringVar(&cfg.URL, "url", "ws://localhost:8080/ws", "WebSocket URL of the server")
	fs.StringVar(&cfg.DocumentID, "doc", "", "document id to write into (default stress-<timestamp>)")
	fs.IntVar(&cfg.Clients, "clients", 10, "number of concurrent clients")
	fs.IntVar(&cfg.OpsPerClient, "ops", 100, "operations each client sends")
	fs.IntVar(&cfg.Window, "window", 64, "most unacknowledged operations a client keeps in flight")
	fs.Int64Var(&cfg.Seed, "seed", 1, "random seed for which element each client types after")
	timeout := fs.Duration("timeout", 5*time.Minute, "give up after this long")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if cfg.Clients < 1 || cfg.OpsPerClient < 1 || cfg.Window < 1 {
		fmt.Fprintln(stderr, "stress: -clients, -ops and -window must be at least 1")
		return 2
	}
	cfg.Timeout = *timeout
	if cfg.DocumentID == "" {
		cfg.DocumentID = "stress-" + time.Now().UTC().Format("20060102T150405")
	}

	fmt.Fprintf(stdout, "url=%s doc=%s clients=%d ops-per-client=%d window=%d\n", cfg.URL, cfg.DocumentID, cfg.Clients, cfg.OpsPerClient, cfg.Window)
	res, err := stress.Run(context.Background(), cfg)
	if err != nil {
		fmt.Fprintln(stderr, "stress:", err)
		return 1
	}

	fmt.Fprintf(stdout, "%d operations from %d clients in %s: %.0f ops/s\n", res.TotalOps, res.Clients, res.Elapsed.Round(time.Millisecond), res.OpsPerSecond)
	fmt.Fprintf(stdout, "acknowledgement latency: p50 %s  p95 %s  p99 %s  max %s\n", round(res.AckP50), round(res.AckP95), round(res.AckP99), round(res.AckMax))
	if !res.Converged || len(res.Violations) > 0 {
		fmt.Fprintln(stdout, "FAILED")
		for _, v := range res.Violations {
			fmt.Fprintln(stdout, "  violation:", v)
		}
		return 1
	}
	fmt.Fprintf(stdout, "all %d clients converged on a document of %d characters\n", res.Clients, len(res.Text))
	return 0
}

func round(d time.Duration) time.Duration {
	if d < time.Millisecond {
		return d.Round(time.Microsecond)
	}
	return d.Round(100 * time.Microsecond)
}
