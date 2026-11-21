# sync-engine

A real-time collaborative text editor built around a hand-written
**sequence CRDT** (an RGA), a **Go WebSocket server** that persists every
edit to **PostgreSQL**, and a **local-first Next.js client** that keeps
working offline and merges cleanly when it reconnects.

Several people can type into the same document at once, including while
disconnected. Everyone ends up with the same text, no acknowledged edit is
ever lost, and the server can be killed and restarted mid-session.

The point of the project is less the editor than the evidence: the
properties above are checked by property tests, a deterministic
distributed-systems simulator that drives the real server code through
partitions, dropped connections and restarts, and a load tool. It also
found and fixed real bugs (see [What the simulator found](#what-the-tests-and-simulator-found)).

## Contents

- [How it works](#how-it-works)
- [Running it](#running-it)
- [What is verified, and how](#what-is-verified-and-how)
- [Performance](#performance)
- [Known limitations](#known-limitations)
- [Repository layout](#repository-layout)
- [Documentation index](#documentation-index)

## How it works

### The pieces

```mermaid
flowchart LR
    subgraph Browser["Browser (Next.js, TypeScript)"]
        UI["Editor UI<br/>presence + remote carets"]
        SC["SyncClient<br/>state machine"]
        R1["Local CRDT replica"]
        Q[("IndexedDB<br/>pending edits")]
        UI --> SC
        SC --> R1
        SC --> Q
    end

    subgraph Server["Go server (one process)"]
        WS["WebSocket handler<br/>read/write pumps"]
        RM["Room manager"]
        ROOM["Document room<br/>CRDT replica, presence, throttling"]
        REST["REST API<br/>documents, history, revert"]
        OBS["/metrics, pprof, slog"]
        WS --> RM --> ROOM
    end

    PG[("PostgreSQL<br/>operation log (source of truth)<br/>snapshots, documents")]

    SC <-- "JSON over WebSocket<br/>(versioned protocol)" --> WS
    ROOM <--> PG
    REST <--> PG
    REST --> RM
```

Clients never talk to each other. Every client holds a full copy of the
document (a CRDT replica) and edits it locally first; the server is the
single place operations are ordered, made durable and fanned out.

### The CRDT in one paragraph

A document is a tree of characters. Each character is an element with a
globally unique id `(clientId, counter)`; an insert names the element it
goes **after**, and siblings under one parent are ordered newest-first by
`(counter, clientId)`. Deletes never remove anything: they mark the element
as a tombstone. Because positions are references to elements rather than
numeric indexes, concurrent edits commute: any two replicas that have seen
the same set of operations hold identical documents, whatever order the
operations arrived in, and applying an operation twice changes nothing.
Counters are Lamport clocks, never wall-clock time. The full rules are in
[`docs/crdt-specification.md`](docs/crdt-specification.md) and the system's
guarantees are the numbered invariants in [`docs/invariants.md`](docs/invariants.md).

### One edit, end to end

```mermaid
sequenceDiagram
    participant A as Alice's browser
    participant S as Server room
    participant DB as PostgreSQL
    participant B as Bob's browser

    A->>A: apply insert to local replica (instant)
    A->>A: queue in IndexedDB as "pending"
    A->>S: operation (messageId)
    S->>S: validate against the room's replica
    S->>DB: append to the operation log
    DB-->>S: sequence id
    S->>S: apply to the room's replica
    S-->>A: acknowledgement (sequence id)
    A->>A: drop from the pending queue
    S-->>B: operation (broadcast)
    B->>B: apply to local replica
```

The edit is visible to Alice immediately (local-first). It is only
acknowledged after it is in the database, and an operation the server
refuses (a wrong document, a parent it has not seen) never reaches the
log, so the log can always be replayed.

### The client connection

```mermaid
stateDiagram-v2
    [*] --> idle
    idle --> connecting: connect
    connecting --> syncing: socket open, join sent
    syncing --> flushing: caught up, edits pending
    syncing --> live: caught up, nothing pending
    flushing --> live: every pending edit acknowledged
    connecting --> backoff: socket lost
    syncing --> backoff: socket lost
    flushing --> backoff: socket lost
    live --> backoff: socket lost
    backoff --> connecting: retry timer<br/>(exponential, jittered)
    idle --> idle: close
```

Typing is allowed in every state. While offline, edits apply locally and
wait in IndexedDB; on reconnect the client asks for only what it missed
(`lastKnownServerSequence`), applies it, then resends what is still
pending. Details, including the one subtle rule that fixed a real
bug, are in [`docs/synchronization-protocol.md`](docs/synchronization-protocol.md).

### Restarting the server

```mermaid
flowchart TD
    A["Room opens for a document"] --> B{"Snapshots?"}
    B -- none --> F["Replay the whole log"]
    B -- some --> C["Try the newest snapshot"]
    C --> D{"Valid, and for this document?"}
    D -- no --> E{"Older snapshot left?"}
    E -- yes --> C
    E -- no --> F
    D -- yes --> G["Restore it, then replay only the log after it"]
    F --> H["Room ready: state is identical either way<br/>(Invariant 8)"]
    G --> H
```

A snapshot is only an optimization. The operation log is the source of
truth, so a missing, corrupt or stale snapshot costs speed, never data.

### History, time travel and revert

The log is append-only. `GET /api/documents/{id}/versions/{sequence}` reads
the document as it was at any point. **Reverting adds new operations; it
never edits or deletes history**: text typed since then is tombstoned, text
deleted since is re-created, and the revert is itself a point in the log
that can be reverted. See [`docs/rest-api.md`](docs/rest-api.md).

### Presence

Who is in the document and where their cursors are is **ephemeral**: held
in memory, throttled, never written to the log (Invariant 9). Cursors are
anchored to CRDT elements, not numbers, so they stay put as text changes
around them. The server is the only source of presence, so a client cannot
announce another client's departure or impersonate its cursor.

## Running it

**You need:** Go 1.22 or newer, Node 20.9 or newer, and PostgreSQL
(developed and tested against 17; the schema uses `gen_random_uuid()`,
built in since 13). No Docker is required; there is no Compose file.

```bash
# 1. a database (the server applies its own migrations on start)
createdb sync_engine

# 2. the server, from the repository root (it reads ./migrations)
#    default connection: postgres://postgres:postgres@localhost:5432/sync_engine
go run ./cmd/server                  # listens on :8080

# 3. the web client, in another terminal
cd web && npm install && npm run dev # http://localhost:3000
```

Open `http://localhost:3000`, create a document, and open the same URL in a
second tab. Configuration (database, address, log level and format,
profiling) is by environment variable; see
[`docs/operations.md`](docs/operations.md). A step-by-step tour of what to
try, including killing the server mid-edit, is in [`docs/demo.md`](docs/demo.md).

### Tests

```bash
go test ./...                        # ~50 s; the simulation suite is most of it
go test -short ./...                 # ~10 s; a tenth of the simulation seeds
cd web && npm test                   # 105 tests, no browser needed
```

The tests that touch PostgreSQL use a separate database, named by
`TEST_DATABASE_URL` (default
`postgres://postgres:postgres@localhost:5432/sync_engine_test`), and are
**skipped, not failed,** if it is unreachable. Create it with
`createdb sync_engine_test`.

### The tools

```bash
# chaos simulation: many clients, partitions, restarts, lost snapshots
go run ./cmd/simulator -clients 50 -ops 20000 -chaos

# load against a running server: throughput and acknowledgement latency
go run ./cmd/stress -url ws://localhost:8080/ws -clients 50 -ops 200
```

## What is verified, and how

Counts are as of this writing: roughly 210 Go tests (subtests included) and
105 web tests.

| Property | How it is checked |
|---|---|
| **Replicas converge** (Invariant 2) | thousands of seeded random runs of 5-15 clients with random delivery orders and duplicates (`internal/simulation`); every replica and the server must end byte-identical |
| **Operations are idempotent** (Invariant 1) | duplicate delivery in every simulation; the same operation applied twice in the CRDT tests |
| **No acknowledged edit is lost** (Invariant 3) | the end-to-end simulation checks every operation any client created is in the durable log, exactly once, across disconnects, partitions and server restarts |
| **Snapshot + tail equals full replay** (Invariant 8) | a property test snapshots random logs (with deletes, repeated deletes, delete-before-insert) at every possible point; text **and** full serialized state must match, byte for byte. The simulator re-checks this at every restart |
| **Presence never touches the log** (Invariant 9) | in-memory and end-to-end tests over a real WebSocket against Postgres assert zero operations written |
| **History is append-only** | revert tests assert every earlier log entry is unchanged afterwards |
| **Go and TypeScript CRDTs agree** | shared test vectors (`testdata/`) run by both |
| **The server survives restarts, partitions and half-open connections** | `cmd/simulator` scenarios; each failure mode in [`docs/failure-model.md`](docs/failure-model.md) is mapped to the test that covers it, and the two that are not covered by the simulator are named |
| **The checks can fail** | each guarantee above was tested by deliberately breaking the code and watching the suite fail ([mutation checks](docs/simulation.md#how-much-to-trust-it-mutation-checks)) |

The real server, a real WebSocket and a real Postgres are exercised
together by `go test ./internal/sync ./internal/stress` and by the stress
tool.

### What the tests and simulator found

They are only worth having if they find things. Real bugs they caught, all
fixed:

- **A reconnect could permanently skip operations.** A client sends its
  own edits as soon as the socket opens, so the server's acknowledgement for
  one could arrive *before* the catch-up reply. Counting it recorded "known
  up to 50" without having received 6 to 49, and a drop before the reply made
  the next reconnect skip them for good. Found by the Phase 11 simulation,
  fixed in the Go model and the real TypeScript client, with a regression test
  that fails without the fix.
- **A wide document took 6.5 s to build** (100,000 siblings of the root),
  because new siblings were inserted at the front of a list. A CPU profile
  pinned 45% of the time on that copy; storing them oldest-first made it
  57 ms (about 115x).
- **Every broadcast was JSON-encoded once per recipient.** A profile of the
  server under load showed it was the largest cost of the hot path; encoding
  once raised throughput 31% at 50 clients and 52% at 100 (alternating A/B,
  three runs each).
- **The editor caret jumped to the end** whenever a remote edit arrived.
  Fixed by anchoring the selection to CRDT elements; checked in a real
  browser with two tabs.
- **The web client crashed on a long single-author run.** Its tree walk was
  recursive, and about 10,000 characters typed or pasted in one run made the
  editor throw "Maximum call stack size exceeded". This was found while
  writing these docs by checking a performance claim that turned out to be
  true only for the Go side; the walk is now iterative and two tests fail on
  the old code.

## Performance

Measured on one Windows machine (12 logical CPUs, 7.3 GB RAM, Go 1.26.4,
PostgreSQL 17 on the same machine, load generators sharing the CPU). Full
methodology, tables and what was **not** measured are in
[`docs/performance.md`](docs/performance.md) and
[`docs/simulation.md`](docs/simulation.md).

| What | Result |
|---|---|
| Build a 100,000-character document from its operations (Go) | ~65-75 ms (typing or random shape) |
| One keystroke into a 100,000-character document | 1.4-2 microseconds |
| Snapshot encode, 100,000 characters | ~80 ms, ~130 bytes per character |
| Server, one hot document, 1 / 10 / 50 / 100 clients | 3,203 / 2,944 / 2,296 / 1,749 operations per second |
| Acknowledgement latency, one edit in flight per client, 10 / 50 / 100 clients | p50 3.1 / 21 / 57 ms |
| Simulator, every fault on | 10 clients x 100,000 operations (3 seeds), 50 x 20,000, 100 x 10,000: all converged, nothing lost |

The largest simulated configuration that was **not** run is 100 clients x
100,000 operations: every client holds a full replica, which needs about
7 GB, more than the development machine had.

## Known limitations

Stated up front, because they decide whether this is fit for a purpose.

- **No authentication or authorization.** Anyone who can reach the server
  can read, edit or revert any document, and a client can claim any client
  id. The WebSocket origin check accepts everything. This is deliberate for
  v1 and is the first thing to add before exposing it. (Presence is
  server-authoritative, so a client cannot spoof *presence*.)
- **One server process, one PostgreSQL.** No horizontal scaling and no
  multi-node story. One document is a single writer: operations on it are
  serialized, and the append to the database (about 0.4 ms) happens under the
  room's lock.
- **A reload does a full sync.** The client replica is not persisted, only
  its unacknowledged edits are. Server snapshots speed up rebuilding a room;
  they are not sent to clients.
- **No log compaction.** The log only grows. The design and why it was not
  implemented are in [`docs/log-compaction.md`](docs/log-compaction.md).
- **Plain text only**, and a revert matches characters by identity, so text a
  previous revert re-created is replaced by fresh copies on a later one.
- **Not tested:** more than one hot document at a time, runs longer than
  minutes, TLS or a reverse proxy, real network latency, the web client's
  rendering at very large sizes, and a real Prometheus scraping `/metrics`.
- **The race detector was not run.** `go test -race` needs a 64-bit C
  compiler the development machine lacked. Run it in CI before trusting the
  concurrency beyond what the tests show.
- **The browser UI was checked by hand in Chrome only**, with two tabs;
  there are no automated browser tests.
- A message-level duplicate (a retried `messageId`) is re-broadcast; this is
  harmless because applying an operation is idempotent, but it is noise.

The status of every issue listed in the original project handoff is in
[`docs/known-limitations.md`](docs/known-limitations.md).

## Repository layout

```
cmd/server        the HTTP/WebSocket/REST server
cmd/simulator     deterministic chaos simulation CLI
cmd/stress        load generator for a running server
internal/crdt     the CRDT engine: pure, no I/O (Go)
internal/protocol versioned wire protocol, encoding and validation
internal/sync     connections, document rooms, presence, snapshots, revert
internal/store    PostgreSQL: operation log, snapshots, documents, migrations
internal/history  time travel and revert planning
internal/api      REST API
internal/simulation  CRDT simulator and the end-to-end World simulator
internal/stress   load generator library
internal/logging  slog setup, access log
internal/metrics  Prometheus-format metrics registry
migrations        SQL schema
testdata          cross-language CRDT test vectors
web               Next.js client: CRDT port, sync client, editor UI
docs              design, protocol, measurements
```

## Documentation index

| | |
|---|---|
| [`docs/invariants.md`](docs/invariants.md) | the guarantees, numbered, each with how it is enforced |
| [`docs/crdt-specification.md`](docs/crdt-specification.md) | identifiers, ordering, operations, convergence argument |
| [`docs/architecture.md`](docs/architecture.md) | components and data flow |
| [`docs/websocket-protocol.md`](docs/websocket-protocol.md) | the wire protocol |
| [`docs/synchronization-protocol.md`](docs/synchronization-protocol.md) | reconnect, offline persistence, snapshots |
| [`docs/rest-api.md`](docs/rest-api.md) | documents, history, time travel, revert |
| [`docs/failure-model.md`](docs/failure-model.md) | what must survive, and which test covers each |
| [`docs/failure-scenarios.md`](docs/failure-scenarios.md) | each failure walked through: what happens, and how it is verified |
| [`docs/simulation.md`](docs/simulation.md) | the simulator, its faults, results and limits |
| [`docs/performance.md`](docs/performance.md) | benchmarks, profiling, load results |
| [`docs/operations.md`](docs/operations.md) | configuration, logs, metrics, profiling |
| [`docs/log-compaction.md`](docs/log-compaction.md) | why the log is not compacted, and how it could be |
| [`docs/known-limitations.md`](docs/known-limitations.md) | status of every known issue |
| [`docs/demo.md`](docs/demo.md) | a guided tour to run yourself |
| [`docs/resume-bullets.md`](docs/resume-bullets.md) | claims that the evidence supports, and the ones it does not |
