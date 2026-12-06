// vitest setupFiles entry (vite.config.ts `test.setupFiles`): jest-dom's matchers on vitest's `expect`.
// Testing Library's cleanup runs by itself between tests (test.globals).
import "@testing-library/jest-dom/vitest";
import { configure } from "@testing-library/react";

// The i18n singleton for every test, as main.tsx loads it before any component
// renders: without it useTranslation renders raw keys.
import "../i18n";

// The gate runs the suites side by side on a loaded machine: findBy* and
// waitFor wait 5 s there, not Testing Library's 1 s (test.testTimeout is 15 s).
configure({ asyncUtilTimeout: 5000 });

// The app writes its view into the address: each test starts on "/".
afterEach(() => {
  window.history.replaceState(null, "", "/");
  window.sessionStorage.clear();
});
