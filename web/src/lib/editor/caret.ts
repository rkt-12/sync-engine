import type { LocalSelection } from "@/lib/sync/client";

/**
 * Decides whether, and where, to put the textarea's selection back after
 * React re-renders it (bug 8: the caret used to jump to the end whenever
 * a remote edit arrived).
 *
 * Returns null when nothing should be done:
 *  - the update was the user's own typing (text equals expectedLocalText),
 *    where the browser has already put the caret in the right place, or
 *  - the editor is not focused, or no selection has been reported yet.
 *
 * Otherwise the selection comes from the sync client, which anchors it to
 * CRDT elements and so keeps it correct across remote edits. It is
 * clamped to the text, in case a remote deletion shortened it.
 */
export function planCaretRestore(args: {
  text: string;
  expectedLocalText: string | null;
  focused: boolean;
  selection: LocalSelection | null;
}): LocalSelection | null {
  const { text, expectedLocalText, focused, selection } = args;
  if (!focused || selection === null || text === expectedLocalText) return null;
  const clamp = (n: number) => Math.max(0, Math.min(n, text.length));
  return { start: clamp(selection.start), end: clamp(selection.end) };
}
