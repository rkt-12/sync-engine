export interface TextDiff {
  /** Length of the common prefix shared by oldText and newText. */
  prefixLen: number;
  /** Number of characters to delete immediately after the prefix. */
  deleteCount: number;
  /** Text to insert in their place. */
  inserted: string;
}

/**
 * Computes the minimal edit between oldText and newText: a common
 * prefix length, how many characters after it were removed, and what
 * was inserted in their place.
 *
 * This exists because a browser <textarea>'s onChange only reports the
 * resulting full string, not what specifically changed -- diffing
 * against the previous value lets a single keystroke become a single
 * CRDT operation (rather than, say, always deleting and re-inserting
 * the entire field), and lets a paste or cut become a small number of
 * operations proportional to the actual edit size, not the field's
 * total length.
 *
 * This is a simple prefix/suffix diff, not a general minimal-edit-
 * distance algorithm -- sufficient for real typing and paste/cut
 * patterns, and deliberately not more sophisticated than that: see
 * docs/architecture.md and the project brief's Section 15 ("do not
 * spend excessive time on UI design").
 */
export function diffText(oldText: string, newText: string): TextDiff {
  let prefixLen = 0;
  const maxPrefix = Math.min(oldText.length, newText.length);
  while (prefixLen < maxPrefix && oldText[prefixLen] === newText[prefixLen]) {
    prefixLen++;
  }

  let oldEnd = oldText.length;
  let newEnd = newText.length;
  while (oldEnd > prefixLen && newEnd > prefixLen && oldText[oldEnd - 1] === newText[newEnd - 1]) {
    oldEnd--;
    newEnd--;
  }

  return {
    prefixLen,
    deleteCount: oldEnd - prefixLen,
    inserted: newText.slice(prefixLen, newEnd),
  };
}
