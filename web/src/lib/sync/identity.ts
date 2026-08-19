/**
 * Stable per-tab replica identity (Phase 7, part 1).
 *
 * The CRDT client id must survive a page reload: operations created
 * before the reload keep their (clientId, counter) ids, so the reloaded
 * replica must keep minting counters above them or it would reuse an id
 * (Invariants 1 and 12). It is stored in sessionStorage, not
 * localStorage, because two tabs sharing one id would share counters
 * and collide, and the server would treat them as one connection.
 *
 * shortcut: sessionStorage is copied into a duplicated tab, so a
 * duplicated tab shares the id until reload; upgrade to a Web Locks
 * claimed id slot if that matters.
 */

const CLIENT_ID_KEY = "sync-engine:clientId";
const clockKey = (documentId: string) => `sync-engine:clock:${documentId}`;

function storage(): Storage | null {
  try {
    return typeof sessionStorage === "undefined" ? null : sessionStorage;
  } catch {
    return null; // access can throw when storage is blocked
  }
}

function randomClientId(): number {
  // Random 31-bit positive integer, as before: ample collision
  // resistance for a demo; production would use a server-assigned id.
  const arr = new Uint32Array(1);
  crypto.getRandomValues(arr);
  return arr[0] % 0x7fffffff || 1;
}

/** Returns this tab's CRDT client id, creating and storing it on first use. */
export function getOrCreateClientId(): number {
  const store = storage();
  const saved = Number(store?.getItem(CLIENT_ID_KEY));
  if (Number.isInteger(saved) && saved > 0) return saved;
  const id = randomClientId();
  store?.setItem(CLIENT_ID_KEY, String(id));
  return id;
}

/** Highest counter this replica has issued for the document, or 0. */
export function loadClockHighWater(documentId: string): number {
  const saved = Number(storage()?.getItem(clockKey(documentId)));
  return Number.isInteger(saved) && saved > 0 ? saved : 0;
}

export function saveClockHighWater(documentId: string, counter: number): void {
  storage()?.setItem(clockKey(documentId), String(counter));
}
