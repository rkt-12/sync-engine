import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getOrCreateClientId, loadClockHighWater, saveClockHighWater } from "./identity";

function fakeStorage(): Storage {
  const m = new Map<string, string>();
  return {
    getItem: (k: string) => m.get(k) ?? null,
    setItem: (k: string, v: string) => void m.set(k, v),
  } as Storage;
}

describe("replica identity", () => {
  beforeEach(() => vi.stubGlobal("sessionStorage", fakeStorage()));
  afterEach(() => vi.unstubAllGlobals());

  it("returns the same client id on every call (survives reload)", () => {
    expect(getOrCreateClientId()).toBe(getOrCreateClientId());
  });

  it("round-trips the clock high-water mark per document", () => {
    saveClockHighWater("a", 42);
    expect(loadClockHighWater("a")).toBe(42);
    expect(loadClockHighWater("b")).toBe(0);
  });
});

describe("identity without storage", () => {
  it("still yields a positive id and a zero clock", () => {
    expect(getOrCreateClientId()).toBeGreaterThan(0);
    expect(loadClockHighWater("a")).toBe(0);
  });
});
