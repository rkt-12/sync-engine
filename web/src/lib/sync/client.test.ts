import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { RootID } from "../crdt/identifier";
import { InsertOperation } from "../crdt/operation";
import { marshalOperation } from "../crdt/serialization";
import "fake-indexeddb/auto";
import { SyncClient } from "./client";
import { IndexedDbPendingStore } from "./pending-store";

/**
 * Minimal stand-in for the browser WebSocket: records what the client
 * sends and lets the test push server messages in. No real network.
 */
class FakeWebSocket {
  static readonly OPEN = 1;
  static instances: FakeWebSocket[] = [];

  readyState = 0;
  sent: Record<string, unknown>[] = [];
  private listeners = new Map<string, ((event: { data?: unknown }) => void)[]>();

  constructor(public url: string) {
    FakeWebSocket.instances.push(this);
  }

  addEventListener(type: string, fn: (event: { data?: unknown }) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn]);
  }

  send(data: string): void {
    this.sent.push(JSON.parse(data));
  }

  close(): void {
    this.readyState = 3;
    this.fire("close", {});
  }

  drop(): void {
    this.close();
  }

  open(): void {
    this.readyState = FakeWebSocket.OPEN;
    this.fire("open", {});
  }

  receive(envelope: unknown): void {
    this.fire("message", { data: JSON.stringify(envelope) });
  }

  sentOperations(): { logicalClock: number }[] {
    return this.sent
      .filter((env) => env.type === "operation")
      .map((env) => env.payload as { logicalClock: number });
  }

  private fire(type: string, event: { data?: unknown }): void {
    for (const fn of this.listeners.get(type) ?? []) fn(event);
  }
}

const DOC = "doc-clock-test";

function remoteInsert(clientId: number, counter: number, value: string): unknown {
  const id = { clientId, counter };
  const op: InsertOperation = {
    kind: "insert",
    operationId: id,
    documentId: DOC,
    clientId,
    logicalClock: counter,
    parentElementId: RootID,
    elementId: id,
    value,
  };
  return JSON.parse(marshalOperation(op));
}

function envelope(type: string, payload: unknown): unknown {
  return { type, protocolVersion: 1, documentId: DOC, payload };
}

function clientIdOf(client: SyncClient): string {
  let id = "";
  client.subscribe((snap) => (id = snap.clientId))();
  return id;
}

function connectedClient(): { client: SyncClient; ws: FakeWebSocket } {
  const client = new SyncClient(DOC, "ws://test/ws", null); // null: no IndexedDB, so tests stay isolated
  client.connect();
  const ws = FakeWebSocket.instances.at(-1)!;
  ws.open();
  return { client, ws };
}

describe("SyncClient Lamport clock (Invariant 12)", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.stubGlobal("WebSocket", FakeWebSocket);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("observes initial_sync operations before generating local ones", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [remoteInsert(7, 50, "a")], serverSequence: 1 }));

    client.insertAfter(null, "b");

    expect(ws.sentOperations().at(-1)?.logicalClock).toBe(51);
  });

  it("observes a live operation broadcast", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    ws.receive(envelope("operation", remoteInsert(7, 100, "a")));

    client.insertAfter(null, "b");

    expect(ws.sentOperations().at(-1)?.logicalClock).toBe(101);
  });

  it("observes the highest clock in an operation_batch", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    ws.receive(envelope("operation_batch", [remoteInsert(7, 30, "a"), remoteInsert(8, 80, "b")]));

    client.insertAfter(null, "c");

    expect(ws.sentOperations().at(-1)?.logicalClock).toBe(81);
  });

  it("observes sync_response operations", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    ws.receive(envelope("sync_response", { operations: [remoteInsert(7, 40, "a")], serverSequence: 1, hasMore: false }));

    client.insertAfter(null, "b");

    expect(ws.sentOperations().at(-1)?.logicalClock).toBe(41);
  });

  it("never moves the clock backward when a remote clock is lower", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    client.insertAfter(null, "x"); // 1
    client.insertAfter(null, "y"); // 2
    client.insertAfter(null, "z"); // 3
    ws.receive(envelope("operation", remoteInsert(7, 1, "a")));

    client.insertAfter(null, "w");

    expect(ws.sentOperations().at(-1)?.logicalClock).toBe(4);
  });

  it("resumes counters above those issued before a reload (stable id + clock)", () => {
    const store = new Map<string, string>();
    vi.stubGlobal("sessionStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
    });

    const first = connectedClient();
    first.client.insertAfter(null, "a"); // counter 1
    first.client.insertAfter(null, "b"); // counter 2

    const second = connectedClient(); // simulated reload: new SyncClient, same storage
    second.client.insertAfter(null, "c");

    expect(clientIdOf(second.client)).toBe(clientIdOf(first.client));
    expect(second.ws.sentOperations().at(-1)?.logicalClock).toBe(3);
  });
});

describe("SyncClient durable pending queue", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.stubGlobal("WebSocket", FakeWebSocket);
  });
  afterEach(() => vi.unstubAllGlobals());

  it("re-sends operations from before a reload and drops them once acknowledged", async () => {
    const store = new IndexedDbPendingStore();

    // First page load: offline edit (socket never opens), then "reload".
    const before = new SyncClient(DOC, "ws://test/ws", store);
    before.insertAfter(null, "h");
    before.insertAfter(null, "i");
    await new Promise((r) => setTimeout(r, 20)); // let queued IndexedDB writes finish

    const after = new SyncClient(DOC, "ws://test/ws", store);
    after.connect();
    const ws = FakeWebSocket.instances.at(-1)!;
    ws.open();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    await new Promise((r) => setTimeout(r, 20));

    const sent = ws.sent.filter((e) => e.type === "operation");
    expect(sent).toHaveLength(2);
    let text = "";
    after.subscribe((s) => (text = s.text))();
    expect(text.length).toBe(2);

    for (const env of sent) {
      ws.receive({ type: "acknowledgement", protocolVersion: 1, payload: { acknowledgedMessageId: env.messageId, serverSequence: 1 } });
    }
    await new Promise((r) => setTimeout(r, 20));
    expect(await store.load(DOC)).toHaveLength(0);
  });
});

describe("SyncClient connection states", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.stubGlobal("WebSocket", FakeWebSocket);
  });
  afterEach(() => vi.unstubAllGlobals());

  const statusOf = (client: SyncClient) => {
    let status = "";
    client.subscribe((s) => (status = s.connectionStatus))();
    return status;
  };

  it("goes connecting -> syncing -> flushing -> live around a pending edit", () => {
    const client = new SyncClient(DOC, "ws://test/ws", null);
    expect(statusOf(client)).toBe("idle");
    client.insertAfter(null, "a"); // offline edit, stays pending
    client.connect();
    expect(statusOf(client)).toBe("connecting");
    const ws = FakeWebSocket.instances.at(-1)!;
    ws.open();
    expect(statusOf(client)).toBe("syncing");
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    expect(statusOf(client)).toBe("flushing");
    const sent = ws.sent.find((e) => e.type === "operation")!;
    ws.receive({ type: "acknowledgement", protocolVersion: 1, payload: { acknowledgedMessageId: sent.messageId, serverSequence: 1 } });
    expect(statusOf(client)).toBe("live");
  });

  it("goes straight to live with nothing pending, and to backoff when the socket drops", () => {
    vi.useFakeTimers();
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    expect(statusOf(client)).toBe("live");
    ws.drop();
    expect(statusOf(client)).toBe("backoff");
    vi.runOnlyPendingTimers();
    expect(statusOf(client)).toBe("connecting");
    client.close();
    expect(statusOf(client)).toBe("idle");
    vi.useRealTimers();
  });
});

describe("SyncClient incremental reconnect", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.stubGlobal("WebSocket", FakeWebSocket);
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  const joinOf = (ws: FakeWebSocket) => ws.sent.find((e) => e.type === "join_document")!.payload;
  const textOf = (client: SyncClient) => {
    let text = "";
    client.subscribe((s) => (text = s.text))();
    return text;
  };

  it("joins fresh with no offset, then reconnects asking only for what it missed", () => {
    const { ws } = connectedClient();
    expect(joinOf(ws)).toEqual({});
    ws.receive(envelope("initial_sync", { operations: [remoteInsert(7, 1, "a")], serverSequence: 5 }));

    ws.drop();
    vi.runOnlyPendingTimers();
    const ws2 = FakeWebSocket.instances.at(-1)!;
    ws2.open();
    expect(joinOf(ws2)).toEqual({ lastKnownServerSequence: 5 });
  });

  it("finishes catch-up across sync_response pages and never moves the sequence backward", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 5 }));
    ws.drop();
    vi.runOnlyPendingTimers();
    const ws2 = FakeWebSocket.instances.at(-1)!;
    ws2.open();

    ws2.receive(envelope("sync_response", { operations: [remoteInsert(7, 1, "a")], serverSequence: 6, hasMore: true }));
    expect(ws2.sent.at(-1)).toMatchObject({ type: "sync_request", payload: { lastKnownServerSequence: 6 } });
    ws2.receive(envelope("sync_response", { operations: [remoteInsert(7, 2, "b")], serverSequence: 7, hasMore: false }));
    let snap = { connectionStatus: "", lastAcknowledgedServerSequence: 0 };
    client.subscribe((s) => (snap = s))();
    expect(snap).toMatchObject({ connectionStatus: "live", lastAcknowledgedServerSequence: 7 });
    expect(textOf(client)).toBe("ba"); // root siblings: higher counter first

    ws2.receive(envelope("sync_response", { operations: [], serverSequence: 0, hasMore: false }));
    client.subscribe((s) => (snap = s))();
    expect(snap.lastAcknowledgedServerSequence).toBe(7);
  });

  it("holds live operations back while syncing, then applies them once catch-up ends", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("operation", remoteInsert(7, 1, "a"))); // arrives mid-sync
    expect(textOf(client)).toBe("");
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    expect(textOf(client)).toBe("a");
  });

  it("sends offline edits after an incremental catch-up", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 3 }));
    ws.drop();
    client.insertAfter(null, "x"); // typed while disconnected
    vi.runOnlyPendingTimers();
    const ws2 = FakeWebSocket.instances.at(-1)!;
    ws2.open();
    ws2.receive(envelope("sync_response", { operations: [], serverSequence: 3, hasMore: false }));
    expect(ws2.sentOperations()).toHaveLength(1);
  });
});

describe("SyncClient presence and cursors", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.stubGlobal("WebSocket", FakeWebSocket);
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  const peersOf = (client: SyncClient) => {
    let peers: { clientId: string; cursorOffset: number | null }[] = [];
    client.subscribe((s) => (peers = s.peers))();
    return peers;
  };
  const presence = (clientId: string, status: string) => ({
    type: "presence_update", protocolVersion: 1, documentId: DOC, clientId, payload: { status },
  });
  const cursor = (clientId: string, client: number, counter: number) => ({
    type: "cursor_update", protocolVersion: 1, documentId: DOC, clientId,
    payload: { afterElementIdClient: client, afterElementIdCounter: counter },
  });
  const sentCursors = (ws: FakeWebSocket) =>
    ws.sent.filter((e) => e.type === "cursor_update").map((e) => e.payload as { afterElementIdClient: number; afterElementIdCounter: number });

  function liveClient() {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [remoteInsert(7, 1, "a"), remoteInsert(7, 2, "b")], serverSequence: 2 }));
    return { client, ws };
  }

  it("tracks who is here and where their cursor is", () => {
    const { client, ws } = liveClient(); // text: "ba"? root siblings 7:2 before 7:1
    ws.receive(presence("42", "joined"));
    expect(peersOf(client)).toEqual([{ clientId: "42", cursorOffset: null }]);

    ws.receive(cursor("42", 7, 2)); // after the first character in document order
    expect(peersOf(client)).toEqual([{ clientId: "42", cursorOffset: 1 }]);
    ws.receive(cursor("42", 0, 0)); // the start of the document
    expect(peersOf(client)).toEqual([{ clientId: "42", cursorOffset: 0 }]);

    ws.receive(presence("42", "left"));
    expect(peersOf(client)).toEqual([]);
  });

  it("keeps a peer's cursor in place when the character it sits after is deleted", () => {
    const { client, ws } = liveClient();
    ws.receive(cursor("42", 7, 1)); // after the last character (offset 2)
    expect(peersOf(client)[0].cursorOffset).toBe(2);

    const del = { kind: "delete", operationId: { clientId: 9, counter: 5 }, documentId: DOC, clientId: 9, logicalClock: 5, targetElementId: { clientId: 7, counter: 1 } };
    ws.receive(envelope("operation", del));
    expect(peersOf(client)[0].cursorOffset).toBe(1); // text shrank; the cursor stays at the end of what is left
  });

  it("shows an unknown anchor as no position until that character arrives", () => {
    const { client, ws } = liveClient();
    ws.receive(cursor("42", 99, 1));
    expect(peersOf(client)[0].cursorOffset).toBeNull();
    ws.receive(envelope("operation", remoteInsert(99, 1, "z")));
    expect(peersOf(client)[0].cursorOffset).not.toBeNull();
  });

  it("ignores malformed or self-addressed presence and never throws", () => {
    const { client, ws } = liveClient();
    ws.receive({ type: "cursor_update", protocolVersion: 1, documentId: DOC, clientId: "42", payload: { afterElementIdClient: "x" } });
    ws.receive({ type: "cursor_update", protocolVersion: 1, documentId: DOC, clientId: "42", payload: { afterElementIdClient: 0, afterElementIdCounter: 5 } });
    ws.receive({ type: "presence_update", protocolVersion: 1, documentId: DOC, clientId: "42", payload: { status: "dancing" } });
    ws.receive({ type: "presence_update", protocolVersion: 1, documentId: DOC, payload: { status: "joined" } });
    expect(peersOf(client)).toEqual([]);
  });

  it("forgets everyone when the socket drops", () => {
    const { client, ws } = liveClient();
    ws.receive(presence("42", "joined"));
    ws.drop();
    expect(peersOf(client)).toEqual([]);
  });

  it("sends the first cursor change at once, collapses a burst, and still sends the last position", () => {
    const { client, ws } = liveClient();
    client.setCursor(0);
    expect(sentCursors(ws)).toHaveLength(1);

    client.setCursor(1);
    client.setCursor(2); // inside the interval: held
    expect(sentCursors(ws)).toHaveLength(1);

    vi.advanceTimersByTime(100); // the trailing send carries the final position
    const sent = sentCursors(ws);
    expect(sent).toHaveLength(2);
    expect(sent[1]).toEqual({ afterElementIdClient: 7, afterElementIdCounter: 1 }); // after the 2nd visible character

    client.setCursor(2); // unchanged anchor: nothing to say
    vi.advanceTimersByTime(200);
    expect(sentCursors(ws)).toHaveLength(2);
  });

  it("sends the cursor once synced, and again after a reconnect", () => {
    const client = new SyncClient(DOC, "ws://test/ws", null);
    client.setCursor(0); // before any connection
    client.connect();
    const ws = FakeWebSocket.instances.at(-1)!;
    ws.open();
    expect(sentCursors(ws)).toHaveLength(0); // still syncing
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    expect(sentCursors(ws)).toHaveLength(1);

    ws.drop();
    vi.runOnlyPendingTimers();
    const ws2 = FakeWebSocket.instances.at(-1)!;
    ws2.open();
    ws2.receive(envelope("sync_response", { operations: [], serverSequence: 0, hasMore: false }));
    expect(sentCursors(ws2)).toHaveLength(1); // the server forgot it, so it is resent
  });
});

describe("SyncClient local selection survives remote edits (bug 8)", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.stubGlobal("WebSocket", FakeWebSocket);
  });
  afterEach(() => vi.unstubAllGlobals());

  const selectionOf = (client: SyncClient) => {
    let sel: { start: number; end: number } | null = null;
    client.subscribe((s) => (sel = s.localSelection))();
    return sel;
  };

  function typedClient() {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 0 }));
    for (const ch of "hello") client.insertAfter(client.elementIdBeforeOffset(Number.MAX_SAFE_INTEGER), ch);
    return { client, ws };
  }

  it("is null until the editor reports a selection", () => {
    const { client } = typedClient();
    expect(selectionOf(client)).toBeNull();
  });

  it("moves right when a remote user types before the caret", () => {
    const { client, ws } = typedClient();
    client.setSelection(3, 3); // he|llo
    ws.receive(envelope("operation", remoteInsert(9, 100, "X"))); // lands at the start of the text
    expect(selectionOf(client)).toEqual({ start: 4, end: 4 }); // still between "he" and "llo"
  });

  it("stays put when a remote user types after the caret", () => {
    const { client, ws } = typedClient();
    client.setSelection(1, 1); // h|ello
    const last = client.elementIdAtOffset(4)!; // the final "o"
    const tail = { kind: "insert", operationId: { clientId: 9, counter: 100 }, documentId: DOC, clientId: 9, logicalClock: 100,
      parentElementId: last, elementId: { clientId: 9, counter: 100 }, value: "X" };
    ws.receive(envelope("operation", tail));
    expect(selectionOf(client)).toEqual({ start: 1, end: 1 });
  });

  it("keeps both ends of a range", () => {
    const { client, ws } = typedClient();
    client.setSelection(1, 4); // h[ell]o
    ws.receive(envelope("operation", remoteInsert(9, 100, "X")));
    expect(selectionOf(client)).toEqual({ start: 2, end: 5 });
  });

  it("settles where the text was when a remote user deletes the character it followed", () => {
    const { client, ws } = typedClient();
    client.setSelection(2, 2); // he|llo, anchored after the second "l"'s predecessor "e"
    const eId = client.elementIdAtOffset(1)!;
    const del = { kind: "delete", operationId: { clientId: 9, counter: 200 }, documentId: DOC, clientId: 9, logicalClock: 200, targetElementId: eId };
    ws.receive(envelope("operation", del));
    expect(selectionOf(client)).toEqual({ start: 1, end: 1 }); // h|llo
  });
});

describe("SyncClient known-sequence bookkeeping", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.stubGlobal("WebSocket", FakeWebSocket);
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("does not let an ack received while syncing claim operations it has not received", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 5 }));
    ws.drop();
    vi.runOnlyPendingTimers();

    const ws2 = FakeWebSocket.instances.at(-1)!;
    ws2.open(); // syncing: the catch-up reply has not arrived
    client.insertAfter(null, "x"); // sent at once, before the reply
    const sent = ws2.sent.find((e) => e.type === "operation")!;
    ws2.receive({ type: "acknowledgement", protocolVersion: 1, payload: { acknowledgedMessageId: sent.messageId, serverSequence: 50 } });

    ws2.drop(); // the connection dies before the catch-up reply (operations 6..49) arrives
    vi.runOnlyPendingTimers();
    const ws3 = FakeWebSocket.instances.at(-1)!;
    ws3.open();

    const join = ws3.sent.find((e) => e.type === "join_document")!.payload;
    expect(join).toEqual({ lastKnownServerSequence: 5 }); // not 50
  });

  it("still advances on acks once live", () => {
    const { client, ws } = connectedClient();
    ws.receive(envelope("initial_sync", { operations: [], serverSequence: 5 }));
    client.insertAfter(null, "x");
    const sent = ws.sent.find((e) => e.type === "operation")!;
    ws.receive({ type: "acknowledgement", protocolVersion: 1, payload: { acknowledgedMessageId: sent.messageId, serverSequence: 6 } });

    let seq = 0;
    client.subscribe((snap) => (seq = snap.lastAcknowledgedServerSequence))();
    expect(seq).toBe(6);
  });
});
