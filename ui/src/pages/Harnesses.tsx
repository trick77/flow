import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, listHarnesses } from "../api";
import type { ErrorCode, Harness } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { Icon } from "../shell";

type Listed =
  | { kind: "loading" }
  | { kind: "failed"; code: ErrorCode }
  | { kind: "ready"; harnesses: Harness[] };

// Harnesses is each agent CLI in the sandbox image: the version Flow pins,
// whether upstream has a newer one, and whether the sandbox still runs an
// older one than pinned (a Rebuild brings it up to date).
export function Harnesses() {
  const { t } = useTranslation("settings");
  const [listed, setListed] = useState<Listed>({ kind: "loading" });

  useEffect(() => {
    let live = true;
    listHarnesses().then(
      (harnesses) => {
        if (live) setListed({ kind: "ready", harnesses });
      },
      (err: unknown) => {
        if (live) setListed({ kind: "failed", code: errorCode(err) });
      },
    );
    return () => {
      live = false;
    };
  }, []);

  if (listed.kind === "failed") {
    return (
      <p className="page-error" role="alert">
        {t("harnessesLoadFailed")} {t(listed.code, { ns: "errors" })}
      </p>
    );
  }
  if (listed.kind === "loading") {
    // The first read after the server's cache expires waits for upstream.
    return (
      <div className="conn">
        <p className="conn-row tok-empty" role="status">
          {t("harnessesLoading")}
        </p>
      </div>
    );
  }
  return (
    <div className="conn">
      {listed.harnesses.map((h) => (
        <HarnessRow key={h.id} harness={h} />
      ))}
    </div>
  );
}

function HarnessRow({ harness: h }: { harness: Harness }) {
  const { t } = useTranslation("settings");
  const parts = [t("harnessPinned", { version: h.pinned })];
  if (h.sdkVersion) parts.push(t("harnessSdk", { version: h.sdkVersion }));
  if (h.latest === undefined) parts.push(t("harnessCheckFailed"));
  else if (h.checkedAt) {
    parts.push(
      t("harnessChecked", { time: formatDateTime(new Date(h.checkedAt)) }),
    );
  }
  // The sandbox reports an older version than pinned: a rebuild helps.
  const rebuild = h.outdated ? t("harnessRebuild") : null;
  return (
    <div className="conn-row">
      <div className="conn-main">
        <span className="ic">
          <Icon name="agent" />
        </span>
        <div className="grow">
          <div className="nm">{h.name}</div>
          <div className="ds">
            {parts.map((p, i) => (
              <span key={i}>
                {i > 0 && <>&ensp;·&ensp;</>}
                {p}
              </span>
            ))}
          </div>
          {rebuild && <div className="ds">{rebuild}</div>}
          {h.updateAvailable && !rebuild && (
            <div className="ds">{t("harnessUpdateHint")}</div>
          )}
        </div>
        {h.updateAvailable ? (
          <span className="label-pill pill-sun" role="status">
            {t("harnessUpdate", { version: h.latest })}
          </span>
        ) : h.latest !== undefined ? (
          <span className="label-pill pill-ok" role="status">
            {t("harnessCurrent")}
          </span>
        ) : (
          <span className="label-pill pill-mute" role="status">
            {t("harnessUnknown")}
          </span>
        )}
        {rebuild && (
          <span className="label-pill pill-sun" role="status" title={rebuild}>
            {t("harnessOutdated")}
          </span>
        )}
      </div>
    </div>
  );
}
