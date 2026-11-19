# Operating the server

`go run ./cmd/server` (or the built binary). Everything is configured by
environment variables; none has a required value on a development machine.

| Variable | Default | Meaning |
|---|---|---|
| `DATABASE_URL` | `postgres://postgres:postgres@localhost:5432/sync_engine?sslmode=disable` | PostgreSQL connection string |
| `SERVER_ADDR` | `:8080` | address for HTTP, WebSocket (`/ws`), REST (`/api/...`), `/healthz` and `/metrics` |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`; anything else exits with status 2 |
| `LOG_FORMAT` | `text` | `text` for people, `json` for log pipelines; anything else exits with status 2 |
| `PPROF_ADDR` | unset (off) | serve Go profiling on this address, on its own listener |

## Logs

Structured (`log/slog`), one record per event, with fields rather than
interpolated text. The ones worth knowing:

- `room opened`: how a document's state was rebuilt: `recovered_from`
  (`log` or `snapshot`), `snapshot_version`, `snapshot_seq`,
  `replayed_operations`, `last_seq`, `duration_ms`.
- `message rejected` (warn): a client message the server refused, with
  `document_id`, `client_id`, `type` and the reason.
- `skipping unusable snapshot` / `snapshots unusable, replaying the full
  log` (warn): a snapshot failed validation; the room fell back to the
  log, so nothing is lost, but it is worth looking at why.
- `saving snapshot failed` (error), `snapshot saved` (debug).
- `http request`: method, path, status, `duration_ms`. `/healthz` and
  `/metrics` log at debug so probes and scrapes do not drown real traffic.
  A WebSocket's `duration_ms` is the length of the connection.

Internal REST errors are logged with the method, path and cause; the
client only ever sees "internal error".

## Metrics

`GET /metrics`, Prometheus text format (version 0.0.4). Main series:

| Series | Type | Meaning |
|---|---|---|
| `syncengine_connections`, `syncengine_rooms` | gauge | open WebSockets, open document rooms |
| `syncengine_connections_total` | counter | connections that completed the join handshake |
| `syncengine_operations_total{result}` | counter | `accepted`, `duplicate` (a retry), `rejected` (failed validation), `error` (database or replica failure) |
| `syncengine_operation_persist_seconds` | histogram | time to append one operation to the log |
| `syncengine_broadcast_messages_total{kind,result}` | counter | `operation`/`ephemeral` x `sent`/`dropped` (client's buffer full) |
| `syncengine_cursor_updates_total{result}` | counter | `relayed` or `throttled` |
| `syncengine_syncs_total{kind}` | counter | `initial` or `incremental` catch-ups |
| `syncengine_snapshots_total{result}`, `syncengine_snapshot_save_seconds` | counter, histogram | background snapshot writes |
| `syncengine_room_open_seconds{source}` | histogram | time to rebuild a room, by `snapshot` or `log` |
| `syncengine_reverts_total{result}` | counter | `applied`, `noop`, `error` |
| `syncengine_http_requests_total{method,route,status}`, `syncengine_http_request_seconds{route}` | counter, histogram | HTTP by matched route pattern, never raw path; WebSocket sessions are counted but not timed |
| `go_goroutines`, `go_heap_alloc_bytes`, `go_gc_cycles_total` | gauge | runtime basics |

Things to watch: `operations_total{result="error"}` rising (database
trouble); `broadcast_messages_total{kind="operation",result="dropped"}`
(clients too slow; the server closes them); `snapshots_total{result="failed"}`;
`room_open_seconds{source="log"}` growing (documents with no snapshot).

```yaml
scrape_configs:
  - job_name: sync-engine
    static_configs: [{targets: ["localhost:8080"]}]
```

The endpoint is on the public port and unauthenticated; like the rest of
the server it assumes a trusted network (see the no-authentication note in
`docs/rest-api.md`). That scrape config is untested against a real
Prometheus.

## Profiling

Off unless `PPROF_ADDR` is set. Use a loopback address; profiles expose
heap contents and goroutine stacks, so never expose it publicly.

```
PPROF_ADDR=127.0.0.1:6060 go run ./cmd/server
go tool pprof "http://127.0.0.1:6060/debug/pprof/profile?seconds=30"
go tool pprof http://127.0.0.1:6060/debug/pprof/heap
```

The simulator writes profiles directly:
`simulator -clients 50 -ops 20000 -chaos -cpuprofile cpu.pprof -memprofile mem.pprof`.

## Tools

- `cmd/simulator`: deterministic chaos runs (`docs/simulation.md`).
- `cmd/stress`: load against a running server (`docs/performance.md`).
