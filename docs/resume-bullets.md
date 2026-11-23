# Resume and interview notes

The rule from the project handoff: **resume claims must come from numbers the
tests and benchmarks actually produced.** This page holds the bullets the
evidence supports, where each number comes from, and the claims that must not be
made. Re-run the command before quoting a number if the code has changed since.

## Bullets the evidence supports

Pick and trim; each stands alone.

1. **Built a real-time collaborative text editor** around a hand-written
   sequence CRDT (an RGA) in Go and TypeScript, a Go WebSocket server that
   persists an append-only operation log to PostgreSQL, and a local-first Next.js
   client. The two CRDT implementations are checked against shared test vectors.

2. **Designed the offline and reconnect protocol:** edits apply locally and queue
   in IndexedDB; a reconnecting client catches up incrementally from a server
   sequence offset; the server snapshots documents and rebuilds from snapshot plus
   log tail, with "snapshot plus tail equals full replay" verified by a property
   test over 300 random logs at every possible snapshot point.

3. **Wrote a deterministic distributed-systems simulator** that drives the real
   server code through dropped connections, network partitions, half-open sockets
   and server restarts with lost or corrupt snapshots, and checks that no
   acknowledged edit is lost and every replica is byte-identical. Passed at 10
   clients x 100,000 operations (3 seeds) and 100 clients x 10,000; a 300-seed
   sweep covered 4,339 disconnects, 722 partitions and 852 server restarts with 0
   failures.

4. **Used it to find and fix a real bug:** a reconnecting client could permanently
   skip operations when an acknowledgement raced its catch-up. Fixed in the
   TypeScript client with a regression test.

5. **Profiled and optimized with pprof and benchmarks:** removed a quadratic
   sibling-insert path (100,000 siblings: 6.5 s to 57 ms) and per-recipient JSON
   encoding on the broadcast path (+31% throughput at 50 clients, +52% at 100,
   alternating A/B runs).

6. **Built the surrounding system:** structured logging (slog), a
   Prometheus-format `/metrics` endpoint, a REST API with time travel and
   revert-as-new-operations (history is never rewritten), and presence with
   cursors anchored to CRDT elements.

Shorter forms, if space is tight:

- "Collaborative editor with a custom Go/TypeScript CRDT, Go WebSocket server and
  PostgreSQL log; offline edits via IndexedDB; deterministic chaos simulator found
  and fixed a reconnect bug."
- "Verified convergence and no-lost-edit across 852 simulated server restarts and
  722 partitions (0 failures); load-tested to 100 concurrent clients."

## Where each number comes from

| Claim | Number | Source | Caveat |
|---|---|---|---|
| Snapshot equivalence | 300 random logs, every snapshot point | `TestSnapshotEquivalence` (`go test ./internal/crdt -run SnapshotEquivalence`) | each log is 30-80 operations |
| Simulator, 10 clients | 100,000 ops, seeds 1, 2, 3, all passed, ~21.7 s each | `simulator -clients 10 -ops 100000 -chaos -runs 3` | seed 1 alone peaked at 836 MiB, seeds 2-3 at 901 MiB |
| Simulator, 100 clients | 10,000 ops, 1 seed, 10.0 s, 557 MiB | `simulator -clients 100 -ops 10000 -chaos` | one seed |
| Simulator sweep | 300 seeds x 8 clients x 2,000 ops: 4,339 disconnects, 9,166 reconnects, 722 partitions, 852 restarts, 0 failed | `simulator -clients 8 -ops 2000 -runs 300 -seed 1000 -chaos` | |
| Wide build | 6,538 ms to 56.7 ms at 100,000 siblings | `go test ./internal/crdt -bench Build/wide` before and after `eba1400` | CPU and OS specific; the ratio carries over better than the milliseconds |
| Broadcast encoding | +31% (1,413 to 1,846 ops/s) at 50 clients, +52% (977 to 1,481) at 100 | 3 alternating rounds each, `cmd/stress` | load generator shared the machine |
| Server throughput | 3,203 / 2,944 / 2,296 / 1,749 ops/s at 1 / 10 / 50 / 100 clients | `stress -clients N` | one hot document, one run per cell, same machine as the load generator |
| Ack latency | p50 3.1 / 21 / 57 ms at 10 / 50 / 100 clients (window 1) | `stress -window 1` | the p50 at 100 clients is mostly queueing behind a ~1,700 ops/s ceiling |
| Tests | roughly 210 Go tests and 105 web tests | `go test -short -v ./...`, `npm test` | counts include subtests |

## What must NOT be claimed

- **"100 clients and 100,000 edits" (or "100,000 concurrent edits across 100
  clients").** Not run: every simulated client holds a full replica, which needs
  about 7 GB, and the development machine has 7.3 GB. The largest verified points
  are 10 clients at 100,000 operations and 100 clients at 10,000. To earn the
  claim, run `simulator -clients 100 -ops 100000 -chaos` on a machine with ample
  free memory and quote what it prints.
- **"Production-ready", "scalable", "horizontally scalable".** One server, one
  database, one hot document at a time was measured; there is no authentication.
- **"Secure"** or anything about authentication or authorization: there is none.
- **"Zero data loss" as a guarantee.** The accurate claim is "no acknowledged edit
  lost in N simulated runs under these faults". A crash in the middle of a write,
  database corruption and disk failure are outside what was tested.
- **"Sub-millisecond"** latency. 0.5 ms p50 was one client on one machine; it is
  3 ms at 10 clients and 57 ms at 100.
- **"Race-free" or "thread-safe, verified".** `go test -race` was never run.
- **"Tested in real browsers" in the plural.** Checked by hand in Chrome only;
  there are no automated browser tests.
- **Prometheus-compatible, as tested.** The text format is tested for exact
  output; no real Prometheus has scraped it.
- **"Supports N concurrent users" for any N.** The measured quantity is
  concurrent connections editing one document, not users.

## Questions to be ready for

**Why a CRDT instead of operational transformation?** No central transform
logic and no need for a total order to converge; any two replicas with the same
operations agree, which is what let the simulator check convergence by comparing
bytes. The cost is tombstones and a log that only grows
(`docs/log-compaction.md`).

**What was the hardest bug?** The acknowledgement racing the catch-up: it only
appears when a connection drops in a narrow window, no unit test I wrote would
have found it, and the simulator found it because it interleaves joins, edits and
drops arbitrarily. Fix and explanation: `docs/synchronization-protocol.md`.

**What would you do next?** Authentication and per-document permissions first;
then client-side snapshots (a reload downloads the whole log today); batching
database writes to raise one document's ceiling; then run the simulator at the
full 100 x 100,000 on a larger machine, run the race detector in CI, and
browser-automated tests.

**What are you least sure of?** The web client's behavior is verified by unit tests
with a fake socket and by hand in Chrome; the simulator drives a Go port of it, so
a divergence between the port and the TypeScript would not be caught. The caret
overlay assumes the textarea and overlay wrap identically, checked on short lines
only.

**What did you find by checking your own claims?** The TypeScript client threw on
a 10,000-character single-author run (a recursive tree walk); a performance doc had
said the concern was settled, based on measuring only the Go side
(`docs/known-limitations.md`, issue 7).
