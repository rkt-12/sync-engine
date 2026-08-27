/**
 * The client's connection lifecycle as an explicit state machine
 * (Phase 7, part 3). Keeping it a pure table, separate from the socket
 * code, makes every legal move visible and testable, and makes an
 * illegal one (say, a stale socket event) detectable instead of silently
 * corrupting state. Specified in docs/synchronization-protocol.md.
 */
export type ConnectionState =
  | "idle" //       not started, or closed by the user
  | "connecting" // socket opening
  | "syncing" //    joined; catching up from the server (initial_sync / sync_response pages)
  | "flushing" //   caught up; sending the pending queue until everything is acknowledged
  | "live" //       caught up and nothing pending
  | "backoff"; //   socket lost; waiting to retry

export type ConnectionEvent =
  | "CONNECT" //       connect() called, or the retry timer fired
  | "SOCKET_OPEN"
  | "SYNC_COMPLETE" // final catch-up page applied, pending queue non-empty
  | "SYNC_COMPLETE_EMPTY" // final catch-up page applied, nothing pending
  | "ALL_ACKED" //     pending queue became empty
  | "SOCKET_CLOSE"
  | "CLOSE"; //        user closed the client

const TRANSITIONS: Record<ConnectionState, Partial<Record<ConnectionEvent, ConnectionState>>> = {
  idle: { CONNECT: "connecting" },
  connecting: { SOCKET_OPEN: "syncing", SOCKET_CLOSE: "backoff", CLOSE: "idle" },
  syncing: {
    SYNC_COMPLETE: "flushing",
    SYNC_COMPLETE_EMPTY: "live",
    SOCKET_CLOSE: "backoff",
    CLOSE: "idle",
  },
  flushing: { ALL_ACKED: "live", SOCKET_CLOSE: "backoff", CLOSE: "idle" },
  live: { SOCKET_CLOSE: "backoff", CLOSE: "idle" },
  backoff: { CONNECT: "connecting", CLOSE: "idle" },
};

/** Returns the next state, or null when the event is not legal in `from`. */
export function transition(from: ConnectionState, event: ConnectionEvent): ConnectionState | null {
  return TRANSITIONS[from][event] ?? null;
}
