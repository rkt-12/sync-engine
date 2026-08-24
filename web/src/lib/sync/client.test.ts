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

  close(): void {}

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
