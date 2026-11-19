package stress

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"sync-engine/internal/store"
	"sync-engine/internal/sync"
)

func testDSN() string {
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		return dsn
	}
	return "postgres://postgres:postgres@localhost:5432/sync_engine_test?sslmode=disable"
}

func TestPct(t *testing.T) {
	d := []time.Duration{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if pct(d, 0.5) != 5 || pct(d, 1) != 10 || pct(d, 0) != 1 {
		t.Errorf("p50=%v max=%v min=%v", pct(d, 0.5), pct(d, 1), pct(d, 0))
	}
	if pct(nil, 0.99) != 0 {
		t.Error("percentile of nothing should be 0")
	}
}

// Many real clients, a real server, real Postgres: nothing lost, everyone
// identical, the database agrees, and no goroutines are left behind.
func TestStress_ManyRealClientsAgainstTheRealServerAndPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test skipped in -short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pool, err := store.Connect(ctx, testDSN())
	if err != nil {
		t.Skipf("skipping: no reachable test database: %v", err)
	}
	defer pool.Close()
	if err := store.Migrate(ctx, pool, os.DirFS("../../migrations")); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}
	ops, docs := store.NewOperationStore(pool), store.NewDocumentStore(pool)

	baseline := runtime.NumGoroutine()

	srv := sync.NewServer(ops, docs, time.Minute)
	httpSrv := httptest.NewServer(http.HandlerFunc(srv.ServeWS))
	url := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws"

	docID := "stress-test-" + time.Now().UTC().Format("20060102T150405.000000000")
	const clients, perClient = 16, 100
	res, err := Run(ctx, Config{URL: url, DocumentID: docID, Clients: clients, OpsPerClient: perClient, Window: 32, Seed: 1})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !res.Converged || len(res.Violations) != 0 {
		t.Fatalf("converged=%v violations=%v", res.Converged, res.Violations)
	}
	if res.TotalOps != clients*perClient {
		t.Errorf("total ops %d, want %d", res.TotalOps, clients*perClient)
	}
	if res.AckP50 <= 0 || res.AckMax < res.AckP99 || res.AckP99 < res.AckP95 || res.AckP95 < res.AckP50 {
		t.Errorf("latency percentiles are not ordered: p50=%v p95=%v p99=%v max=%v", res.AckP50, res.AckP95, res.AckP99, res.AckMax)
	}

	// The database holds exactly what was sent and replays to what every client has.
	logged, err := ops.LoadOperations(ctx, docID)
	if err != nil || len(logged) != clients*perClient {
		t.Errorf("the log holds %d operations (err %v), want %d", len(logged), err, clients*perClient)
	}
	replayed, err := ops.Replay(ctx, docID)
	if err != nil {
		t.Fatalf("Replay failed: %v", err)
	}
	if replayed.Materialize() != res.Text {
		t.Error("the database replays to a different document than the clients hold")
	}

	// Clients are closed (Run's defers); the server must release its side.
	httpSrv.Close()
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > baseline+5 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > baseline+5 {
		t.Errorf("%d goroutines remain after every client disconnected (baseline %d): a leak", n, baseline)
	}
}

func TestStress_ReportsAnUnreachableServerAsAnErrorNotAFailure(t *testing.T) {
	_, err := Run(context.Background(), Config{URL: "ws://127.0.0.1:1/ws", DocumentID: "d", Clients: 1, OpsPerClient: 1, Timeout: 3 * time.Second})
	if err == nil {
		t.Error("connecting to a closed port did not return an error")
	}
}
