"use client";

import { use, useEffect, useRef } from "react";
import { useSearchParams } from "next/navigation";
import styles from "./page.module.css";
import { useSyncedDocument } from "@/hooks/useSyncedDocument";
import { diffText } from "@/lib/editor/diff";
import { recordDocumentOpened } from "@/lib/documents/recent";

const STATUS_LABEL: Record<string, string> = {
  idle: "Offline",
  connecting: "Connecting…",
  syncing: "Syncing…",
  flushing: "Sending edits…",
  live: "Live",
  backoff: "Disconnected — retrying",
};

export default function DocumentEditorPage({ params }: { params: Promise<{ id: string }> }) {
  const { id: documentId } = use(params);
  const searchParams = useSearchParams();
  const title = searchParams.get("title") ?? "Untitled";

  const sync = useSyncedDocument(documentId);
  const textareaRef = useRef<HTMLTextAreaElement>(null);

  useEffect(() => {
    recordDocumentOpened(documentId, title);
  }, [documentId, title]);

  function handleChange(e: React.ChangeEvent<HTMLTextAreaElement>) {
    const newText = e.target.value;
    const { prefixLen, deleteCount, inserted } = diffText(sync.text, newText);
    for (let i = 0; i < deleteCount; i++) {
      sync.deleteAt(prefixLen);
    }
    for (let i = 0; i < inserted.length; i++) {
      sync.insertAt(prefixLen + i, inserted[i]);
    }
  }

  return (
    <main className={styles.main}>
      <header className={styles.header}>
        <div>
          <div className={styles.docTitle}>{title}</div>
          <div className={styles.docId}>{documentId}</div>
        </div>
        <StatusBadge status={sync.connectionStatus} />
      </header>

      <textarea
        ref={textareaRef}
        className={styles.editor}
        value={sync.text}
        onChange={handleChange}
        spellCheck={false}
        placeholder="Start typing â€” open this document in another tab to see it sync live."
      />

      <section className={styles.debugPanel}>
        <DebugStat label="Client ID" value={sync.clientId} mono />
        <DebugStat label="Characters" value={String(sync.operationCount)} />
        <DebugStat label="Pending operations" value={String(sync.pendingOperationCount)} />
        <DebugStat label="Last acked sequence" value={String(sync.lastAcknowledgedServerSequence)} />
        <DebugStat label="Reconnect attempts" value={String(sync.reconnectAttempts)} />
      </section>
    </main>
  );
}

function StatusBadge({ status }: { status: string }) {
  return (
    <div className={`${styles.statusBadge} ${styles[`status-${status}`] ?? ""}`}>
      <span className={styles.statusDot} />
      {STATUS_LABEL[status] ?? status}
    </div>
  );
}

function DebugStat({ label, value, mono }: { label: string; value: string; mono?: boolean }) {
  return (
    <div className={styles.debugStat}>
      <div className={styles.debugLabel}>{label}</div>
      <div className={mono ? styles.debugValueMono : styles.debugValue}>{value || "â€”"}</div>
    </div>
  );
}
