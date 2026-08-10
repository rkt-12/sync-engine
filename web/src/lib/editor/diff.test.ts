import { describe, expect, it } from "vitest";
import { diffText } from "./diff";

describe("diffText", () => {
  it("detects a single character appended", () => {
    expect(diffText("hello", "hellox")).toEqual({ prefixLen: 5, deleteCount: 0, inserted: "x" });
  });

  it("detects a single character inserted in the middle", () => {
    expect(diffText("helo", "hello")).toEqual({ prefixLen: 3, deleteCount: 0, inserted: "l" });
  });

  it("detects a single character deleted", () => {
    expect(diffText("hello", "hell")).toEqual({ prefixLen: 4, deleteCount: 1, inserted: "" });
  });

  it("detects a middle deletion", () => {
    expect(diffText("hello", "hlo")).toEqual({ prefixLen: 1, deleteCount: 2, inserted: "" });
  });

  it("detects a full replacement of the middle (paste over selection)", () => {
    expect(diffText("hello world", "hello there world")).toEqual({
      prefixLen: 6,
      deleteCount: 0,
      inserted: "there ",
    });
  });

  it("returns a no-op diff for identical strings", () => {
    expect(diffText("same", "same")).toEqual({ prefixLen: 4, deleteCount: 0, inserted: "" });
  });

  it("handles clearing the entire field", () => {
    expect(diffText("hello", "")).toEqual({ prefixLen: 0, deleteCount: 5, inserted: "" });
  });

  it("handles typing into an empty field", () => {
    expect(diffText("", "hi")).toEqual({ prefixLen: 0, deleteCount: 0, inserted: "hi" });
  });

  it("handles a complete replacement with no shared characters", () => {
    expect(diffText("abc", "xyz")).toEqual({ prefixLen: 0, deleteCount: 3, inserted: "xyz" });
  });
});
