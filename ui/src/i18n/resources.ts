import { logs } from "./locales/en/logs";
import { mcp } from "./locales/en/mcp";
import { notifications } from "./locales/en/notifications";
import { projects } from "./locales/en/projects";
import { settings } from "./locales/en/settings";
import { system } from "./locales/en/system";
import { spaced } from "./middot";
import { startResources } from "./start";

// Every namespace, for the types of t()'s keys and for the tests. App code
// imports only its type: a runtime import would pull the lazy pages' texts
// into the start.
// One namespace per UI area (docs/ownership.md): an area edits only its own
// file under locales/en. This index is the coordinator's: a new area gets its
// file and an entry in one change, in start.ts or, when only lazy pages use
// it, here with a module in ./lazy.
export const resources = {
  en: {
    ...startResources.en,
    ...spaced({ logs, mcp, notifications, projects, settings, system }),
  },
} as const;
