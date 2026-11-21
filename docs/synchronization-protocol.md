# Synchronization / Reconnection Protocol

Status: implemented (Phase 7, extended in Phases 8 and 11). The Phase 0
decisions below still hold; the reconnect flow, client state machine,
backoff, offline persistence and snapshot sections match the code.

## Decided in Phase 0

**Approach: server-sequence-offset catch-up, not a version vector.**

The system topology is star-shaped: clients only ever synchronize
through the single Go server, never directly with each other. In that
topology, "give me everything after server sequence N" is sufficient
and correct, because the server's Postgres `sequence_id` is a
strictly totally ordered, complete record of every operation ever
accepted for a document — order-independent because CRDT correctness
never depends on that log's order in the first place (see
`docs/crdt-specification.md`).

A version vector (one counter per client, compared pairwise) is the
textbook-correct answer for general peer-to-peer sync, but adds
complexity (vector growth, garbage collection for clients that never
return) unjustified for a star topology. It is noted here as future
work if this project ever grows a peer-to-peer or multi-server mode.

### Reconnect flow

1. Client reopens the socket and sends `join_document`. If its replica
   already holds server state, the payload carries
   `lastKnownServerSequence`; a freshly loaded page has an empty replica
   and omits it.
2. Server answers an offset join with `sync_response` pages (500 ops
   each, `hasMore` while more remain), and a join without an offset with
   one full `initial_sync`. A server that ignores the field still sends
   `initial_sync`, which the client accepts in the same state.
3. Client applies each page (idempotent per Invariant 1, so overlap is
   safe) and asks for the next page from the returned sequence until
   `hasMore` is false.
4. Client replays live operations held back during catch-up, re-applies
   restored pending operations, and flushes the pending queue.
5. Server persists and broadcasts these to other connected clients. The
   queue entry is deleted only when its acknowledgement arrives.

`lastKnownServerSequence` only moves forward (an empty page reports 0).
It advances from `initial_sync` and `sync_response`, and from
acknowledgements **only once the client is caught up** (not while
`syncing`).

Why acks are safe when live: the server persists and broadcasts under the
room lock, so every operation sequenced before an acknowledged one is
already ahead of that acknowledgement on the same socket.

Why not while syncing: a client sends its own operations as soon as the
socket opens, so the ack for one can arrive *before* the catch-up reply.
Counting it would record "known up to 50" with operations 6 to 49 never
received, and if the socket then dropped before the reply, the next
reconnect would ask for operations after 50 and skip 6 to 49 for good.
The Phase 11 simulation found this (clients ended up applying operations
whose parents they never had); the first version of this document argued
acks were always safe, which was wrong in that one state.

Live broadcasts carry no sequence, so the value can lag during a long
session; that only means a reconnect re-fetches a few operations the
replica already has.

### The three-way race

The scenario where (a) the server is sending missing operations,
(b) the client has unsent offline operations, and (c) new live
operations are being generated simultaneously is safe by construction:
CRDT correctness never depends on the order operations are applied in
(Invariant 2, Invariant 4). The only operational property that must
hold is that step 4 above is never silently lost, and
`lastKnownServerSeq` is never advanced past an operation the client
hasn't durably received — both are protocol/bookkeeping concerns, not
CRDT-correctness concerns.

## Client state machine

Defined in `web/src/lib/sync/state-machine.ts`; an event that is not
legal in the current state is logged and ignored.

| State | Meaning | Leaves on |
|---|---|---|
| `idle` | not started, or closed by the user | `CONNECT` -> `connecting` |
| `connecting` | socket opening | `SOCKET_OPEN` -> `syncing`; `SOCKET_CLOSE` -> `backoff` |
| `syncing` | joined, catching up | `SYNC_COMPLETE` -> `flushing`; `SYNC_COMPLETE_EMPTY` -> `live`; `SOCKET_CLOSE` -> `backoff` |
| `flushing` | caught up, pending queue being acknowledged | `ALL_ACKED` -> `live`; `SOCKET_CLOSE` -> `backoff` |
| `live` | caught up, nothing pending | `SOCKET_CLOSE` -> `backoff` |
| `backoff` | waiting to retry | `CONNECT` (timer) -> `connecting` |

`CLOSE` returns every started state to `idle`. Editing is allowed in
every state; it never waits on the network (local-first).

Live `operation` and `operation_batch` messages received in `syncing` are
buffered and applied after the last catch-up page, because an insert's
parent may still be in a page that has not arrived. The buffer is
dropped if the socket closes; the next catch-up re-delivers it.

## Reconnect backoff

Delay = `min(500 ms * 2^attempts, 10 s)`, multiplied by a random factor
in [0.8, 1.2] so clients that lost the server together do not retry
together. `attempts` resets to 0 when a catch-up completes.

## Offline persistence

Edits not yet acknowledged are stored in IndexedDB database
`sync-engine`, object store `pending`, key `[documentId, messageId]`,
value `{documentId, messageId, op}` where `op` is the canonical
operation JSON. Writes are serialized so a delete cannot overtake its
put.

On connect, entries for the document are loaded by document id only,
never by client id, so operations left by an abandoned tab are re-sent
by the next tab. Duplicates are harmless: they keep their own
`(clientId, counter)` id, and the CRDT and the database both treat a
repeat as a no-op. Restored operations are applied to the replica after
catch-up, in counter order, because their parents may be server
operations a fresh replica did not have.

The CRDT client id and the highest counter issued per document are kept
in `sessionStorage`, so a reload in the same tab never reuses an
operation id. It is `sessionStorage` rather than `localStorage` because
two tabs sharing an id would share counters. A duplicated tab inherits
the id until it reloads (known limit).

## Known limits

- The replica itself is not persisted, so a reload always does a full
  `initial_sync`. The server's snapshots (Phase 8) do not change that:
  they let a room be rebuilt quickly, but clients are still sent the
  whole log. Sending a snapshot to clients, and persisting the client
  replica, are not implemented.
- No message-level dedup by `messageId` (a retried message is
  re-broadcast; harmless).
- No authentication; client ids can be forged.

## Snapshots (server side)

A snapshot is the serialized CRDT state of a document plus
`included_up_to_seq`, the highest operation `sequence_id` it reflects.

- **Taking one.** The room keeps `lastSeq`, the highest sequence applied
  to its in-memory document, so the document always holds exactly the
  operations with `sequence_id <= lastSeq`. After every N persisted
  operations the room encodes the document under its lock and writes the
  bytes in the background, one write at a time. If an operation is ever
  persisted but fails to apply, the room stops snapshotting, because
  `lastSeq` could then claim an operation the state lacks.
- **Using one.** Building a room loads snapshots newest first, restores
  the first that validates (right document, no corruption), and replays
  only operations after its `included_up_to_seq`. If none is usable, or
  the replay fails, it replays the whole log. A recorded sequence that is
  too low only repeats idempotent work; too high would lose operations,
  which the room's `lastSeq` rule prevents.
- **Clients.** `initial_sync` still sends the full log. Serving a
  snapshot to clients (and persisting the client replica, which would
  avoid the full sync after a reload) needs a TypeScript restore and is
  not done.
- **Not done.** Log compaction (deleting operations a snapshot covers)
  is deliberately not implemented: `sync_request` serves operations by
  sequence, so compaction would need a minimum retained sequence and a
  snapshot-based answer for clients behind it.
