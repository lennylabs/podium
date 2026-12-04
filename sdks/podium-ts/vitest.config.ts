// The suite's setup file gives every test file a temporary HOME and working
// directory; see src/test_home.ts.
import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    setupFiles: ["./src/test_home.ts"],
  },
});
