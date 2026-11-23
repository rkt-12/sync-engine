# Log compaction: analysis, and why it is not implemented

The original brief asked for an analysis of compacting the operation log, with
an implementation only "if correctness can be kept". This is the analysis.
**Nothing here is implemented.** The conclusion is that the correctness cost is
real, the benefit at this project's scale is small, and the right time to build
it is when a measured problem asks for it.

## The problem

The `operations` table only grows: every insert and every delete, including all
the deleted characters, is kept forever. That has three costs:

1. **Storage**, growing with total edits ever made, not with document size.
2. **Rebuilding a room without a snapshot** replays the whole log. Snapshots
   (Phase 8) already fix this: a room is rebuilt from the newest snapshot plus
   only the log after it.
3. **A fresh client download is the whole log**, because `initial_sync` sends
   every operation. Snapshots do not help here; they are not sent to clients.

So snapshots solved the server's startup time, and what remains is disk and the
client's first download. Neither was a bottleneck in anything measured: building
a 100,000-character document from its operations takes about 70 ms in Go
(`docs/performance.md`). Nothing was measured at the scale where the log's size
matters.

## Why it is hard here

**1. Deleted characters cannot simply be dropped.** A delete only marks an
element as a tombstone; the element stays in the tree because other operations
may still name it, as the parent of an insert or the target of a delete. Dropping
it is safe only once no replica can ever send an operation that refers to it.
That condition is *causal stability*: every replica has seen the delete, and no
pending operation anywhere builds on that element. In a star topology with
clients that can be offline for arbitrarily long, "every replica" is unbounded.
A client that went offline a month ago may hold pending edits that name an old
character as their parent.

**2. It conflicts with an invariant this project states.** History is
append-only: nothing edits or removes an operation once it is in the log
(`docs/invariants.md`). Time travel and revert both read the log's past;
`versions/{sequence}` for a sequence before a compaction horizon would no longer
be answerable. Compaction means either giving up history before the horizon or
moving it to an archive and keeping both in step.

**3. Catch-up needs a second path.** A reconnecting client sends the last
sequence it knew. If that is older than the compaction horizon, the operations
it needs no longer exist, and the server would have to answer with a snapshot
instead. The web client cannot restore a snapshot today (that code does not
exist in TypeScript), and its replica is not persisted, so it would have to
discard its replica and re-sync, then reconcile its pending edits against the new
base. That is new, delicate client logic.

**4. Idempotence needs memory.** A retried operation is a no-op because its id is
already in the log (and in the room's applied set). After compaction the id of a
dropped operation is gone from the log, so the server must keep the set of
applied ids (a snapshot already stores it) or a per-client high-water mark. A
high-water mark works only if every client's counters are contiguous, which they
are not: counters are Lamport clocks, so a client's counter jumps forward whenever
it observes a higher clock from someone else.

**5. The proof obligation.** The strongest property the project has is Invariant
8: snapshot plus the log after it equals replaying everything. Compaction changes
that to snapshot plus the *surviving* log equals what everyone expects, which is
a different and weaker-looking statement that needs its own property test and its
own simulator scenarios (long-offline clients meeting a compacted server).

## Options

**A. Truncate the prefix a snapshot covers.** Keep a snapshot as the base, delete
log rows up to its sequence, and record the horizon. Initial sync becomes
snapshot plus tail; a client behind the horizon takes the snapshot path.
- It keeps tombstones (they are inside the snapshot), so point 1 does not bite:
  nothing is garbage-collected, only the log rows are.
- It does not shrink the *document* state, only the log; a snapshot is about 130
  bytes per element including tombstones.
- It needs: a horizon column, an archive or an explicit decision to lose history
  before it, a snapshot-based initial sync and a TypeScript restore (points 2 and
  3), and the tests in point 5.

**B. Garbage-collect tombstones.** Remove deleted elements that are causally
stable. This is the only option that shrinks the document itself, and the only one
that needs the unbounded-replica problem solved: in practice by declaring clients
dead after some period and forcing them to re-sync, accepting that their pending
edits may reference elements that no longer exist. **Not recommended** for this
project: the failure mode is silent loss of an offline user's edits.

**C. Keep the log, move it.** Partition the table (by document or by time) and
move cold partitions to cheaper storage. No protocol change and no new invariant;
history stays complete. This handles disk growth without touching correctness.

## Recommendation

1. **Do nothing now.** There is no measured problem, and every option adds risk
   to the guarantees the project is built to demonstrate.
2. When the log's size becomes a measured problem, try **C** first, because it
   costs no correctness.
3. If client download time becomes the problem, build **A** with its
   prerequisites, in this order: a TypeScript snapshot restore, a snapshot-based
   initial sync (useful on its own: it also fixes the full download on reload),
   then the horizon and the archive.
4. Do **not** build **B** without a way to prevent silent loss for long-offline
   clients.

## What would have to be tested for A

- A property test that for random logs and a random horizon, snapshot plus
  surviving log gives the same state as the full log (the existing
  snapshot-equivalence test is the template).
- Simulator scenarios in which a client stays offline across a compaction and then
  reconnects, with and without pending edits that name old elements, checked with
  the same end-state comparison the simulator already uses.
- A test that an operation retried after its row was truncated is still applied
  once.
- The history and revert API behaviour at and before the horizon, decided and
  tested.

## Measurements that would justify revisiting this

None of these exists yet: operation row size on disk; log size against document
size for realistic editing; initial-sync time for a document with a large edit
history; room-open time without snapshots at that size.
