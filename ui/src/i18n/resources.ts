import { chat } from "./locales/en/chat";
import { common } from "./locales/en/common";
import { composer } from "./locales/en/composer";
import { course } from "./locales/en/course";
import { deploy } from "./locales/en/deploy";
import { egress } from "./locales/en/egress";
import { errors } from "./locales/en/errors";
import { factory } from "./locales/en/factory";
import { logs } from "./locales/en/logs";
import { mcp } from "./locales/en/mcp";
import { notifications } from "./locales/en/notifications";
import { notify } from "./locales/en/notify";
import { panel } from "./locales/en/panel";
import { preview } from "./locales/en/preview";
import { projects } from "./locales/en/projects";
import { schedules } from "./locales/en/schedules";
import { settings } from "./locales/en/settings";
import { shell } from "./locales/en/shell";
import { sidebar } from "./locales/en/sidebar";
import { signals } from "./locales/en/signals";
import { system } from "./locales/en/system";
import { terminal } from "./locales/en/terminal";
import { timeline } from "./locales/en/timeline";
import { usage } from "./locales/en/usage";
import { spec } from "./locales/en/spec";
import { spaced } from "./middot";

// One namespace per UI area (docs/ownership.md): an area edits only its own
// file under locales/en. This index is the coordinator's: a new area gets its
// file and an entry here in one change.
export const resources = {
  en: {
    ...spaced({
      chat,
      common,
      composer,
      course,
      deploy,
      egress,
      errors,
      factory,
      logs,
      mcp,
      notifications,
      notify,
      panel,
      preview,
      projects,
      schedules,
      settings,
      shell,
      signals,
      spec,
      system,
      terminal,
      timeline,
      usage,
    }),
    sidebar,
  },
} as const;

export const namespaces = [
  "chat",
  "common",
  "composer",
  "course",
  "deploy",
  "egress",
  "errors",
  "factory",
  "logs",
  "mcp",
  "notifications",
  "notify",
  "panel",
  "preview",
  "projects",
  "schedules",
  "settings",
  "shell",
  "sidebar",
  "signals",
  "spec",
  "system",
  "terminal",
  "timeline",
  "usage",
] as const;

export const defaultNS = "common";
