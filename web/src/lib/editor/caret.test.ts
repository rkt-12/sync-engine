import { describe, expect, it } from "vitest";
import { planCaretRestore } from "./caret";

const base = { text: "hello", expectedLocalText: null, focused: true, selection: { start: 2, end: 2 } };

describe("planCaretRestore", () => {
  it("restores the synced selection after a remote edit", () => {
    expect(planCaretRestore(base)).toEqual({ start: 2, end: 2 });
  });

  it("restores a range, not just a caret", () => {
    expect(planCaretRestore({ ...base, selection: { start: 1, end: 4 } })).toEqual({ start: 1, end: 4 });
  });

  it("leaves the caret to the browser after the user's own keystroke", () => {
    expect(planCaretRestore({ ...base, expectedLocalText: "hello" })).toBeNull();
  });

  it("does nothing when the editor is not focused or no selection is known", () => {
    expect(planCaretRestore({ ...base, focused: false })).toBeNull();
    expect(planCaretRestore({ ...base, selection: null })).toBeNull();
  });

  it("clamps into the text when a remote deletion shortened it", () => {
    expect(planCaretRestore({ ...base, text: "he", selection: { start: 4, end: 9 } })).toEqual({ start: 2, end: 2 });
  });
});
