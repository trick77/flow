import { chat } from "./locales/en/chat";
import { common } from "./locales/en/common";
import { composer } from "./locales/en/composer";
import { course } from "./locales/en/course";
import { deploy } from "./locales/en/deploy";
import { egress } from "./locales/en/egress";
import { errors } from "./locales/en/errors";
import { factory } from "./locales/en/factory";
import { notify } from "./locales/en/notify";
import { panel } from "./locales/en/panel";
import { preview } from "./locales/en/preview";
import { schedules } from "./locales/en/schedules";
import { shell } from "./locales/en/shell";
import { sidebar } from "./locales/en/sidebar";
import { signals } from "./locales/en/signals";
import { spec } from "./locales/en/spec";
import { terminal } from "./locales/en/terminal";
import { timeline } from "./locales/en/timeline";
import { usage } from "./locales/en/usage";
import { spaced } from "./middot";

// The namespaces the app starts with: those a module outside the lazy pages'
// chunks uses. One only lazy pages use is registered by its module in ./lazy.
export const startResources = {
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
      notify,
      panel,
      preview,
      schedules,
      shell,
      signals,
      spec,
      terminal,
      timeline,
      usage,
    }),
    sidebar,
  },
} as const;

export const defaultNS = "common";
