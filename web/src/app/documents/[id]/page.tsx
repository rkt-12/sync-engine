"use client";

import { use, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useSearchParams } from "next/navigation";
import styles from "./page.module.css";
import { useSyncedDocument } from "@/hooks/useSyncedDocument";
import { diffText } from "@/lib/editor/diff";
import { planCaretRestore } from "@/lib/editor/caret";
import { peerColor, peerLabel, splitAtCursors } from "@/lib/editor/presence";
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
  const [scrollTop, setScrollTop] = useState(0);

  // The text the user's own last keystroke produced. An update that equals it
  // is local, and the browser has already placed the caret correctly.
  const expectedLocalText = useRef<string | null>(null);

  useEffect(() => {
    recordDocumentOpened(documentId, title);
  }, [documentId, title]);

  // A remote edit makes React rewrite the textarea, which sends the caret to
  // the end; put it back where the sync client says it belongs.
  useLayoutEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    const restore = planCaretRestore({
      text: sync.text,
      expectedLocalText: expectedLocalText.current,
      focused: document.activeElement === el,
      selection: sync.localSelection,
    });
    // Skip when nothing would change, so setting the selection cannot echo back as a select event.
    if (restore && (el.selectionStart !== restore.start || el.selectionEnd !== restore.end)) {
      el.setSelectionRange(restore.start, restore.end);
    }
  }, [sync.text, sync.localSelection]);

  function reportSelection(el: HTMLTextAreaElement) {
    sync.setSelection(el.selectionStart, el.selectionEnd);
  }

  function handleChange(e: React.ChangeEvent<HTMLTextAreaElement>) {
    const newText = e.target.value;
    expectedLocalText.current = newText;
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

      <section className={styles.presence} aria-label="People in this document">
        <PresenceChip clientId={sync.clientId} label="You" />
        {sync.peers.map((peer) => (
          <PresenceChip
            key={peer.clientId}
            clientId={peer.clientId}
            label={peerLabel(peer.clientId)}
            detail={peer.cursorOffset === null ? undefined : `at ${peer.cursorOffset}`}
          />
        ))}
        {sync.peers.length === 0 && <span className={styles.presenceHint}>No one else is here.</span>}
      </section>

      <div className={styles.editorWrap}>
        <textarea
          ref={textareaRef}
          className={styles.editor}
          value={sync.text}
          onChange={handleChange}
          onSelect={(e) => reportSelection(e.currentTarget)}
          onScroll={(e) => setScrollTop(e.currentTarget.scrollTop)}
          spellCheck={false}
          placeholder="Start typing — open this document in another tab to see it sync live."
        />
        {/* Carets of other people, drawn over the text. It mirrors the textarea's
            font and wrapping, so a caret lands at its character. */}
        <div className={styles.caretLayer} aria-hidden="true">
          <div style={{ transform: `translateY(${-scrollTop}px)` }}>
            {splitAtCursors(sync.text, sync.peers).map((seg, i) =>
              seg.kind === "text" ? (
                <span key={i}>{seg.text}</span>
              ) : (
                <span key={i} className={styles.caret} style={{ borderLeftColor: peerColor(seg.clientId) }}>
                  <span className={styles.caretFlag} style={{ background: peerColor(seg.clientId) }}>
                    {peerLabel(seg.clientId)}
                  </span>
                </span>
              ),
            )}
          </div>
        </div>
      </div>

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

function PresenceChip({ clientId, label, detail }: { clientId: string; label: string; detail?: string }) {
  return (
    <span className={styles.presenceChip}>
      <span className={styles.presenceDot} style={{ background: peerColor(clientId) }} />
      {label}
      {detail && <span className={styles.presenceDetail}>{detail}</span>}
    </span>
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
      <div className={mono ? styles.debugValueMono : styles.debugValue}>{value || "—"}</div>
    </div>
  );
}
