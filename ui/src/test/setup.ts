// vitest setupFiles entry (vite.config.ts `test.setupFiles`): jest-dom's matchers on vitest's `expect`.
// Testing Library's cleanup runs by itself between tests (test.globals).
import "@testing-library/jest-dom/vitest";
import { configure } from "@testing-library/react";

// The i18n singleton for every test, as main.tsx loads it before any component
// renders: without it useTranslation renders raw keys.
import "../i18n";
// The lazy pages' namespaces, which their pages register in the app: a test
// may render a part without its page.
import "../i18n/lazy/logs";
import "../i18n/lazy/mcp";
import "../i18n/lazy/notifications";
import "../i18n/lazy/projects";
import "../i18n/lazy/settings";
import "../i18n/lazy/system";
import { clearReads } from "../shell/lastRead";
import { clearTalks } from "../shell/talks";

// The gate runs the suites side by side on a loaded machine: findBy* and
// waitFor are hang guards there, not performance limits. A wait that passes
// returns as soon as its condition holds; only a real hang runs the 30 s out
// (test.testTimeout is 60 s).
configure({ asyncUtilTimeout: 30_000 });

// The app writes its view into the address: each test starts on "/", and
// without the answers and the pages the last one's views kept.
afterEach(() => {
  clearReads();
  clearTalks();
  window.history.replaceState(null, "", "/");
  window.sessionStorage.clear();
});
