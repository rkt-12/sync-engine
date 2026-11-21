import { ElementID, InsertOperation, DeleteOperation, Operation, OperationID } from "./operation";
import { Identifier, RootID, isGreater, isRoot } from "./identifier";

// TypeScript counterpart to internal/crdt/document.go.

interface ElementNode {
  readonly id: ElementID;
  readonly parent: ElementID;
  readonly value: string;
  deleted: boolean;
}

function keyOf(id: Identifier): string {
  return `${id.clientId}:${id.counter}`;
}

export class Document {
  private readonly id: string;
  private readonly elements = new Map<string, ElementNode>();
  // parent -> direct children, kept sorted ASCENDING by identifier; document
  // order is the reverse (RGA puts the newest sibling first). Mirrors the Go
  // implementation: a new element almost always has the highest identifier,
  // so ascending order makes the common insert an append instead of a shift.
  private readonly children = new Map<string, ElementID[]>();
  private readonly appliedOps = new Set<string>();
  private readonly pendingTombstones = new Set<string>();

  constructor(documentId: string) {
    this.id = documentId;
  }

  get documentId(): string {
    return this.id;
  }

  hasOperation(id: OperationID): boolean {
    return this.appliedOps.has(keyOf(id));
  }

  insert(op: InsertOperation): void {
    if (op.documentId !== this.id) {
      throw new Error(
        `crdt: operation is for document "${op.documentId}", this document is "${this.id}"`,
      );
    }
    if (this.hasOperation(op.operationId)) {
      return;
    }

    const elementKey = keyOf(op.elementId);
    if (this.elements.has(elementKey)) {
      throw new Error(`crdt: element already exists: ${elementKey}`);
    }
    if (!isRoot(op.parentElementId) && !this.elements.has(keyOf(op.parentElementId))) {
      throw new Error(`crdt: parent element not found: ${keyOf(op.parentElementId)}`);
    }

    const node: ElementNode = {
      id: op.elementId,
      parent: op.parentElementId,
      value: op.value,
      deleted: false,
    };
    this.elements.set(elementKey, node);
    this.insertSorted(op.parentElementId, op.elementId);

    if (this.pendingTombstones.has(elementKey)) {
      node.deleted = true;
      this.pendingTombstones.delete(elementKey);
    }

    this.appliedOps.add(keyOf(op.operationId));
  }

  delete(op: DeleteOperation): void {
    if (op.documentId !== this.id) {
      throw new Error(
        `crdt: operation is for document "${op.documentId}", this document is "${this.id}"`,
      );
    }
    if (this.hasOperation(op.operationId)) {
      return;
    }

    const targetKey = keyOf(op.targetElementId);
    const existing = this.elements.get(targetKey);
    if (existing) {
      existing.deleted = true;
    } else {
      this.pendingTombstones.add(targetKey);
    }

    this.appliedOps.add(keyOf(op.operationId));
  }

  apply(op: Operation): void {
    if (op.kind === "insert") {
      this.insert(op);
    } else {
      this.delete(op);
    }
  }

  applyBatch(ops: readonly Operation[]): void {
    for (let i = 0; i < ops.length; i++) {
      try {
        this.apply(ops[i]);
      } catch (err) {
        throw new Error(
          `applying operation ${i + 1} of ${ops.length}: ${(err as Error).message}`,
        );
      }
    }
  }

  materialize(): string {
    let out = "";
    this.walk(keyOf(RootID), (_id, el) => {
      if (!el.deleted) {
        out += el.value;
      }
    });
    return out;
  }

  visibleSequence(): ElementID[] {
    const out: ElementID[] = [];
    this.walk(keyOf(RootID), (id, el) => {
      if (!el.deleted) {
        out.push(id);
      }
    });
    return out;
  }

  /**
   * Returns how many visible characters come at or before the element, in
   * document order: the text offset of a cursor "after" that element. The
   * root (null) is offset 0. A deleted element still has a place in the
   * tree, so a cursor anchored to it resolves to where the text was
   * removed. Returns null when the element is not known to this replica
   * yet (its insert has not arrived).
   */
  visibleOffsetAfter(elementId: ElementID | null): number | null {
    if (elementId === null || isRoot(elementId)) return 0;
    const targetKey = keyOf(elementId);
    if (!this.elements.has(targetKey)) return null;

    let count = 0;
    let found = false;
    // walk has no early exit, so ignore everything after the target.
    this.walk(keyOf(RootID), (id, el) => {
      if (found) return;
      if (!el.deleted) count++;
      if (keyOf(id) === targetKey) found = true;
    });
    return count;
  }

  /**
   * Depth-first traversal in document order (children newest first), calling
   * visit for every element under parentKey.
   *
   * Iterative on purpose. A single author typing or pasting a long run makes
   * a chain: every element is the child of the previous one, so the tree is
   * as deep as the run is long. A recursive walk overflowed the JavaScript
   * stack at about 10,000 characters and made materialize() throw.
   */
  private walk(parentKey: string, visit: (id: ElementID, el: ElementNode) => void): void {
    const root = this.children.get(parentKey);
    if (!root) {
      return;
    }
    // Each frame is a sibling list and the index of the next sibling to visit (counting down: newest first).
    const stack: { siblings: ElementID[]; next: number }[] = [{ siblings: root, next: root.length - 1 }];
    while (stack.length > 0) {
      const frame = stack[stack.length - 1];
      if (frame.next < 0) {
        stack.pop();
        continue;
      }
      const childId = frame.siblings[frame.next--];
      const childKey = keyOf(childId);
      const el = this.elements.get(childKey);
      if (!el) {
        throw new Error(`crdt: internal invariant violated: child ${childKey} has no element entry`);
      }
      visit(childId, el);
      const grandchildren = this.children.get(childKey);
      if (grandchildren && grandchildren.length > 0) {
        stack.push({ siblings: grandchildren, next: grandchildren.length - 1 });
      }
    }
  }

  private insertSorted(parentId: ElementID, childId: ElementID): void {
    const parentKey = keyOf(parentId);
    const siblings = this.children.get(parentKey) ?? [];

    // First sibling greater than childId, by binary search.
    let lo = 0;
    let hi = siblings.length;
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      if (isGreater(siblings[mid], childId)) hi = mid;
      else lo = mid + 1;
    }
    siblings.splice(lo, 0, childId);
    this.children.set(parentKey, siblings);
  }
}