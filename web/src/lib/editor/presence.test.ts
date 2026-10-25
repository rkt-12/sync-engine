import { describe, expect, it } from "vitest";
import { peerColor, peerLabel, splitAtCursors } from "./presence";

describe("peerColor / peerLabel", () => {
  it("gives the same id the same colour every time, and a colour from the palette", () => {
    expect(peerColor("48213")).toBe(peerColor("48213"));
    expect(peerColor("48213")).toMatch(/^#[0-9a-f]{6}$/);
  });

  it("uses more than one colour across ids", () => {
    const colours = new Set(Array.from({ length: 40 }, (_, i) => peerColor(String(1000 + i))));
    expect(colours.size).toBeGreaterThan(3);
  });

  it("labels with the last four characters", () => {
    expect(peerLabel("1234567")).toBe("#4567");
    expect(peerLabel("42")).toBe("#42");
  });
});

describe("splitAtCursors", () => {
  const text = "hello";

  it("returns the text whole when nobody has a cursor", () => {
    expect(splitAtCursors(text, [])).toEqual([{ kind: "text", text }]);
    expect(splitAtCursors(text, [{ clientId: "a", cursorOffset: null }])).toEqual([{ kind: "text", text }]);
  });

  it("puts a caret at the cursor offset", () => {
    expect(splitAtCursors(text, [{ clientId: "a", cursorOffset: 2 }])).toEqual([
      { kind: "text", text: "he" },
      { kind: "caret", clientId: "a" },
      { kind: "text", text: "llo" },
    ]);
  });

  it("handles the start and the end of the text", () => {
    const parts = splitAtCursors(text, [
      { clientId: "a", cursorOffset: 0 },
      { clientId: "b", cursorOffset: 5 },
    ]);
    expect(parts).toEqual([
      { kind: "caret", clientId: "a" },
      { kind: "text", text: "hello" },
      { kind: "caret", clientId: "b" },
    ]);
  });

  it("orders several carets, and stacks ones at the same offset by id", () => {
    const parts = splitAtCursors(text, [
      { clientId: "z", cursorOffset: 3 },
      { clientId: "a", cursorOffset: 1 },
      { clientId: "m", cursorOffset: 3 },
    ]);
    expect(parts.map((p) => (p.kind === "caret" ? `^${p.clientId}` : p.text))).toEqual(["h", "^a", "el", "^m", "^z", "lo"]);
  });

  it("clamps an offset beyond the text, and always reproduces the text", () => {
    const parts = splitAtCursors(text, [{ clientId: "a", cursorOffset: 99 }]);
    expect(parts).toEqual([{ kind: "text", text: "hello" }, { kind: "caret", clientId: "a" }]);
    const rebuilt = parts.map((p) => (p.kind === "text" ? p.text : "")).join("");
    expect(rebuilt).toBe(text);
  });
});
