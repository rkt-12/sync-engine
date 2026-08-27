import { describe, expect, it } from "vitest";
import { ConnectionEvent, ConnectionState, transition } from "./state-machine";

describe("connection state machine", () => {
  it("walks the happy path and the reconnect loop", () => {
    const path: [ConnectionEvent, ConnectionState][] = [
      ["CONNECT", "connecting"],
      ["SOCKET_OPEN", "syncing"],
      ["SYNC_COMPLETE", "flushing"],
      ["ALL_ACKED", "live"],
      ["SOCKET_CLOSE", "backoff"],
      ["CONNECT", "connecting"],
      ["SOCKET_OPEN", "syncing"],
      ["SYNC_COMPLETE_EMPTY", "live"],
    ];
    let state: ConnectionState = "idle";
    for (const [event, want] of path) {
      state = transition(state, event)!;
      expect(state).toBe(want);
    }
  });

  it("rejects illegal events instead of moving", () => {
    expect(transition("idle", "SOCKET_OPEN")).toBeNull();
    expect(transition("live", "SYNC_COMPLETE")).toBeNull();
    expect(transition("backoff", "SOCKET_CLOSE")).toBeNull();
  });

  it("lets CLOSE end every started state", () => {
    for (const s of ["connecting", "syncing", "flushing", "live", "backoff"] as const) {
      expect(transition(s, "CLOSE")).toBe("idle");
    }
  });
});
