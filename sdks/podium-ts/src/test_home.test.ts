// The suite setup in test_home.ts keeps the developer's home out of every
// test file, including the files that do not call isolateVerification.

import { realpathSync } from "node:fs";
import { homedir, tmpdir } from "node:os";
import { sep } from "node:path";

import { describe, expect, it } from "vitest";

describe("suite home isolation", () => {
  it("runs with a temporary HOME and working directory", () => {
    const tmp = realpathSync(tmpdir());
    const home = realpathSync(process.env.HOME ?? "");
    expect(home.startsWith(tmp + sep)).toBe(true);
    expect(realpathSync(homedir())).toBe(home);
    expect(realpathSync(process.cwd()).startsWith(tmp + sep)).toBe(true);
  });
});
