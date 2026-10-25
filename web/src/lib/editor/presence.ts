/** Pure helpers for showing other people's presence in the editor. */

const PALETTE = ["#4fd1c5", "#f6ad55", "#b794f4", "#fc8181", "#63b3ed", "#68d391", "#f687b3", "#ecc94b"];

/** A stable colour for a client id, so a person keeps their colour across renders and tabs. */
export function peerColor(clientId: string): string {
  let hash = 0;
  for (let i = 0; i < clientId.length; i++) {
    hash = (hash * 31 + clientId.charCodeAt(i)) >>> 0;
  }
  return PALETTE[hash % PALETTE.length];
}

/** A short human label: the last four characters of the id. */
export function peerLabel(clientId: string): string {
  return `#${clientId.slice(-4)}`;
}

export type Segment = { kind: "text"; text: string } | { kind: "caret"; clientId: string };

/**
 * Splits text into pieces with a caret marker at each peer's cursor offset,
 * for drawing carets over the editor. Offsets are clamped into the text;
 * peers with an unknown cursor (null) are skipped; carets at the same
 * offset come out in clientId order so the drawing is stable.
 */
export function splitAtCursors(text: string, peers: { clientId: string; cursorOffset: number | null }[]): Segment[] {
  const placed = peers
    .filter((p): p is { clientId: string; cursorOffset: number } => p.cursorOffset !== null)
    .map((p) => ({ clientId: p.clientId, at: Math.max(0, Math.min(p.cursorOffset, text.length)) }))
    .sort((a, b) => a.at - b.at || a.clientId.localeCompare(b.clientId));

  const out: Segment[] = [];
  let pos = 0;
  for (const { clientId, at } of placed) {
    if (at > pos) {
      out.push({ kind: "text", text: text.slice(pos, at) });
      pos = at;
    }
    out.push({ kind: "caret", clientId });
  }
  if (pos < text.length) out.push({ kind: "text", text: text.slice(pos) });
  return out;
}
