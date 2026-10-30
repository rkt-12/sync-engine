import { Document, ElementID, InsertOperation, DeleteOperation, LogicalClock, Operation, RootID } from "@/lib/crdt";
import { Envelope } from "@/lib/protocol/message";
import {
  buildJoinDocument,
  buildCursorUpdate,
  buildOperation,
  buildSyncRequest,
  decodeAcknowledgement,
  decodeCursorUpdate,
  decodePresenceUpdate,
  decodeInitialSync,
  decodeOperationBatchEnvelope,
  decodeOperationEnvelope,
  decodeSyncResponse,
} from "@/lib/protocol/codec";
import { ConnectionEvent, ConnectionState, transition } from "./state-machine";
import { defaultPendingStore, PendingStore } from "./pending-store";
import { getOrCreateClientId, loadClockHighWater, saveClockHighWater } from "./identity";

/**
 * SyncClient owns one document's local-first editing session: a local
 * CRDT replica, a WebSocket connection to the Go server, and the
 * pending-operations bookkeeping described in docs/architecture.md
 * ("Local-First Editing").
 *
 * Local-first flow (see docs, Section 7 of the original project brief):
 * user edits -> generate operation -> apply to local replica
 * immediately -> render -> send over the wire -> remove from pending on
 * acknowledgement. If the socket isn't open when an edit is made, the
 * operation stays applied locally and in the pending map, and is
 * flushed automatically once a connection re-establishes. Pending
 * operations are also written to IndexedDB (see pending-store.ts), so
 * they survive a page reload and are re-sent after the next sync.
 */

export type ConnectionStatus = ConnectionState;

/** Another client in the document. cursorOffset is where its cursor sits in the text now, or null if unknown. */
export interface PeerSnapshot {
  clientId: string;
  cursorOffset: number | null;
}

/** The local selection as text offsets (start == end for a plain caret). */
export interface LocalSelection {
  start: number;
  end: number;
}

export interface SyncClientSnapshot {
  text: string;
  connectionStatus: ConnectionStatus;
  clientId: string;
  documentId: string;
  pendingOperationCount: number;
  lastAcknowledgedServerSequence: number;
  operationCount: number;
  reconnectAttempts: number;
  peers: PeerSnapshot[];
  /** Where the local caret or selection is now, kept correct across remote edits; null until reported. */
  localSelection: LocalSelection | null;
}

export type Listener = (snapshot: SyncClientSnapshot) => void;

// At least the server's 50 ms relay interval, so the trailing update is never the one it drops.
const CURSOR_SEND_INTERVAL_MS = 80;
const RECONNECT_BASE_DELAY_MS = 500;
const RECONNECT_MAX_DELAY_MS = 10_000;

export class SyncClient {
  private readonly documentId: string;
  private readonly wsUrl: string;
  private readonly sessionClientId: string;
  private readonly crdtClientId: number;
  private readonly document: Document;
  private readonly clock = new LogicalClock();
  private readonly pending = new Map<string, Operation>(); // messageId -> operation awaiting ack
  private readonly listeners = new Set<Listener>();

  private ws: WebSocket | null = null;
  private status: ConnectionStatus = "idle";
  private reconnectAttempts = 0;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private closedByUser = false;
  private lastAckedServerSequence = 0;
  // Ephemeral presence (Invariant 9): never stored, cleared when the socket drops.
  private readonly peers = new Map<string, ElementID | null | undefined>(); // clientId -> cursor anchor
  private localCursor: ElementID | null | undefined; // undefined = never set
  private localSelectionEnd: ElementID | null | undefined;
  private lastSentCursorKey: string | null = null;
  private lastCursorSentAt = 0;
  private cursorTimer: ReturnType<typeof setTimeout> | null = null;
  private hasSynced = false; // replica already holds server state, so a reconnect can catch up incrementally
  private syncBuffer: Operation[] = []; // live operations received while catching up
  private readonly store: PendingStore | null;
  private restored: Promise<void> = Promise.resolve();
  private restoreDone = true;
  private storeQueue: Promise<void> = Promise.resolve(); // serializes writes so put/remove keep their order

  constructor(documentId: string, wsUrl: string, store: PendingStore | null = defaultPendingStore()) {
    this.store = store;
    this.documentId = documentId;
    this.wsUrl = wsUrl;
    this.crdtClientId = getOrCreateClientId();
    this.sessionClientId = String(this.crdtClientId);
    this.document = new Document(documentId);
    // Resume above every counter this replica issued before a reload.
    this.clock.observe(loadClockHighWater(documentId));
  }

  /** Subscribes to snapshot updates; immediately invoked once with the
   * current snapshot. Returns an unsubscribe function. */
  subscribe(listener: Listener): () => void {
    this.listeners.add(listener);
    listener(this.snapshot());
    return () => this.listeners.delete(listener);
  }

  connect(): void {
    this.closedByUser = false;
    this.restorePending();
    if (this.dispatch("CONNECT")) this.openSocket();
  }

  close(): void {
    this.closedByUser = true;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    this.ws?.close();
    this.dispatch("CLOSE");
  }

  /** Inserts value immediately after afterElementId (null = start of
   * document). Local-first: applied to the local replica before any
   * network round trip. */
  insertAfter(afterElementId: ElementID | null, value: string): void {
    const counter = this.nextCounter();
    const id = { clientId: this.crdtClientId, counter };
    const op: InsertOperation = {
      kind: "insert",
      operationId: id,
      documentId: this.documentId,
      clientId: this.crdtClientId,
      logicalClock: counter,
      parentElementId: afterElementId ?? RootID,
      elementId: id,
      value,
    };
    this.applyLocalAndSend(op);
  }

  /** Deletes the element at targetElementId. Local-first, like insertAfter. */
  deleteElement(targetElementId: ElementID): void {
    const counter = this.nextCounter();
    const op: DeleteOperation = {
      kind: "delete",
      operationId: { clientId: this.crdtClientId, counter },
      documentId: this.documentId,
      clientId: this.crdtClientId,
      logicalClock: counter,
      targetElementId,
    };
    this.applyLocalAndSend(op);
  }

  /** Returns the ElementID immediately before a given visible-text
   * offset, or null for "start of document" -- translates a cursor
   * position into a CRDT parent reference for insertAfter. */
  elementIdBeforeOffset(offset: number): ElementID | null {
    const visible = this.document.visibleSequence();
    if (offset <= 0) return null;
    return visible[Math.min(offset, visible.length) - 1] ?? null;
  }

  /** Returns the ElementID at a given visible-text offset (0-based), for deleteElement. */
  elementIdAtOffset(offset: number): ElementID | null {
    const visible = this.document.visibleSequence();
    return visible[offset] ?? null;
  }

  /**
   * Reports where the local cursor is, as a text offset. It is anchored to
   * the character before it (a CRDT element, never the number, so it keeps
   * its place as others edit) and sent to peers with a leading and a
   * trailing throttle: the first change goes out at once, a burst
   * collapses to one update, and the final position always follows.
   */
  setCursor(offset: number): void {
    this.localCursor = this.elementIdBeforeOffset(offset);
    this.localSelectionEnd = undefined; // a plain caret has no separate end
    this.flushCursor();
  }

  /**
   * Reports the local selection (start == end for a caret). Both ends are
   * anchored to CRDT elements rather than stored as numbers, so after a
   * remote edit the snapshot's localSelection still points at the same
   * place in the text. This is what keeps the editor caret from jumping
   * when someone else types. Peers are sent the start of the selection.
   */
  setSelection(start: number, end: number): void {
    this.setCursor(start); // clears any earlier end, so set the end afterwards
    this.localSelectionEnd = this.elementIdBeforeOffset(end);
  }

  private resolveLocalSelection(): LocalSelection | null {
    if (this.localCursor === undefined) return null;
    const start = this.document.visibleOffsetAfter(this.localCursor);
    const endAnchor = this.localSelectionEnd === undefined ? this.localCursor : this.localSelectionEnd;
    const end = this.document.visibleOffsetAfter(endAnchor);
    return start === null || end === null ? null : { start: Math.min(start, end), end: Math.max(start, end) };
  }

  private flushCursor(): void {
    if (this.localCursor === undefined) return;
    const key = this.localCursor === null ? "root" : `${this.localCursor.clientId}:${this.localCursor.counter}`;
    if (key === this.lastSentCursorKey) return;
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN || this.status === "connecting" || this.status === "syncing") return;

    const wait = this.lastCursorSentAt + CURSOR_SEND_INTERVAL_MS - Date.now();
    if (wait > 0) {
      if (!this.cursorTimer) {
        this.cursorTimer = setTimeout(() => {
          this.cursorTimer = null;
          this.flushCursor();
        }, wait);
      }
      return;
    }
    this.lastSentCursorKey = key;
    this.lastCursorSentAt = Date.now();
    this.ws.send(JSON.stringify(buildCursorUpdate(this.documentId, this.sessionClientId, this.localCursor)));
  }

  private nextCounter(): number {
    const counter = this.clock.next();
    saveClockHighWater(this.documentId, counter);
    return counter;
  }

  private snapshot(): SyncClientSnapshot {
    return {
      text: this.document.materialize(),
      connectionStatus: this.status,
      clientId: this.sessionClientId,
      documentId: this.documentId,
      pendingOperationCount: this.pending.size,
      lastAcknowledgedServerSequence: this.lastAckedServerSequence,
      operationCount: this.document.visibleSequence().length,
      reconnectAttempts: this.reconnectAttempts,
      localSelection: this.resolveLocalSelection(),
      peers: [...this.peers].map(([clientId, anchor]) => ({
        clientId,
        cursorOffset: anchor === undefined ? null : this.document.visibleOffsetAfter(anchor),
      })),
    };
  }

  private emit(): void {
    const snap = this.snapshot();
    for (const listener of this.listeners) listener(snap);
  }

  /** Moves the connection state machine; an illegal event is logged and ignored. */
  private dispatch(event: ConnectionEvent): boolean {
    const next = transition(this.status, event);
    if (next === null) {
      console.warn(`sync: ignoring ${event} in state ${this.status}`);
      return false;
    }
    this.status = next;
    this.emit();
    return true;
  }

  private openSocket(): void {
    const ws = new WebSocket(this.wsUrl);
    this.ws = ws;

    ws.addEventListener("open", () => {
      this.dispatch("SOCKET_OPEN");
      const since = this.hasSynced ? this.lastAckedServerSequence : undefined;
      ws.send(JSON.stringify(buildJoinDocument(this.documentId, this.sessionClientId, since)));
    });

    ws.addEventListener("message", (event) => {
      this.handleMessage(String(event.data));
    });

    ws.addEventListener("close", () => {
      this.ws = null;
      this.syncBuffer = []; // the next catch-up re-delivers anything held back
      this.peers.clear(); // the server re-announces everyone when we rejoin
      this.lastSentCursorKey = null; // and forgets our cursor, so send it again then
      if (this.cursorTimer) {
        clearTimeout(this.cursorTimer);
        this.cursorTimer = null;
      }
      if (!this.closedByUser) {
        this.dispatch("SOCKET_CLOSE");
        this.scheduleReconnect();
      }
    });

    // No handler needed for "error": the browser also fires "close"
    // right after a failed connection attempt, and that's where
    // reconnect scheduling happens -- handling both would risk
    // double-scheduling.
  }

  private scheduleReconnect(): void {
    if (this.reconnectTimer) return;
    const delay = Math.min(
      RECONNECT_BASE_DELAY_MS * 2 ** this.reconnectAttempts,
      RECONNECT_MAX_DELAY_MS,
    );
    const jitter = delay * (0.8 + Math.random() * 0.4); // +/- 20%
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      this.reconnectAttempts += 1;
      if (this.dispatch("CONNECT")) this.openSocket();
    }, jitter);
  }

  private handleMessage(raw: string): void {
    let env: Envelope;
    try {
      env = JSON.parse(raw) as Envelope;
    } catch {
      return;
    }

    switch (env.type) {
      case "initial_sync": {
        const { operations, serverSequence } = decodeInitialSync(env);
        this.applyRemote(operations);
        this.advanceServerSequence(serverSequence);
        this.finishSync();
        break;
      }

      case "operation": {
        this.applyLive([decodeOperationEnvelope(env)]);
        break;
      }

      case "operation_batch": {
        this.applyLive(decodeOperationBatchEnvelope(env));
        break;
      }

      case "acknowledgement": {
        const ack = decodeAcknowledgement(env);
        this.pending.delete(ack.acknowledgedMessageId);
        this.persist((store) => store.remove(this.documentId, ack.acknowledgedMessageId));
        if (this.pending.size === 0 && this.status === "flushing") this.dispatch("ALL_ACKED");
        // An ack only moves the known sequence once caught up. While syncing,
        // the ack for an operation sent right after joining can arrive before
        // the catch-up reply; counting it would claim operations not yet
        // received, and a drop before the reply would skip them for good
        // (found by the Phase 11 simulation).
        if (this.status !== "syncing") this.advanceServerSequence(ack.serverSequence);
        this.emit();
        break;
      }

      case "sync_response": {
        const { operations, hasMore, serverSequence } = decodeSyncResponse(env);
        this.applyRemote(operations);
        this.advanceServerSequence(serverSequence);
        if (hasMore) {
          this.emit();
          this.sendSyncRequest();
        } else if (this.status === "syncing") {
          this.finishSync();
        } else {
          this.emit();
        }
        break;
      }

      case "presence_update": {
        const status = decodePresenceUpdate(env);
        if (env.clientId === undefined || env.clientId === this.sessionClientId || status === undefined) break;
        if (status === "joined") {
          if (!this.peers.has(env.clientId)) this.peers.set(env.clientId, undefined);
        } else {
          this.peers.delete(env.clientId);
        }
        this.emit();
        break;
      }

      case "cursor_update": {
        const anchor = decodeCursorUpdate(env);
        if (env.clientId === undefined || env.clientId === this.sessionClientId || anchor === undefined) break;
        this.peers.set(env.clientId, anchor);
        this.emit();
        break;
      }

      case "error": {
        // A dedicated error listener could be added if the UI needs to
        // react beyond visibility in the console.
        console.error("sync: server reported an error:", env.payload);
        break;
      }

      default:
        break;
    }
  }

  /**
   * Applies operations received from the server. Every remote operation
   * advances the local Lamport clock first (local = max(local, remote)),
   * so the next local operation always gets a counter higher than any
   * operation this replica has seen (Invariant 12). All four receive
   * paths -- initial_sync, operation, operation_batch, sync_response --
   * go through here so none of them can skip the observe step.
   */
  private applyRemote(operations: Operation[]): void {
    for (const op of operations) {
      this.clock.observe(op.logicalClock);
    }
    this.document.applyBatch(operations);
  }

  /** The server reports 0 for an empty page, so the sequence only ever moves forward. */
  private advanceServerSequence(serverSequence: number): void {
    if (serverSequence > this.lastAckedServerSequence) this.lastAckedServerSequence = serverSequence;
  }

  /**
   * Live broadcasts that arrive while catching up are held back: an
   * insert's parent may sit in a page not yet received, and the CRDT
   * needs a parent before its child (docs/synchronization-protocol.md).
   * The catch-up response contains them anyway; applying twice is a no-op.
   */
  private applyLive(operations: Operation[]): void {
    if (this.status === "syncing") {
      this.syncBuffer.push(...operations);
      return;
    }
    this.applyRemote(operations);
    this.emit();
  }

  /** Last catch-up page applied: replay held-back live operations, restore the pending queue, flush. */
  private finishSync(): void {
    this.hasSynced = true;
    this.reconnectAttempts = 0;
    this.whenRestored(() => {
      this.applyRemote(this.syncBuffer.splice(0));
      this.applyRestoredPending();
      this.dispatch(this.pending.size > 0 ? "SYNC_COMPLETE" : "SYNC_COMPLETE_EMPTY");
      this.flushPending();
      this.flushCursor();
    });
  }

  /** Loads operations left unacknowledged by an earlier page load into the pending map. */
  private restorePending(): void {
    if (!this.store || !this.restoreDone) return;
    const store = this.store;
    this.restoreDone = false;
    this.restored = store
      .load(this.documentId)
      .then((entries) => {
        for (const { messageId, op } of entries) {
          if (!this.pending.has(messageId)) this.pending.set(messageId, op);
          this.clock.observe(op.logicalClock);
        }
      })
      .catch((err) => console.error("sync: restoring pending operations failed:", err))
      .finally(() => {
        this.restoreDone = true;
      });
  }

  /** Runs fn now if restore has finished (keeps the no-store path synchronous), else after it. */
  private whenRestored(fn: () => void): void {
    if (this.restoreDone) fn();
    else void this.restored.then(fn);
  }

  /**
   * Restored operations may depend on server operations a fresh replica
   * did not have until initial_sync, so they are applied only now, in
   * counter order (an operation's parent never has a higher counter).
   * Applying an operation already present is a no-op (Invariant 1).
   */
  private applyRestoredPending(): void {
    const ops = [...this.pending.values()].sort((a, b) => a.logicalClock - b.logicalClock);
    for (const op of ops) {
      try {
        this.document.apply(op);
      } catch (err) {
        console.error("sync: could not apply restored operation, keeping it queued:", err);
      }
    }
  }

  private persist(write: (store: PendingStore) => Promise<void>): void {
    const store = this.store;
    if (!store) return;
    this.storeQueue = this.storeQueue
      .then(() => write(store))
      .catch((err) => console.error("sync: persisting pending operations failed:", err));
  }

  private sendSyncRequest(): void {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return;
    this.ws.send(
      JSON.stringify(buildSyncRequest(this.documentId, this.sessionClientId, this.lastAckedServerSequence)),
    );
  }

  private flushPending(): void {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) return;
    for (const [messageId, op] of this.pending) {
      this.ws.send(JSON.stringify(buildOperation(this.documentId, this.sessionClientId, messageId, op)));
    }
  }

  private applyLocalAndSend(op: Operation): void {
    this.document.apply(op);
    const messageId = `${this.crdtClientId}-${op.operationId.counter}`;
    this.pending.set(messageId, op);
    this.persist((store) => store.put(this.documentId, { messageId, op }));
    this.emit();

    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      this.ws.send(JSON.stringify(buildOperation(this.documentId, this.sessionClientId, messageId, op)));
    }
    // If not connected, the operation stays in `pending` and is sent by
    // flushPending() once the next initial_sync completes.
  }
}
