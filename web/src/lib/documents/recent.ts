"use client";

/**
 * There is no server-side "list documents" endpoint yet (that's a
 * REST API concern for a later phase -- see Section 13 of the project
 * brief). For now, the document list page tracks recently opened
 * documents client-side, in localStorage. A document's real identity
 * is always its id (used as both the URL segment and the CRDT
 * documentId); the "title" stored here is a purely local label for the
 * person's own reference, never sent to or read from the server.
 */

const STORAGE_KEY = "sync-engine:recent-documents";
const MAX_RECENT = 20;

export interface RecentDocument {
  id: string;
  title: string;
  openedAt: number;
}

export function getRecentDocuments(): RecentDocument[] {
  if (typeof window === "undefined") return [];
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw) as RecentDocument[];
    return [...parsed].sort((a, b) => b.openedAt - a.openedAt);
  } catch {
    return [];
  }
}

export function recordDocumentOpened(id: string, title: string): void {
  if (typeof window === "undefined") return;
  const existing = getRecentDocuments().filter((d) => d.id !== id);
  const updated: RecentDocument[] = [{ id, title, openedAt: Date.now() }, ...existing].slice(0, MAX_RECENT);
  window.localStorage.setItem(STORAGE_KEY, JSON.stringify(updated));
}

export function generateDocumentId(): string {
  return crypto.randomUUID();
}
