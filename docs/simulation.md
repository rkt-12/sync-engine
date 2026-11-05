# Simulation

`internal/simulation` has two simulators. Both are seeded and fully
deterministic: a failing run is reproduced exactly by its seed and flags.

| | `Run` (Phase 2) | `RunWorld` (Phase 11) |
|---|---|---|
| Tests | the CRDT alone | the real server room plus clients that follow the web client's protocol |
| Network | operations delivered to every replica in random causal orders, with duplicates | per-client queues the scheduler controls: delay, lost messages, drops, restarts |
| Server | none | the real `sync.DocumentRoom` (validation, persistence, acknowledgement, broadcast, catch-up, snapshots, recovery) |
| Entry | `go test` | `go test`, and `cmd/simulator` |

This page is about `RunWorld`.

## What it models

- **Server:** the real `sync.DocumentRoom`, built on an in-memory log
  and snapshot store that behave like the Postgres ones (append-only,
  idempotent per operation, sequence ids, newest three snapshots kept).
  The log and snapshots survive a simulated restart, as Postgres does.
- **Clients:** a Go port of the web client's protocol behavior
  (`web/src/lib/sync/client.ts`): local-first edits, a pending map that
  is resent after every catch-up, incremental reconnect from the last
  known sequence, live operations held back while catching up, and
  operations sent as soon as a connection exists even while syncing.
- **Network:** each client has an outbox (to the server) and an inbox
  (from it). Each queue is in order, like TCP, and the scheduler picks
  which client acts next, so delivery order across clients is arbitrary.
  The server's reply to a join is produced as a separate step from
  registering the connection, as in `Server.ServeWS`, so other clients'
  operations can be persisted and broadcast in between.
- **Workload:** each edit is an insert after a random known element, or
  (with `-typing`) after the client's own previous character, or a
  delete of a random known element, which may already be deleted. Edits
  are applied locally at once.

## Faults

| Fault | Meaning |
|---|---|
| disconnect / reconnect | a connection drops with anything in flight in either direction lost; the client keeps editing offline, then returns and catches up from its last known sequence |
| partition / heal | a group of up to half the clients is cut off at once; healing reconnects everyone |
| zombie | the server does not notice a dropped connection (half-open socket); it lingers in the room until the client rejoins and replaces it |
| server restart | the room and every in-flight message vanish and every connection drops; the room is rebuilt from the newest usable snapshot plus the log tail, or the whole log |
| lost / corrupt snapshot | at a restart the newest snapshot may be dropped (the write never landed) or corrupted; recovery must fall back |

## What is checked

At every server restart: the recovered room equals a replay of the whole
log, byte for byte (Invariant 8).

When the edits stop and the system has been run until quiet:

1. every client is connected, caught up, with nothing pending or in flight;
2. every operation any client created is in the durable log, and the log
   holds exactly that many (Invariant 3);
3. the log replays cleanly from nothing;
4. the server's in-memory document and **every client's replica** are
   byte-identical to that replay, tombstones, applied-operation set and
   pending deletes included (Invariant 2).

## Running it

```
go test ./internal/simulation              # about 47 s
go test -short ./internal/simulation       # a tenth of the seeds, about 7 s
go run ./cmd/simulator -clients 50 -ops 20000 -chaos
go run ./cmd/simulator -clients 8 -ops 2000 -runs 300 -seed 1000 -chaos
```

`-chaos` turns on every fault at moderate rates (and snapshots every
1000 operations); any fault flag you pass explicitly wins over it. The
exit code is 1 if any run breaks an invariant, and the output names the
seed and the flags that reproduce it.

## Results

Measured on one machine: Windows 11, 7.3 GB RAM (about 1.3 GB free at the
time), Go 1.26.4, one process. Every run used `-chaos`. All passed.

| Clients | Operations | Runs | Wall time per run | Peak process memory |
|---|---|---|---|---|
| 10 | 100,000 | seeds 1, 2, 3 | 21.6 s, 21.8 s, 21.8 s | 836 MiB (seed 1), 901 MiB (seeds 2-3) |
| 50 | 20,000 | seed 1 | 12.0 s | 581 MiB |
| 100 | 10,000 | seed 1 | 10.0 s | 557 MiB |
| 8 | 2,000 | 300 seeds (1000-1299) | 40 s for all 300 | 29 MiB |

The 300-seed sweep covered 600,000 edits, 4,339 disconnects, 9,166
reconnects, 722 partitions and 852 server restarts, with no failure. The
100,000-operation run at seed 1 had 721 disconnects, 154 restarts and
5,746 operations the server refused at first and accepted after a resend.

**Not run: 100 clients with 100,000 operations, or 50 clients with
100,000.** Each client holds a full replica, about 55 to 70 MiB per
100,000 elements, so those need roughly 7 GB and 3.4 GB; this machine
could not hold them. The CLI accepts those sizes, but no claim is made
for them until they have been run. Until then the largest verified
points are 10 clients at 100,000 operations, and 100 clients at 10,000.

Time is dominated by JSON decoding: every client decodes every broadcast
operation, so cost grows with clients x operations. The simulator keeps
that, rather than cache decodes, to stay faithful to the protocol.

## What it found

- **Acknowledgement before catch-up (fixed).** A client sends its own
  operations as soon as the socket opens, so the server's
  acknowledgement for one can arrive before the catch-up reply. The
  client recorded "known up to 50" without having received operations 6
  to 49, and if the connection dropped before the reply, the next
  reconnect skipped them for good: clients then applied operations whose
  parents they never had. The rule now is that acknowledgements move the
  known sequence only once caught up. The same fix is in the web client,
  with a regression test, and `docs/synchronization-protocol.md` is
  corrected.

## How much to trust it (mutation checks)

A simulation that passes proves little unless it can fail. These
deliberate breaks each make it fail, and were each reverted:

| Break | Caught by |
|---|---|
| acknowledgements ignored (pending never cleared) | clients not settled |
| acknowledgement advances the known sequence while syncing (the bug above) | offline, partition, zombie and everything-at-once scenarios |
| live operations not held back while syncing | most scenarios (needs the non-atomic join) |
| pending operations not resent after catch-up | operations never reach the log |
| reconnect offset one too high | replicas diverge |
| snapshot records a sequence one too high | recovery differs from log replay |
| recovery ignores a corrupt snapshot's validation error | recovery differs from log replay |

## Limits

- One scheduler thread: no true parallelism inside the server. Race
  conditions inside a handler are for `go test -race` (not runnable on
  this machine: no 64-bit gcc) and the room's own tests.
- A restart lands between two scheduler steps, never inside a handler,
  so it models a crash between messages, not a torn write.
- Each queue is in order. There is no reordering within one connection
  (as on TCP) and no message loss without a disconnect.
- The client is a Go port of the web client, kept in step by hand. The
  bug above was found in the port and then confirmed against, and fixed
  in, the TypeScript client. The simulation does not execute the
  TypeScript.
- The log and snapshots are in memory, not Postgres, and the transport
  is queues, not WebSockets. Postgres and real sockets are covered by the
  store and end-to-end tests.
- Presence, history and revert are not simulated.
- One document, one server.
