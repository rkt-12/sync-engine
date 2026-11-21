# Known limitations and the status of the original issues

The project handoff listed ten known bugs, gaps and risks. This is where
each one ended up, with the evidence, followed by what else is known to be
missing. "Fixed" means a test fails without the fix.

## The original ten

| # | Issue | Status | Evidence |
|---|---|---|---|
| 1 | TypeScript client never advanced its Lamport clock on received operations | **Fixed** (before Phase 7) | `client.test.ts`: every receive path (initial sync, live operation, batch, catch-up page) is checked to raise the next local clock; a lower remote clock never moves it back |
| 2 | Server persisted before validating, so a client could append to another document's log | **Fixed** (before Phase 7) | `Document.Validate` runs before `AppendOperation`; batches check the document up front; `TestDocumentRoom_HandleOperation_RejectsForeignDocument` |
| 3 | No message-level dedup by `messageId` | **Open, harmless.** A retried message is re-broadcast | duplicates are already no-ops in the CRDT and the database (`UNIQUE(document_id, operation_id)`); the cost is a redundant broadcast |
| 4 | Every reconnect received a full `initial_sync` | **Fixed** (Phase 7), except after a page reload | a reconnecting client joins with `lastKnownServerSequence` and gets paginated `sync_response`; `TestEndToEnd_ReconnectWithOffset_ReceivesOnlyMissedOperations`. A reload still does a full sync (see below) |
| 5 | Offline edits lost on reload; new random client id each load | **Fixed** (Phase 7) | unacknowledged edits persist in IndexedDB and are resent; the client id and clock survive a reload (`sessionStorage`). One limit: a duplicated browser tab shares the id until it reloads |
| 6 | WebSocket origin check accepts everything; no authentication; client ids can be forged | **Open, by design for v1.** Presence is no longer forgeable | the cursor and presence relay uses the connection's own id, not the sender's claim (`TestEndToEnd_CursorAndPresenceOverWebSocketNeverReachTheLog`). Operations still carry a client-chosen id |
| 7 | Materialize and walk are recursive, so a long single-author chain could be deep | **Fixed in the web client; measured fine in Go** | the TypeScript walk overflowed the stack at about 10,000 characters and is now iterative (two tests fail on the old code); Go handles a 100,000-deep chain (`TestDocument_DeepChainMaterializes`). The sibling-insert cost that was the real scaling hazard is fixed too (`docs/performance.md`) |
| 8 | Editor cursor jumped when remote updates arrived; presence unwired | **Fixed** (Phase 10) | the caret and selection are anchored to CRDT elements and restored after a remote edit; checked in a real browser with two tabs. Presence and cursors are wired, throttled and shown |
| 9 | No REST API; the document list was a `localStorage` convenience | **Partly fixed** (Phase 9) | `docs/rest-api.md`: list, create, get, history, time travel, revert. The web UI's document list is still the `localStorage` convenience and there is no history or revert screen |
| 10 | Inserts assume their parent was delivered first | **Open, as a stated assumption, with mitigations** | the client holds live operations back while catching up (`TestWorld_*` fail without it), and the server refuses an insert whose parent it lacks and the client resends it after catch-up. A truly out-of-order stream is not buffered |

## Everything else that is missing or limited

**Security and deployment**

- No authentication, no authorization, no rate limiting, no TLS handling.
  Anyone who can reach the server can read, edit and revert any document, and
  `/metrics` and the REST API are open on the same port.
- A single server process and a single PostgreSQL: no horizontal scaling.
- `PPROF_ADDR` profiling is unauthenticated and must stay on loopback.

**Scale and behaviour**

- One document is a single writer: its operations are serialized, and the
  database append happens under the room lock (about 0.4 ms), which bounds a
  hot document to roughly 2,600-3,500 operations a second on the development
  machine. Many documents at once were not measured.
- The operation log is never compacted (`docs/log-compaction.md`).
- Every client holds the whole document in memory (about 55-70 MiB per
  100,000 characters including overhead), and a page reload downloads the whole
  log.
- Plain text only. Reverting matches characters by identity, so text a
  previous revert re-created is replaced by fresh copies on a later revert to
  another version.

**What was not tested**

- `go test -race` was never run (it needs a 64-bit C compiler the
  development machine lacked).
- 100 clients with 100,000 operations in the simulator, and 50 with 100,000,
  were not run for memory (`docs/simulation.md`).
- The simulator drives a Go port of the web client, not the TypeScript itself;
  the TypeScript client is covered by unit tests with a fake socket and by
  manual browser checks in Chrome only.
- There are no automated browser tests, no soak tests, and no test of a real
  Prometheus scraping `/metrics`.
- Failure modes 12 (slow consumer) and 13 (malformed or oversized message)
  are covered by unit tests but not by the simulator (`docs/failure-model.md`).

**Environment notes**

- `go.mod` still carries `replace` directives pointing some `golang.org/x/*`
  modules at GitHub mirrors. They were added for a network-restricted sandbox
  and are probably unnecessary now; they were left alone rather than removed
  untested.
- Developed and tested on Windows only; the repository's files use CRLF in
  the working tree, which makes `gofmt -l` list files that are formatted
  correctly.
