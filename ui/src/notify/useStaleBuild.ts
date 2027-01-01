import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import { onStreamOpened } from "../api";
import { clear, show } from "./store";

// SLOT is the notice's place in the stack.
const SLOT = "stale-build";

// ENTRY finds a page's entry script: the build's hashed bundle, or Vite's
// /src/main.tsx in development.
const ENTRY = 'script[type="module"][src]';

// entryOf is the path of doc's entry script; undefined when it has none.
function entryOf(doc: Document): string | undefined {
  const src = doc.querySelector<HTMLScriptElement>(ENTRY)?.getAttribute("src");
  if (!src) return undefined;
  return new URL(src, window.location.href).pathname;
}

// servedEntry is the entry script of the shell the server serves now
// (index.html, never cached); undefined when the ask failed.
async function servedEntry(): Promise<string | undefined> {
  try {
    const res = await fetch("/", { cache: "no-store" });
    if (!res.ok) return undefined;
    const html = await res.text();
    return entryOf(new DOMParser().parseFromString(html, "text/html"));
  } catch {
    return undefined;
  }
}

// TEXT_INPUTS are the input types whose value is typed in.
const TEXT_INPUTS = new Set([
  "",
  "text",
  "url",
  "email",
  "password",
  "search",
  "tel",
  "number",
]);

// holding is whether a reload would lose something: text the owner can
// still edit in a box or field, a composer's attachments, a modal dialog.
function holding(): boolean {
  if (document.querySelector('dialog[open], [aria-modal="true"], .att')) {
    return true;
  }
  for (const el of document.querySelectorAll<
    HTMLTextAreaElement | HTMLInputElement
  >("textarea, input")) {
    if (el.readOnly || el.disabled) continue;
    if (el instanceof HTMLInputElement && !TEXT_INPUTS.has(el.type)) continue;
    if (el.value.trim() !== "") return true;
  }
  for (const el of document.querySelectorAll<HTMLElement>(
    '[contenteditable="true"]',
  )) {
    if ((el.textContent ?? "").trim() !== "") return true;
  }
  return false;
}

// useStaleBuild reloads the page once the server serves another build than
// the page runs: the SPA never reloads by itself, so a tab left open over a
// deploy went on with the old code and its figures (an iPad tab showed the
// factory's cost from before a fix beside the popover's new one). The page's
// own entry script is the build it runs; the shell the server serves now
// names the current one. It asks on mount, when the page shows again and
// when a stream (re)opens (a deploy restarts the server); no polling. A
// failed ask tells nothing.
//
// The reload waits for a moment the owner loses nothing by it: a hidden tab,
// or the page coming back into sight, with no text, attachment or modal
// dialog in it. Until then a sticky notice offers it: a page in use is not
// pulled away under the owner. unsaved says whether the page keeps something
// of the owner's that no box shows (a message not sent): it holds the reload
// back too.
export function useStaleBuild(unsaved?: () => boolean): void {
  const { t } = useTranslation("shell");
  const kept = useRef(unsaved);
  useEffect(() => {
    kept.current = unsaved;
  });
  const title = t("staleBuild");
  const body = t("staleBuildBody");
  const label = t("staleBuildReload");

  useEffect(() => {
    const running = entryOf(document);
    // No entry script (tests): nothing to compare.
    if (running === undefined) return;
    let stale = false;
    let asking = false;
    let gone = false;

    const reload = () => window.location.reload();
    // returning: the page came back into sight (or was not in it).
    const act = (returning: boolean) => {
      const away = document.visibilityState === "hidden";
      if ((returning || away) && !holding() && !kept.current?.()) {
        reload();
        return;
      }
      show(
        SLOT,
        { title, body, icon: "info", actions: [{ label, run: reload }] },
        { ms: null },
      );
    };

    const check = async (returning: boolean) => {
      if (stale) {
        act(returning);
        return;
      }
      // One ask at a time: a trigger during one is covered by its answer.
      if (asking) return;
      asking = true;
      const served = await servedEntry();
      asking = false;
      if (gone || served === undefined || served === running) return;
      stale = true;
      act(returning);
    };

    const onShow = () => {
      if (document.visibilityState === "visible") void check(true);
    };
    void check(false);
    document.addEventListener("visibilitychange", onShow);
    window.addEventListener("focus", onShow);
    const off = onStreamOpened(() => void check(false));
    return () => {
      gone = true;
      document.removeEventListener("visibilitychange", onShow);
      window.removeEventListener("focus", onShow);
      off();
      clear(SLOT);
    };
  }, [title, body, label]);
}
