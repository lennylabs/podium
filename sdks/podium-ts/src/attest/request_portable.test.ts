import { describe, expect, it } from "vitest";
import { isPortableName } from "./request.js";

// Spec: §4.2 — a portable name excludes a Windows device name followed by
// spaces and "." or ":", and an 8.3 short name; both checks trim a trailing
// run in linear time, so a long run of spaces or digits that does not reach
// the end of a segment cannot stall the check.
describe("isPortableName", () => {
  it("refuses device names with trailing spaces before an extension", () => {
    expect(isPortableName("CON")).toBe(false);
    expect(isPortableName("con   .txt")).toBe(false);
    expect(isPortableName("LPT1  :x")).toBe(false);
    expect(isPortableName("CONSOLE")).toBe(true);
    expect(isPortableName("CON x")).toBe(true);
  });

  it("refuses 8.3 short names and accepts near misses", () => {
    expect(isPortableName("PROGRA~1")).toBe(false);
    expect(isPortableName("ab~12.txt")).toBe(false);
    expect(isPortableName("ab~.txt")).toBe(true);
    expect(isPortableName("abc~1x")).toBe(true);
    expect(isPortableName("abcdefgh~1")).toBe(true);
  });

  it("decides a long run of spaces or zeros in linear time", () => {
    for (const seg of [" ".repeat(200_000) + "x", "a~" + "0".repeat(200_000) + "x", "0".repeat(200_000) + ".x"]) {
      const start = performance.now();
      isPortableName(seg);
      expect(performance.now() - start).toBeLessThan(1000);
    }
  });
});
