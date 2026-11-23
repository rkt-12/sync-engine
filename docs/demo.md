# A guided tour

Ten minutes, two browser tabs and a terminal. Every step below was run for
real before this page was written; the **Observed** notes are what actually
happened (Chrome, Windows, local PostgreSQL 17), so you can tell whether
yours behaves the same. Setup is in the [README](../README.md#running-it).

Start the server and the client in two terminals:

```bash
go run ./cmd/server          # :8080
cd web && npm run dev        # :3000
```

## 1. Two people, one document

Open `http://localhost:3000/documents/demo?title=Demo` in **two tabs**. Type
`hello` in tab A.

- Tab B shows `hello` as you type.
- The status badge says **Live**, and each tab lists the other in the
  presence strip ("#1234 at 5": a short id and where their cursor is). A
  coloured flag marks their caret in the text.

*Observed:* tab B received the text, showed Live, and listed tab A with its
cursor at 5.

## 2. Kill the server while people are typing

Stop the server (Ctrl+C in its terminal). Then type in **both** tabs: put the
caret at the very end of tab A and type ` from A`; in tab B press Ctrl+Home
and type `B says: `.

- Both badges change to **Disconnected - retrying**. Typing still works: the
  edits apply instantly because every tab holds a full copy of the document.
- **Pending operations** counts edits not yet acknowledged, and **Reconnect
  attempts** climbs as the client retries with exponential, jittered backoff
  (500 ms doubling to a 10 s cap).
- The tabs now disagree. That is expected; they are offline.

*Observed:* tab A showed `hello from A` with 7 pending, tab B showed
`B says: hello` with 8 pending (one pending operation per character typed).
The presence strip was emptied in both, since presence is only meaningful
while connected.

## 3. Bring the server back

Start the server again.

- Within a few seconds both tabs return to **Live** and **Pending
  operations** drops to 0.
- Both tabs show the **same text**, with both people's edits in it.

*Observed:* both tabs ended on `B says: hello from A`, Live, 0 pending, and
saw each other again. B's edit landed at the start and A's at the end, which
is where each typed it.

What happened: each client reconnected asking only for what it missed (its
last known server sequence), applied it, then resent its pending edits. The
CRDT merged them without a conflict because every edit names the character
it follows, not a number.

## 4. Reload while offline

Stop the server again, type something in tab A (we typed
` [typed offline, then reloaded]`), then **reload tab A while the server is
still down**.

*Observed after the reload, with the server down:*

- **Pending operations stayed at 31**, restored from IndexedDB, and the
  client id was the same as before the reload. The edits were not lost.
- The editor box was **empty**. This is a real limitation: only unacknowledged
  edits are saved in the browser, not the document, so until the server is back
  there is nothing to show. The 31 edits are safe but invisible.

Start the server. Tab A re-downloads the document, applies its restored edits
and resends them; tab B receives them.

*Observed:* tab A showed the full text again, tab B received the edits, both
Live with 0 pending.

## 5. History, time travel and revert

Everything the server accepts is in an append-only log. With the document id
you used (`demo` here):

```bash
curl localhost:8080/api/documents/demo                    # includes latestSequence
curl "localhost:8080/api/documents/demo/history?limit=6"  # the first operations: type, value, who
curl localhost:8080/api/documents/demo/versions/<sequence> # the text as of any point
```

Pick the sequence of the fifth operation from the history and **revert** to
it, with both tabs still open:

```bash
curl -X POST localhost:8080/api/documents/demo/revert -d '{"toSequence": <sequence>}'
```

*Observed:* the response was `{"appended":46,"latestSequence":...}` and **both
tabs changed to `hello` immediately**, with no reload. Reverting to the same
point again returned `"appended":0` (nothing to do).

Now undo the revert by reverting to the sequence from just before it. *Observed:*
`{"appended":46,...}`, and both tabs showed the full text again. A revert adds
operations; it never removes history, so it can itself be reverted.

Two things to know when you try it:

- **Sequences are database-wide**, not per document. The first operation of
  our demo document had sequence 250,988 because other documents had used the
  numbers before it. Take sequences from the history, don't guess them.
- Sequences name versions. Timestamps in the history are for display only.

## 6. What the server saw

```bash
curl localhost:8080/metrics | grep syncengine_
```

*Observed* after the steps above: 2 connections open, 1 room, 31 operations
accepted in that server run, reverts `applied` 2 and `noop` 1, and syncs
`incremental` 1 (tab B reconnecting with its offset) and `initial` 1 (tab A
after the reload). The metrics are a good way to check that the system did what
you think it did.

## 7. Break it on purpose, with a seed

The simulator runs the real server code against thousands of faults and
checks nothing was lost:

```bash
go run ./cmd/simulator -clients 50 -ops 20000 -chaos
go run ./cmd/simulator -clients 8 -ops 2000 -runs 300 -chaos
```

Each run prints its seed; a failure prints the exact flags that reproduce it.
For load against a running server:

```bash
go run ./cmd/stress -url ws://localhost:8080/ws -clients 50 -ops 200
```

## 8. Clean up

The demo document stays in your database. Remove it with:

```bash
psql -d sync_engine -c "DELETE FROM operations WHERE document_id='demo'; DELETE FROM snapshots WHERE document_id='demo'; DELETE FROM documents WHERE id='demo';"
```
