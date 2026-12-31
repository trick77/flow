import { useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import type { ProjectRepo } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { repoName } from "../shell/repos";
import { MultiPicker } from "./Picker";

// Up to this many repositories show as chips; more get a menu with search.
export const CHIP_MAX = 6;

// RepoChoice is which of the project's repositories a new session works
// in: with one there is nothing to choose and it is named. Up to CHIP_MAX
// they are chips, one click for one repository or for all of them; "Pick
// several" turns them into checkboxes. More are a button that opens a
// searchable menu. Nothing is picked until the owner does: a default would be
// started with unseen. No repository is a choice of its own.
export function RepoChoice({
  repos,
  picked,
  asked,
  disabled,
  onChange,
  onClicked,
}: {
  repos: readonly ProjectRepo[];
  // The ids of the repositories in the session, in the project's order;
  // undefined: not chosen yet, empty: none, on purpose.
  picked: readonly string[] | undefined;
  // A start was tried without a choice.
  asked: boolean;
  disabled: boolean;
  onChange: (ids: string[] | undefined) => void;
  // A chip was clicked with the mouse: the form takes the focus back to its
  // text. Not for the arrow keys, which move on through the chips, nor for
  // touch, where the focus opens the keyboard over them.
  onClicked: () => void;
}) {
  const { t } = useTranslation("composer");
  const name = useId();
  const byMouse = useRef(false);
  // Checkboxes stay checkboxes while they are edited: back to one ticked, or
  // up to all, the next click must still add, not replace.
  const [severalAsked, setSeveralAsked] = useState(
    () => !!picked && picked.length > 1 && picked.length < repos.length,
  );
  if (repos.length === 0) return null;
  if (repos.length === 1) {
    return (
      <p className="rpick-one">{t("workingIn", { repo: repos[0].fullName })}</p>
    );
  }
  const n = picked?.length ?? 0;
  const many = repos.length > CHIP_MAX;
  // Some but not all of them show only as checkboxes, whoever picked them.
  const several = !many && (severalAsked || (n > 1 && n < repos.length));
  const all = n === repos.length;
  const some = (ids: string[]) => onChange(ids.length > 0 ? ids : undefined);
  const toggle = (id: string) => {
    setSeveralAsked(true);
    some(
      repos
        .map((r) => r.id)
        .filter((x) => (x === id) !== (picked?.includes(x) ?? false)),
    );
  };
  const count = t("repoPicked", {
    count: repos.length,
    picked: formatNumber(n),
    n: formatNumber(repos.length),
  });

  return (
    <div className={asked ? "rpick asked" : "rpick"}>
      {many ? (
        <div className="rpick-many">
          <MultiPicker
            label={t("reposOf", { picked: count })}
            values={picked ?? []}
            options={repos.map((r) => ({ value: r.id, label: r.fullName }))}
            onChange={some}
            search={{
              label: t("repoSearch"),
              placeholder: t("repoSearchPlaceholder"),
              empty: t("repoSearchNone"),
            }}
            all={t("repoAll")}
            none={t("repoNone")}
            disabled={disabled}
            className="rchip rpick-btn"
          >
            <Icon name="stack" />
            <span>{picked ? count : t("repoPick")}</span>
          </MultiPicker>
        </div>
      ) : (
        <div
          className="rpick-chips"
          role={several ? "group" : "radiogroup"}
          aria-label={t("repos")}
          onPointerDown={(e) => {
            byMouse.current = e.pointerType === "mouse";
          }}
          onKeyDown={() => {
            byMouse.current = false;
          }}
          // A label's click comes twice, the second time from its input.
          onClick={(e) => {
            if (byMouse.current && e.target instanceof HTMLInputElement)
              onClicked();
          }}
        >
          {repos.map((r) => (
            <label className="rchip" key={r.id} title={r.fullName}>
              {several ? (
                <>
                  <input
                    type="checkbox"
                    checked={picked?.includes(r.id) ?? false}
                    disabled={disabled}
                    onChange={() => toggle(r.id)}
                  />
                  <span className="box" aria-hidden="true">
                    <Icon name="check" />
                  </span>
                </>
              ) : (
                <input
                  type="radio"
                  name={name}
                  checked={n === 1 && picked?.[0] === r.id}
                  disabled={disabled}
                  onChange={() => onChange([r.id])}
                />
              )}
              <span className="nm">{repoName(r.fullName)}</span>
            </label>
          ))}
          {!several && (
            <label className="rchip every">
              <input
                type="radio"
                name={name}
                checked={all}
                disabled={disabled}
                onChange={() => onChange(repos.map((r) => r.id))}
              />
              <span className="nm">
                {repos.length === 2
                  ? t("repoBoth")
                  : t("repoEvery", { n: formatNumber(repos.length) })}
              </span>
            </label>
          )}
        </div>
      )}
      <div className="rpick-more">
        {/* Of two, several is both. */}
        {!many && repos.length > 2 && (
          <button
            type="button"
            disabled={disabled}
            onClick={() => {
              setSeveralAsked(!several);
              if (several ? n !== 1 : n === 0) onChange(undefined);
            }}
          >
            {t(several ? "repoOne" : "repoSeveral")}
          </button>
        )}
        <button
          type="button"
          disabled={disabled}
          aria-pressed={picked !== undefined && n === 0}
          onClick={() => {
            setSeveralAsked(false);
            onChange([]);
          }}
        >
          {t("repoNoneOnPurpose")}
        </button>
      </div>
      <p className="rpick-ask" role="status">
        {asked && t("repoFirst")}
      </p>
    </div>
  );
}
