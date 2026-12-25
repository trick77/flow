import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

const stubsLocation = [
  "src/lazyPage.test.tsx",
  "src/notify/useStaleBuild.test.tsx",
  "src/shell/ErrorBoundary.test.tsx",
];

export default defineConfig({
  plugins: [react(), tailwindcss()],
  server: { proxy: { "/api": "http://127.0.0.1:8080" } },
  build: {
    outDir: "../backend/web/dist",
    // ship empties the dir but for its .gitkeep before the build; vite's own
    // emptying would take the .gitkeep with it.
    emptyOutDir: false,
    // One stylesheet for all chunks: split, a page's CSS would load with its
    // chunk and the cascade depend on which pages were visited before.
    cssCodeSplit: false,
  },
  test: {
    environment: "jsdom",
    // vmForks loads jsdom once per worker instead of once per file, each file
    // still gets a fresh window: under half the CPU time. Not vmThreads: TZ
    // below does not reach a thread. A VM's window refuses a stubbed location,
    // the files that need one run in the plain pool.
    projects: [
      {
        test: {
          name: "vm",
          pool: "vmForks",
          include: ["src/**/*.test.{ts,tsx}"],
          exclude: stubsLocation,
        },
      },
      { test: { name: "forks", pool: "forks", include: stubsLocation } },
    ],
    globals: true,
    setupFiles: ["./src/test/setup.ts"],
    // Above Testing Library's asyncUtilTimeout (src/test/setup.ts): a wait
    // that runs out fails with its own message, not as a test timeout. Both
    // are hang guards for a loaded gate machine, not performance limits.
    testTimeout: 60_000,
    hookTimeout: 60_000,
    // Tests assert local times; CI runs in UTC.
    env: { TZ: "Europe/Zurich" },
    coverage: {
      provider: "v8",
      // lcov is what ship check reads (the UI floor and the patch gate; its
      // ui.test passes the reporters itself); text-summary is for humans.
      reporter: ["text-summary", "lcov"],
      reportsDirectory: "../coverage/ui",
      include: ["src/**/*.{ts,tsx}"],
      exclude: [
        "src/**/*.test.{ts,tsx}",
        "src/**/*.d.ts",
        "src/main.tsx",
        "src/test/**",
      ],
    },
  },
});
