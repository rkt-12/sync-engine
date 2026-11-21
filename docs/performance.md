# Performance

Everything here was measured, on one machine, by the commands shown.
Nothing is estimated or taken from another system. Treat the absolute
numbers as this machine's; the shapes (what scales how) and the
before/after comparisons carry over better than the milliseconds.

**Machine:** Windows 11, 12 logical CPUs, 7.3 GB RAM, Go 1.26.4,
PostgreSQL 17 on the same machine. Load generators run on the same
machine as the server, so they compete for CPU with it; a server alone on
its own host would do better than the figures below.

## 1. The CRDT (`internal/crdt`)

`go test ./internal/crdt -bench . -benchmem`

A document's cost depends on the shape of its tree, so every benchmark
runs on three shapes:

- **typing**: one author types a run of text; a chain, every element
  the child of the previous (the deepest tree);
- **random**: each insert follows a random existing element (a typical
  edited document);
- **wide**: many authors insert at the very start, so every element is a
  child of the root (the worst case for sibling ordering).

| Operation (ms unless noted) | 1K | 10K | 100K |
|---|---|---|---|
| Build, typing | 0.57 | 5.6 | ~70 |
| Build, random | 0.55 | 5.8 | ~65-77 |
| Build, wide, **after** the sibling fix | 0.43 | 4.9 | 56.7 |
| Build, wide, **before** the fix | 0.41 | 15.5 | **6,538** |
| Materialize, typing / random | 0.055 | 0.8-0.9 | 22 / 30 |
| Snapshot encode, any shape | 0.6 | 6.6-8.1 | ~80 |
| Restore from snapshot, typing / random | 2.6 | 28 | ~300 |
| Restore from snapshot, wide, **after** / **before** | 2.3 / 2.8 | 25 / 36 | 279 / **6,749** |
| One keystroke into an existing document (µs) | 0.5 | 0.7-0.9 | 1.4-2.0 |

- Typing and random documents scale **linearly** (about 0.65 µs per
  element to build); a snapshot is about 130 bytes per element.
- **Deep chains (handoff guide bug 7).** In Go a 100,000-deep typing
  chain materializes in 22 ms with no stack problem. **The web client was
  not so lucky**: its tree walk was recursive, and a single author's run
  of about 10,000 characters made `materialize()` throw "Maximum call
  stack size exceeded" (confirmed at 10,000, 20,000, 50,000 and 100,000;
  fine at 5,000). This was found in Phase 13, after an earlier version of
  this page wrongly said the concern was settled. The walk is now
  iterative; a 100,000-character chain builds in 169 ms and materializes
  in 84 ms in TypeScript, and two tests fail on the old code.
- **Heap per element** (live, after GC): typing 197 B at 100K (230 B at
  10K), random 168 B (193 B), wide 137 B (154 B). Measured before the
  sibling change; that change reorders a slice and was not expected to
  move memory, but it was not re-measured.
- Materialize, the single-keystroke figures and snapshot encoding were
  also measured before the sibling change and not repeated. Build and
  restore were re-measured after it (the table marks which); the change
  reverses an iteration order and appends instead of inserting at the
  front, so the others were not expected to move.

### The sibling-order fix

The wide shape was **quadratic**: 100,000 siblings of the root took
6.5 s to build. A CPU profile showed 45% of the time in `memmove`:
siblings were kept newest-first, so every new sibling (which almost
always has the highest id) was inserted at the front and shifted all the
others. They are now kept oldest-first and read in reverse, so the common
insert is an append, and an out-of-order one is found by binary search.
Document order is unchanged.

| | Before | After |
|---|---|---|
| Go build, 100,000 siblings | 6.54 s | 57 ms (~115x) |
| Go restore, 100,000 siblings | 6.75 s | 279 ms (~24x) |
| TypeScript build, 50,000 siblings | 650 ms | 55 ms |
| TypeScript build, 100,000 siblings | not measured | 105 ms |

Typing and random shapes did not change beyond run-to-run noise. All
convergence, snapshot-equivalence, cross-language vector and simulation
tests pass on the new ordering. TypeScript performance was measured only
for the wide-sibling and deep-chain cases, not benchmarked generally.

## 2. The server under load (`cmd/stress`)

`stress` opens many real WebSocket clients against a running server (real
network stack, real room, real Postgres). Each client joins one shared
document, then sends insert operations with a bounded number
unacknowledged ("window"), applying every broadcast it receives. A run
passes only if every client ends with an identical document and every
operation sent was acknowledged.

```
go run ./cmd/stress -url ws://localhost:8080/ws -clients 50 -ops 200 -window 64
```

**Throughput** (window 64; operations accepted per second, whole run):

| Clients | Ops each | ops/s |
|---|---|---|
| 1 | 3,000 | 3,203 |
| 10 | 500 | 2,944 |
| 50 | 200 | 2,296 |
| 100 | 100 | 1,749 |

**Acknowledgement latency** (window 1, so each client has one operation in
flight and the number is the cost of a single edit under that many
concurrent writers):

| Clients | p50 | p95 | p99 | max |
|---|---|---|---|---|
| 1 | 0.52 ms | 0.76 ms | 1.0 ms | 1.9 ms |
| 10 | 3.1 ms | 3.7 ms | 4.7 ms | 55 ms |
| 50 | 21 ms | 24 ms | 27 ms | 63 ms |
| 100 | 57 ms | 66 ms | 70 ms | 120 ms |

(The 1-client row is from the run before the encode-once change below; the
other rows are after it. One run per cell.)

Reading them: one document is a single writer. The room holds its lock
across the database append, so operations are serialized, and with more
clients each operation also fans out to more recipients. Latency under a
deep window is mostly queueing: with 64 operations in flight per client,
latency is about outstanding operations divided by throughput (64 x 50
clients / 1,647 ops/s is about 1.9 s, which is what a window-64 run
measured), so the window-1 table is the meaningful one for latency.

Mean time to append one operation to Postgres, from the server's own
metric over ~90,000 operations: **0.38 ms**. That alone bounds a single
document to roughly 2,600-3,500 ops/s, which matches the one-client row.

### What the profile found, and the fix

A 4 s CPU profile of the server during a 50-client run (pprof) showed:

- **39%** of CPU in network writes (`WSASend` from the write pumps);
- inside `HandleOperation`: **60% broadcasting**, 27% appending to the
  database, 6% acknowledging, 3% applying to the replica.

`Client.Enqueue` JSON-encoded the envelope separately for every
recipient, so one operation cost N-1 encodes. A broadcast is now encoded
once and the same bytes are queued to every client (an optional
`EncodedEnqueuer` capability, with the old path as the fallback).

A/B, alternating the last commit's binary and the new one, three rounds
each, same workload (window 64):

| Clients | Before (3 runs, ops/s) | After (3 runs, ops/s) | Average change |
|---|---|---|---|
| 50 | 1,423, 1,418, 1,399 | 1,894, 1,877, 1,766 | **+31%** |
| 100 | 967, 978, 986 | 1,393, 1,528, 1,521 | **+52%** |

These absolute figures are lower than the table above because two server
processes were running during the A/B; compare within the table only. At
1 and 10 clients the change made no measurable difference, as expected
(little fan-out).

### Correctness under load

`go test ./internal/stress` runs 16 clients x 100 operations against the
real server and Postgres, checks that the log holds exactly 1,600
operations, that replaying the log gives the document every client holds,
and that no goroutines remain after every client disconnects.

## 3. The simulator at scale

See `docs/simulation.md`: 10 clients x 100,000 operations with every fault
on, 50 x 20,000, 100 x 10,000, all passing. Not run: 100 x 100,000 (about
7 GB of replicas on this 7.3 GB machine).

## What is not measured

- **More than one document at a time.** All load above is one hot
  document; throughput across many documents would scale with cores and
  database connections, but that is not measured.
- **A server on its own host.** Generator and server shared one machine.
- **TLS, a reverse proxy, or real network latency.**
- **Long runs.** The longest stress run is seconds; there is no soak test,
  so slow leaks or fragmentation over hours are unexamined (the goroutine
  check covers only the end of a short run).
- **The web client's rendering cost** at large documents (each snapshot
  recomputes every peer's cursor offset with a walk over the document).
- **Real Prometheus.** The `/metrics` text format is tested for exact
  output, but no Prometheus server has scraped it.
- **Unbatched writes.** Each operation is its own database round trip
  under the room lock. Batching them would raise the one-document ceiling;
  it was not attempted.
