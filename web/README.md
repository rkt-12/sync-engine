# sync-engine web client

The Next.js (App Router, TypeScript) front end of
[sync-engine](../README.md): a local-first collaborative editor.

```bash
npm install
npm run dev      # http://localhost:3000, expects the Go server on ws://localhost:8080/ws
npm test         # vitest, no browser needed
npm run lint
npm run build
```

Point it at a server elsewhere with `NEXT_PUBLIC_SYNC_SERVER_WS_URL`.

## Where things are

| Path | What |
|---|---|
| `src/lib/crdt/` | the CRDT (a TypeScript port of `internal/crdt`, checked against the same test vectors) |
| `src/lib/sync/client.ts` | `SyncClient`: local-first edits, reconnect, presence |
| `src/lib/sync/state-machine.ts` | the connection states and their legal transitions |
| `src/lib/sync/pending-store.ts` | the IndexedDB queue of unacknowledged edits |
| `src/lib/sync/identity.ts` | the per-tab client id and clock, kept across reloads |
| `src/lib/editor/` | text diffing, caret restore, remote-caret layout |
| `src/lib/protocol/` | message types and codec |
| `src/hooks/useSyncedDocument.ts` | the React hook the editor page uses |
| `src/app/documents/[id]/` | the editor page |

The document list on the home page is a `localStorage` convenience, not
the server's list of documents (the server has a REST API for that:
`../docs/rest-api.md`).
