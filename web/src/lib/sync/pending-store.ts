import { Operation } from "@/lib/crdt";
import { marshalOperation, unmarshalOperation } from "@/lib/crdt/serialization";

/**
 * Durable queue of operations a replica has applied locally but the
 * server has not acknowledged (Phase 7, part 2). It is what lets offline
 * edits survive a page reload.
 *
 * Entries are keyed by (documentId, messageId) and read back by
 * document only, never by client id: a tab that finds operations left by
 * an abandoned tab simply re-sends them. That is safe because operations
 * carry their own (clientId, counter) ids and the server and the CRDT
 * both treat a repeat as a no-op (Invariant 1).
 */
export interface PendingEntry {
  messageId: string;
  op: Operation;
}

export interface PendingStore {
  load(documentId: string): Promise<PendingEntry[]>;
  put(documentId: string, entry: PendingEntry): Promise<void>;
  remove(documentId: string, messageId: string): Promise<void>;
}

const DB_NAME = "sync-engine";
const STORE = "pending";

interface Row {
  documentId: string;
  messageId: string;
  op: string; // canonical JSON from marshalOperation
}

function request<T>(req: IDBRequest<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}

export class IndexedDbPendingStore implements PendingStore {
  private db: Promise<IDBDatabase> | null = null;

  private open(): Promise<IDBDatabase> {
    this.db ??= new Promise((resolve, reject) => {
      const req = indexedDB.open(DB_NAME, 1);
      req.onupgradeneeded = () => {
        req.result.createObjectStore(STORE, { keyPath: ["documentId", "messageId"] });
      };
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error);
    });
    return this.db;
  }

  private async store(mode: IDBTransactionMode): Promise<IDBObjectStore> {
    return (await this.open()).transaction(STORE, mode).objectStore(STORE);
  }

  async load(documentId: string): Promise<PendingEntry[]> {
    const rows = await request<Row[]>(
      (await this.store("readonly")).getAll(IDBKeyRange.bound([documentId, ""], [documentId, "￿"])),
    );
    return rows.map((r) => ({ messageId: r.messageId, op: unmarshalOperation(r.op) }));
  }

  async put(documentId: string, entry: PendingEntry): Promise<void> {
    const row: Row = { documentId, messageId: entry.messageId, op: marshalOperation(entry.op) };
    await request((await this.store("readwrite")).put(row));
  }

  async remove(documentId: string, messageId: string): Promise<void> {
    await request((await this.store("readwrite")).delete([documentId, messageId]));
  }
}

/** The IndexedDB store when the browser has one, otherwise null (SSR, tests, blocked storage). */
export function defaultPendingStore(): PendingStore | null {
  return typeof indexedDB === "undefined" ? null : new IndexedDbPendingStore();
}
