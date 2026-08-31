import { Operation } from "@/lib/crdt/operation";
import { marshalOperation, unmarshalOperation } from "@/lib/crdt/serialization";
import {
  AcknowledgementPayload,
  CURRENT_PROTOCOL_VERSION,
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
