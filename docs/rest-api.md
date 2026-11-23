# REST API

Served by `cmd/server` next to the WebSocket (`/ws`), implemented in
`internal/api`. Live editing stays on the WebSocket; this API is for
document management, reading the log, time travel and revert.

There is no authentication (see "Known limits"). Errors are
`{"error": "<message>"}`; 5xx responses never carry internal detail.

| Method and path | Purpose |
|---|---|
| `GET /api/documents` | List documents, newest first |
| `POST /api/documents` | Create a document |
| `GET /api/documents/{id}` | Metadata plus `latestSequence` |
| `GET /api/documents/{id}/history` | Page through the operation log |
| `GET /api/documents/{id}/versions/{sequence}` | The text as of a log sequence |
| `POST /api/documents/{id}/revert` | Revert to an earlier version |

## Documents

`POST /api/documents` takes `{"id": "...", "title": "..."}`. `id` is
optional (a random 16-character id is generated); when given it must be
1 to 128 characters of letters, digits, `.`, `_` or `-`, starting with a
letter or digit. Unknown fields are rejected. Responses: `201` with
`{id, title, createdAt}`, `409` if the id exists, `400` for bad input.

A document is also created implicitly the first time a client joins its
id over the WebSocket, so the two paths never conflict.

## History

`GET /api/documents/{id}/history?after=<sequence>&limit=<n>` returns

```json
{
  "entries": [
    {"sequence": 7, "type": "insert", "clientId": 12, "counter": 3,
     "value": "a", "parentElementId": {"clientId": 12, "counter": 2},
     "createdAt": "2026-10-10T14:00:00Z"},
    {"sequence": 8, "type": "delete", "clientId": 12, "counter": 4,
     "targetElementId": {"clientId": 12, "counter": 3},
     "createdAt": "2026-10-10T14:00:01Z"}
  ],
  "hasMore": true,
  "nextAfter": 8
}
```

`limit` defaults to 100 (maximum 1000). Pass `nextAfter` as `after` to
get the next page. `createdAt` is display only: versions are named by
`sequence`, never by time (Invariant 5).

## About sequences

A `sequence` is the operations table's database-wide serial number, **not** a
per-document count: other documents use the numbers too, so a document's first
operation can have sequence 250,988. Take sequences from the history or from
`latestSequence`; do not assume they start at 1 or are dense.

## Time travel

`GET /api/documents/{id}/versions/{sequence}` returns
`{"sequence": 2, "text": "he"}`: the document once the operations with
`sequence_id <= sequence` had been applied. `0` is the empty document;
a sequence beyond `latestSequence` is `404`. It starts from the nearest
snapshot not newer than the request (Invariant 8) and replays the rest.

## Revert

`POST /api/documents/{id}/revert` with `{"toSequence": 2}`.

Reverting never edits or deletes history (Invariant 3 and the
append-only log). The CRDT cannot un-delete, so the difference is
written as **new operations**:

- text typed after that version is tombstoned by delete operations;
- text deleted since is re-created as new elements, placed right after
  its predecessor;
- text present in both is left alone, so other users' edits in it are
  not disturbed.

The operations are authored by the reserved client id `2147483647`
(`history.RevertClientID`), persisted and applied like any edit, and
broadcast to every connected client as one `operation_batch`. Because a
revert is itself a point in the log, it can be reverted: revert to the
sequence from just before it to undo it.

Response: `{"appended": 3, "latestSequence": 8}`. `appended` is `0` when
the document already reads that way, in which case nothing is written or
broadcast. `404` for an unknown document or a sequence beyond the log.

If a revert fails part-way, the operations already written stay (each was
valid); repeating the request plans only what is still missing.

## Known limits

- No authentication or authorization: anyone who can reach the server
  can revert any document. Out of scope for v1 (handoff guide, bug 6).
- A revert matches characters by identity, so text a previous revert
  re-created is replaced by fresh copies on a later revert to another
  version, even if unchanged (`shortcut:` note in `history.PlanRevert`).
- A revert reads the target version before taking the room lock but
  plans and writes under it, so very large documents hold up editing
  for the length of the write.
- Revert rebuilds the target by replaying the log from the nearest
  snapshot; with no snapshot that is the whole log.
