"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { SyncClient, SyncClientSnapshot } from "@/lib/sync/client";
import { getSyncServerWsUrl } from "@/lib/sync/config";

export interface UseSyncedDocumentResult extends SyncClientSnapshot {
  /** Insert a single character at a visible-text offset (0-based). */
  insertAt: (offset: number, value: string) => void;
  /** Delete the character at a visible-text offset (0-based). */
  deleteAt: (offset: number) => void;
  /** Report the editor's selection (start == end for a caret), for peers and for keeping the caret in place. */
  setSelection: (start: number, end: number) => void;
}

const initialSnapshot = (documentId: string): SyncClientSnapshot => ({
  text: "",
  connectionStatus: "idle",
  clientId: "",
  documentId,
  pendingOperationCount: 0,
  lastAcknowledgedServerSequence: 0,
  operationCount: 0,
  reconnectAttempts: 0,
  peers: [],
  localSelection: null,
});

/**
 * Owns a SyncClient for the lifetime of the component using this hook:
 * connects on mount, disconnects on unmount, and re-renders whenever
 * the client's snapshot changes (local edits, remote operations,
 * connection status changes).
 */
export function useSyncedDocument(documentId: string): UseSyncedDocumentResult {
  const clientRef = useRef<SyncClient | null>(null);
  const [snapshot, setSnapshot] = useState<SyncClientSnapshot>(() => initialSnapshot(documentId));

  useEffect(() => {
    const client = new SyncClient(documentId, getSyncServerWsUrl());
    clientRef.current = client;
    const unsubscribe = client.subscribe(setSnapshot);
    client.connect();

    return () => {
      unsubscribe();
      client.close();
      clientRef.current = null;
    };
  }, [documentId]);

  const insertAt = useCallback((offset: number, value: string) => {
    const client = clientRef.current;
    if (!client) return;
    client.insertAfter(client.elementIdBeforeOffset(offset), value);
  }, []);

  const deleteAt = useCallback((offset: number) => {
    const client = clientRef.current;
    if (!client) return;
    const targetId = client.elementIdAtOffset(offset);
    if (targetId) client.deleteElement(targetId);
  }, []);

  const setSelection = useCallback((start: number, end: number) => {
    clientRef.current?.setSelection(start, end);
  }, []);

  return { ...snapshot, insertAt, deleteAt, setSelection };
}
