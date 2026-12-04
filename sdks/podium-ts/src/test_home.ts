// Test-only setup that vitest.config.ts runs before every test file: HOME,
// USERPROFILE, and the working directory of the test process are temporary
// directories, so no test reads the developer's ~/.podium/sync.yaml, either
// as the home file or through the workspace walk from a checkout under the
// home, as the Python suite's autouse fixture does. isolateVerification in
// test_support.ts narrows each test to fresh directories of its own.

import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { afterAll } from "vitest";

const home = mkdtempSync(join(tmpdir(), "podium-ts-home-"));
const cwd = mkdtempSync(join(tmpdir(), "podium-ts-cwd-"));
const previous = { home: process.env.HOME, userprofile: process.env.USERPROFILE, cwd: process.cwd() };

process.env.HOME = home;
process.env.USERPROFILE = home;
process.chdir(cwd);

afterAll(() => {
  process.chdir(previous.cwd);
  restore("HOME", previous.home);
  restore("USERPROFILE", previous.userprofile);
  rmSync(home, { recursive: true, force: true });
  rmSync(cwd, { recursive: true, force: true });
});

function restore(name: string, value: string | undefined): void {
  if (value === undefined) delete process.env[name];
  else process.env[name] = value;
}
