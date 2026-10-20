import { ElementID, Operation } from "@/lib/crdt/operation";
import { RootID, isRoot } from "@/lib/crdt/identifier";
import { marshalOperation, unmarshalOperation } from "@/lib/crdt/serialization";
import {
  AcknowledgementPayload,
  CURRENT_PROTOCOL_VERSION,
  CursorUpdatePayload,
  PresenceStatus,
  PresenceUpdatePayload,
  Envelope,
  InitialSyncPayload,
  JoinDocumentPayload,
  SyncRequestPayload,
  SyncResponsePayload,
} from "./message";

/** Builds a join_document envelope. */
export function buildJoinDocument(
  documentId: string,
  clientId: string,
  lastKnownServerSequence?: number,
): Envelope {
  const payload: JoinDocumentPayload = lastKnownServerSequence === undefined ? {} : { lastKnownServerSequence };
  return {
    type: "join_document",
    protocolVersion: CURRENT_PROTOCOL_VERSION,
    documentId,
    clientId,
    payload,
  };
}

/** Builds an operation envelope carrying a single CRDT operation. */
export function buildOperation(
  documentId: string,
  clientId: string,
  messageId: string,
  op: Operation,
): Envelope {
  return {
    type: "operation",
    protocolVersion: CURRENT_PROTOCOL_VERSION,
    documentId,
    clientId,
    messageId,
    // marshalOperation already produces canonical JSON text; parse it
    // back so it nests as a plain object in the envelope, matching what
    // JSON.stringify(envelope) will produce on the wire (equivalent to
    // Go's json.RawMessage embedding).
    payload: JSON.parse(marshalOperation(op)),
  };
}

/** Builds a sync_request envelope. */
export function buildSyncRequest(
  documentId: string,
  clientId: string,
  lastKnownServerSequence: number,
): Envelope {
  const payload: SyncRequestPayload = { lastKnownServerSequence };
  return {
    type: "sync_request",
    protocolVersion: CURRENT_PROTOCOL_VERSION,
    documentId,
    clientId,
    payload,
  };
}

/** Extracts the CRDT operation carried by an operation envelope. */
export function decodeOperationEnvelope(env: Envelope): Operation {
  if (env.type !== "operation") {
    throw new Error(`decodeOperationEnvelope: envelope type is "${env.type}", want "operation"`);
  }
  return unmarshalOperation(JSON.stringify(env.payload));
}

/** Extracts the CRDT operations carried by an operation_batch envelope. */
export function decodeOperationBatchEnvelope(env: Envelope): Operation[] {
  if (env.type !== "operation_batch") {
    throw new Error(`decodeOperationBatchEnvelope: envelope type is "${env.type}", want "operation_batch"`);
  }
  const rawOps = env.payload as unknown[];
  return rawOps.map((raw) => unmarshalOperation(JSON.stringify(raw)));
}

/** Extracts the operations and server sequence from an initial_sync envelope. */
export function decodeInitialSync(env: Envelope): { operations: Operation[]; serverSequence: number } {
  if (env.type !== "initial_sync") {
    throw new Error(`decodeInitialSync: envelope type is "${env.type}", want "initial_sync"`);
  }
  const payload = env.payload as InitialSyncPayload;
  return {
    operations: payload.operations.map((raw) => unmarshalOperation(JSON.stringify(raw))),
    serverSequence: payload.serverSequence,
  };
}

/** Extracts the operations, server sequence, and pagination flag from a sync_response envelope. */
export function decodeSyncResponse(
  env: Envelope,
): { operations: Operation[]; serverSequence: number; hasMore: boolean } {
  if (env.type !== "sync_response") {
    throw new Error(`decodeSyncResponse: envelope type is "${env.type}", want "sync_response"`);
  }
  const payload = env.payload as SyncResponsePayload;
  return {
    operations: payload.operations.map((raw) => unmarshalOperation(JSON.stringify(raw))),
    serverSequence: payload.serverSequence,
    hasMore: payload.hasMore,
  };
}

/** Extracts the acknowledgement payload from an acknowledgement envelope. */
export function decodeAcknowledgement(env: Envelope): AcknowledgementPayload {
  if (env.type !== "acknowledgement") {
    throw new Error(`decodeAcknowledgement: envelope type is "${env.type}", want "acknowledgement"`);
  }
  return env.payload as AcknowledgementPayload;
}

/** Builds a cursor_update: the cursor sits after elementId (null = start of document). */
export function buildCursorUpdate(documentId: string, clientId: string, elementId: ElementID | null): Envelope {
  const anchor = elementId ?? RootID;
  const payload: CursorUpdatePayload = {
    afterElementIdClient: anchor.clientId,
    afterElementIdCounter: anchor.counter,
  };
  return { type: "cursor_update", protocolVersion: CURRENT_PROTOCOL_VERSION, documentId, clientId, payload };
}

/**
 * Reads a cursor_update's anchor: null for the start of the document, an
 * ElementID otherwise. Returns undefined for a malformed payload, which
 * the caller ignores: presence is best-effort and must never throw.
 */
export function decodeCursorUpdate(env: Envelope): ElementID | null | undefined {
  const p = env.payload as Partial<CursorUpdatePayload> | null | undefined;
  const client = p?.afterElementIdClient;
  const counter = p?.afterElementIdCounter;
  if (!Number.isSafeInteger(client) || !Number.isSafeInteger(counter) || client! < 0 || counter! < 0) return undefined;
  const id = { clientId: client!, counter: counter! };
  if (isRoot(id)) return null;
  if (id.clientId === 0 || id.counter === 0) return undefined; // half-zero is neither root nor an element
  return id;
}

/** Reads a presence_update's status, or undefined if malformed. */
export function decodePresenceUpdate(env: Envelope): PresenceStatus | undefined {
  const status = (env.payload as Partial<PresenceUpdatePayload> | null | undefined)?.status;
  return status === "joined" || status === "left" ? status : undefined;
}
