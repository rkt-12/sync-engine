import "fake-indexeddb/auto";
import { describe, expect, it } from "vitest";
import { RootID } from "../crdt/identifier";
import { InsertOperation } from "../crdt/operation";
import { IndexedDbPendingStore } from "./pending-store";

function op(counter: number, documentId = "d"): InsertOperation {
  const id = { clientId: 5, counter };
  return {
    kind: "insert", operationId: id, documentId, clientId: 5, logicalClock: counter,
    parentElementId: RootID, elementId: id, value: "x",
  };
}

describe("IndexedDbPendingStore", () => {
  it("round-trips operations per document and removes acknowledged ones", async () => {
    const store = new IndexedDbPendingStore();
    await store.put("d", { messageId: "5-1", op: op(1) });
    await store.put("d", { messageId: "5-2", op: op(2) });
    await store.put("other", { messageId: "5-1", op: op(1, "other") });

    expect((await store.load("d")).map((e) => e.messageId).sort()).toEqual(["5-1", "5-2"]);
    expect((await store.load("d"))[0].op.kind).toBe("insert");

    await store.remove("d", "5-1");
    expect((await store.load("d")).map((e) => e.messageId)).toEqual(["5-2"]);
    expect(await store.load("other")).toHaveLength(1);
  });

  it("survives reopening the database (a page reload)", async () => {
    await new IndexedDbPendingStore().put("reload", { messageId: "5-9", op: op(9, "reload") });
    expect(await new IndexedDbPendingStore().load("reload")).toHaveLength(1);
  });
});
