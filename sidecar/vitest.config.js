import { defineConfig } from "vitest/config";

// Hang guards for a loaded gate machine, not performance limits: above the
// 30 s deadline of the tests' own waits, so a wait that runs out fails with
// its own message, not as a test timeout.
export default defineConfig({
  test: { testTimeout: 60_000, hookTimeout: 60_000 },
});
