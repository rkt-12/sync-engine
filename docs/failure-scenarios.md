# Failure scenarios

What happens, step by step, when things go wrong, and how each claim is
checked. [`failure-model.md`](failure-model.md) lists the failure modes and
which test covers each; this page explains the mechanisms. Each scenario ends
with **Verified by** and **Limits**.

Terms: the **log** is the append-only operations table in PostgreSQL, the
source of truth. A **room** is the server's in-memory copy of one document.
A client's **pending** edits are the ones applied locally but not yet
acknowledged.

## 1. A client loses its connection mid-edit

The client keeps editing: each edit is applied to its local copy at once and
stored as pending (in memory and in IndexedDB). It retries the socket with
exponential backoff (500 ms doubling to 10 s, plus or minus 20% jitter so many
clients that lost the server together do not return together).

On reconnect it joins with `lastKnownServerSequence`, receives only the log
after that point, applies it, and resends each still-pending edit. An edit the
server already stored but never acknowledged (the ack was lost) is resent too;
the server stores it once because an operation id is unique and storing it again
returns the existing sequence.

**Verified by:** the end-to-end simulation's offline-edit and partition
scenarios (messages in flight in both directions are discarded on a drop); a
byte-for-byte comparison of every replica, the server and a replay of the log;
unit tests of the client state machine.
**Limits:** only if the client reconnects. An edit made in a tab that is closed
for good, with its pending edits in IndexedDB, is picked up by the next tab that
opens the same document in that browser, which resends it; if nobody ever does,
it stays there.

## 2. A client is offline for a long time

Same mechanism, longer. Nothing expires: pending edits wait as long as the
browser keeps IndexedDB. The catch-up is paginated (500 operations per page), so
a long absence is several round trips, not one huge message.

**Verified by:** simulator partitions that hold clients offline across many
other edits. **Limits:** the client has no age limit and the server never gives
up on a client; there is also no test that fixes a particular duration, and a
catch-up that needs more than one page is not measured to occur in the small
scenarios.

## 3. Two people edit the same spot at the same time

Both insert "after" the same character. Each insert has a unique id
`(counter, clientId)`, and siblings under one parent are ordered by that id, so
every replica orders the two the same way regardless of arrival order. Nothing is
decided by wall-clock time.

**Verified by:** randomized convergence runs with 5 to 15 clients and
heavy contention (thousands of seeds), and shared test vectors that the Go and
TypeScript implementations must both pass.
**Limits:** which person's text comes first is decided by the ids, so it is
arbitrary but the same everywhere. By construction two people typing runs at the
same spot do not interleave their characters (each typed character is a child of
the one before, so a run stays together), but that was reasoned from the design,
not tested separately; and it holds for text typed as a run, not for edits that
jump around.

## 4. A delete arrives before the insert it targets

The delete is remembered as a pending tombstone and applied the moment the
insert arrives, so order does not matter.

**Verified by:** the snapshot-equivalence property test generates logs that
contain exactly this case at random, and the CRDT unit tests cover it directly.
**Limits:** the simulator's end-to-end runs may reach this case but do not count
it.

## 5. The same operation arrives twice

Applying an operation twice changes nothing: the CRDT remembers the ids it has
applied, the log has a unique constraint on `(document_id, operation_id)`, and a
re-append returns the original sequence.

**Verified by:** duplicate delivery in every simulation; retries after lost
acknowledgements; the CRDT idempotence tests.
**Limits:** a retried message is still re-broadcast to the other clients (they
apply it as a no-op). That is wasted traffic, not a correctness problem.

## 6. The server restarts

Clients' sockets drop and they reconnect as in scenario 1. The restarted server
rebuilds each room when it is next needed: from the newest valid snapshot plus
only the log after it, or from the whole log. No acknowledged operation is lost,
because an operation is acknowledged only after its row is in the database.

A snapshot can be missing, stale, corrupt, or for the wrong document. Each is
detected (the snapshot is validated like any untrusted input), skipped with a
warning, and the room falls back to an older snapshot or the log. Losing a
snapshot costs time, never data.

**Verified by:** the simulator restarts the server hundreds of times per run,
drops or corrupts the newest snapshot at some of them, and at every restart
checks that the recovered room equals a replay of the whole log; the
snapshot-equivalence property test; deliberately breaking recovery makes these
fail.
**Limits:** a restart in the simulator lands between messages, never inside a
handler, so a crash in the middle of writing an operation is not simulated (the
database's own transaction guarantees are what cover that). PostgreSQL
corruption is out of scope.

## 7. A reconnecting client's acknowledgement races its catch-up

A client sends its own edits as soon as the socket opens, so the server's
acknowledgement for one can arrive before the catch-up reply. The client used to
treat that ack as "I now know the log up to sequence 50", even though it had not
received 6 to 49. If the connection then dropped before the reply, the next
reconnect asked for operations after 50 and skipped 6 to 49 forever.

An acknowledgement now moves the known sequence only once the client is caught
up. This is the one real defect the simulator found.

**Verified by:** the simulation (four scenarios fail if the old behaviour is
restored) and a regression test in the TypeScript client.
**Limits:** found in this project's own code; other races of the same kind may
exist in code paths the simulator does not drive.

## 8. A live edit arrives while a client is still catching up

An insert's parent might be in a part of the log the client has not received
yet. The client holds live operations back while syncing and applies them after
the catch-up (the catch-up reply contains them anyway; applying twice is a
no-op).

**Verified by:** the simulator splits the server's "join" from its "catch-up
reply" so other clients' operations can land in between; removing the hold-back
fails most scenarios.
**Limits:** the web client's own copy of this logic is covered by unit tests, not
by the simulator, which drives a Go port of it.

## 9. A client is too slow to keep up

Each connection has a bounded send buffer. If it is full when an *operation*
needs to be delivered, the server closes that connection (the client reconnects
and catches up from its offset). If it is full for a *presence or cursor* message,
that message is dropped and the connection stays open, since presence is allowed
to be lossy.

**Verified by:** room unit tests and metrics tests (`broadcast_messages_total`
counts sent and dropped for each kind). **Limits:** not covered by the
simulator.

## 10. The same client connects twice

The newest connection wins. The room closes the older one, and the older
connection's departure is not announced to others, so a reconnect does not make
the person flicker out and back in.

**Verified by:** the simulator's half-open ("zombie") connections, where the
server never noticed the old socket died, and room tests.
**Limits:** two browser tabs sharing one id (a duplicated tab) fight over it
until one reloads.

## 11. Someone sends garbage

A malformed, oversized or out-of-protocol message is rejected with an `error`
message and a warning in the server log (document, client, type and reason); an
operation for the wrong document, or one whose parent the room has not seen, never
reaches the log. Messages are limited to 64 KiB. Cursor payloads are validated.

**Verified by:** protocol and room unit tests; the end-to-end test over a real
socket. **Limits:** not covered by the simulator, and this is input validation,
not security: there is **no authentication**, a client can claim any client id for
its operations, and anyone who can reach the server can edit or revert anything.
Only presence (who is here, whose cursor is where) is protected from spoofing.

## 12. Someone reverts a document

A revert computes the difference between now and an earlier version and writes it
as **new operations**: text typed since is tombstoned, text deleted since is
re-created. The old operations are untouched, every connected client receives the
result as one batch, and the revert can itself be reverted. If it fails part-way,
the operations already written stay and repeating the request plans only what is
left.

**Verified by:** 150 random histories times 7 target versions each (the document
reads exactly like the target afterwards), a test that asserts earlier log entries
are unchanged, and a manual check in a browser where a revert, and the revert of
that revert, appeared in two open tabs without a reload.
**Limits:** characters are matched by identity, so a later revert replaces text a
previous revert re-created even if it is unchanged; and there is no permission
check on who may revert.

## What is not covered at all

- Anything involving more than one server process.
- A clock that jumps (nothing depends on wall-clock time, so nothing should break,
  but no test sets one).
- A database that is slow rather than down, beyond the operation timings in the
  metrics.
- Disks filling up, memory exhaustion, and process kills in the middle of a write.
