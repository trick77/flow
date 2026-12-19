import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, markSandboxUpdateSeen } from "../api";
import type { Sandbox } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { useAgentName } from "../shell/agents";
import { clear, notify, show } from "./store";

// SLOT is the update notice's own place in the stack, beside the sandbox's.
const SLOT = "sandbox-update";

// useSandboxUpdateNotice holds the sticky "Sandbox updated" while the server
// holds an unseen rebuild of the sandbox by itself (Sandbox.autoUpdate): the
// harness versions it brought, or a plain sentence, and when it ran. It has
// no time of its own: the owner closes it, which marks it seen
// (POST /api/sandbox/auto-update/seen). A refused ask keeps the notice up
// and says why in one of its own. Seen elsewhere (the stream's
// sandbox.updated takes autoUpdate away) it goes at once, and on unmount; it
// survives a reload, being derived from the sandbox's state. A changed at is
// a new showing.
export function useSandboxUpdateNotice(
  sandbox: Sandbox | null | undefined,
): void {
  const { t } = useTranslation("shell");
  const agentName = useAgentName();
  const autoUpdate = sandbox?.autoUpdate;
  const at = autoUpdate?.at;

  // The words the notice says, worked out here so the effect runs only when
  // they change: the harness versions that changed between the ones before
  // the rebuild (autoUpdate.from) and now (sandbox.harnesses), named as the
  // Settings harnesses name them. A rebuild that changed none, or one whose
  // current versions are not known, says only where it came from. Either way
  // the body carries the time the rebuild ran.
  const before = new Map(
    (autoUpdate?.from ?? []).map((h) => [h.id, h.version]),
  );
  const changed = (sandbox?.harnesses ?? []).flatMap((h) => {
    const from = before.get(h.id);
    if (from === undefined || from === h.version) return [];
    return [
      t("sandboxUpdatedVersion", {
        name: h.id === "claude" || h.id === "opencode" ? agentName(h.id) : h.id,
        from,
        to: h.version,
      }),
    ];
  });
  const body =
    at === undefined
      ? ""
      : t("sandboxUpdatedBody", {
          what:
            changed.length > 0
              ? changed.join(", ")
              : t("sandboxUpdatedRebuilt"),
          time: formatDateTime(new Date(at)),
        });
  const title = t("sandboxUpdated");
  const failedTitle = t("sandboxUpdateSeenFailed");

  // The showing's own seq: a changed at is news (enters anew, announced
  // again); a body that follows the harnesses replaces it in place.
  const seq = useRef(0);
  const shownAt = useRef<string | null>(null);
  // marked: the at this tab already marked seen. The stream's
  // sandbox.updated takes autoUpdate away right after, but a render before
  // it may hold the notice still.
  const marked = useRef<string | null>(null);
  // The newest run's put: an answer to an older run's ask shows the words
  // of now, not of then.
  const latest = useRef<(() => void) | null>(null);

  useEffect(() => {
    if (at === undefined || body === "") {
      shownAt.current = null;
      clear(SLOT);
      return;
    }
    if (marked.current === at) return;
    if (shownAt.current !== at) {
      shownAt.current = at;
      seq.current += 1;
    }
    const put = () => {
      show(
        SLOT,
        { title, body, icon: "check", seq: seq.current },
        {
          ms: null,
          onDismiss: () => {
            markSandboxUpdateSeen(at).then(
              () => {
                marked.current = at;
                // A newer showing (or none, after unmount) is not this one.
                if (shownAt.current !== at) return;
                shownAt.current = null;
                clear(SLOT);
              },
              (err: unknown) => {
                // A refused ask leaves the notice up: show it again, and
                // say why in a notice of its own. Only while it is still
                // the one shown: not over a newer one, not after unmount.
                if (shownAt.current === at) {
                  seq.current += 1;
                  latest.current?.();
                }
                notify({
                  title: failedTitle,
                  body: t(errorCode(err), { ns: "errors" }),
                  icon: "alert",
                  error: true,
                });
              },
            );
          },
        },
      );
    };
    latest.current = put;
    put();
  }, [at, body, title, failedTitle, t]);

  useEffect(
    () => () => {
      shownAt.current = null;
      latest.current = null;
      clear(SLOT);
    },
    [],
  );
}
