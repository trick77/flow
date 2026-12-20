import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { listFlakyTests } from "../api";
import type { FlakyTest } from "../api/types.gen";
import { formatDate, formatNumber } from "../i18n/format";
import { SEP } from "../i18n/middot";
import { Icon } from "../shell/Icon";

type FlakyState =
  | { kind: "loading" }
  | { kind: "error" }
  | { kind: "ready"; tests: FlakyTest[] };

// useFlakyTests reads a project's flaky tests once per card: the list moves
// with gate runs, minutes apart, and the page is opened to look.
export function useFlakyTests(projectId: string): FlakyState {
  // The answer keeps the project it is for: another project's reads as
  // loading until its own comes.
  const [got, setGot] = useState<{ id: string; state: FlakyState } | null>(
    null,
  );
  useEffect(() => {
    let live = true;
    listFlakyTests(projectId).then(
      (tests) =>
        live && setGot({ id: projectId, state: { kind: "ready", tests } }),
      () => live && setGot({ id: projectId, state: { kind: "error" } }),
    );
    return () => {
      live = false;
    };
  }, [projectId]);
  return got?.id === projectId ? got.state : { kind: "loading" };
}

// FlakyValue is the facts row's value: none, the count as the list's toggle,
// or why there is none to show.
export function FlakyValue({
  state,
  open,
  onToggle,
  name,
}: {
  state: FlakyState;
  open: boolean;
  onToggle: () => void;
  name: string;
}) {
  const { t } = useTranslation("projects");
  if (state.kind === "loading") return <>{t("flakyLoading")}</>;
  if (state.kind === "error") return <>{t("flakyFailed")}</>;
  const n = state.tests.length;
  if (n === 0) return <>{t("flakyNone")}</>;
  return (
    <button
      type="button"
      className="btn sm ghost"
      aria-expanded={open}
      aria-label={t("flakyToggle", { name })}
      onClick={onToggle}
    >
      {t("flakyCount", { count: n, n: formatNumber(n) })}
      <Icon name={open ? "chevDown" : "chevRight"} />
    </button>
  );
}

// inRepo is a Go package path without its repository's module prefix
// (github.com/<owner>/<name>/): the cut row keeps the part that differs.
export function inRepo(scope: string, repo: string): string {
  const prefix = `github.com/${repo}/`;
  return scope.startsWith(prefix) ? scope.slice(prefix.length) : scope;
}

// FlakyList names each flaky test with where it runs and how often it was
// red. repos: the project has several, so each test says which.
export function FlakyList({
  tests,
  repos,
  name,
}: {
  tests: readonly FlakyTest[];
  repos: boolean;
  name: string;
}) {
  const { t } = useTranslation("projects");
  return (
    <ul className="flaky" aria-label={t("flakyIn", { name })}>
      {tests.map((f) => (
        <li key={`${f.repo}\n${f.step}\n${f.scope}\n${f.name ?? ""}`}>
          <span className="flaky-name mono">{f.name ?? t("flakyWhole")}</span>
          <span className="flaky-where mono" title={f.scope}>
            {[repos ? f.repo : null, inRepo(f.scope, f.repo), f.step]
              .filter(Boolean)
              .join(SEP)}
          </span>
          <span className="flaky-red">
            {t("flakyRed", {
              red: formatNumber(f.red),
              runs: formatNumber(f.runs),
            })}
          </span>
          <span className="flaky-last">
            {t("flakyLast", { date: formatDate(new Date(f.lastRedAt)) })}
          </span>
        </li>
      ))}
    </ul>
  );
}
