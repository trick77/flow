import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  AppEvent,
  ErrorCode,
  Project,
  Schedule,
  SessionSummary,
} from "../api/types.gen";
import { modelLabel } from "../composer/catalog";
import { modeKeys } from "../composer/modes";
import { Page } from "../pages/Page";
import { Icon } from "../shell/Icon";
import { useMenu } from "../shell/useMenu";
import {
  Joined,
  LoadFailed,
  ProjectBadges,
  RunPill,
  Toggle,
  useWhen,
  type LiveSession,
} from "./parts";
import { ScheduleDialog } from "./ScheduleDialog";
import { useScheduleActions } from "./useScheduleActions";
import "./schedules.css";

// liveOf finds a session in the app's live list by id.
export function liveOf(sessions: readonly SessionSummary[]): LiveSession {
  const byId = new Map(sessions.map((s) => [s.id, s]));
  return (id) => byId.get(id);
}

// WhenLine is a schedule's line under its name: its slot in words, the
// next run (or "paused") and what runs.
export function WhenLine({
  schedule: s,
  enabled,
  catalog,
}: {
  schedule: Schedule;
  // The switch as shown: the owner's change before its answer.
  enabled: boolean;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("schedules");
  const when = useWhen();
  const mode =
    s.mode in modeKeys
      ? t(modeKeys[s.mode].label, { ns: "composer" }).toLocaleLowerCase("en-CH")
      : s.mode;
  return (
    <Joined
      parts={[
        <b key="summary">{s.summary}</b>,
        !enabled ? t("paused") : s.nextRunAt ? when.next(s.nextRunAt) : null,
        enabled &&
          t("modelMode", {
            model: modelLabel(catalog, s.provider, s.model),
            mode,
          }),
      ]}
    />
  );
}

// DisabledNote says why Flow switched a schedule off.
export function DisabledNote({ schedule }: { schedule: Schedule }) {
  const { t } = useTranslation("schedules");
  if (schedule.enabled || !schedule.disabledReason) return null;
  return (
    <span className="sch-note">
      {t(
        schedule.disabledReason === "failures"
          ? "disabledFailures"
          : "disabledNoProjects",
      )}
    </span>
  );
}

// SchedulesPage lists the schedules: each with its projects, its slot and
// next run, its last run in a pill, the switch that pauses it and a menu
// (run now, edit, delete; a delete asks first). A row opens the schedule's
// own page. The list is the app's (kept by the app event stream); an
// answer of the owner's own request goes to onApply at once.
export function SchedulesPage({
  schedules,
  loaded,
  error,
  projects,
  sessions,
  catalog,
  onApply,
  onRetry,
  onOpen,
  onBack,
}: {
  schedules: Schedule[];
  loaded: boolean;
  error: ErrorCode | null;
  // Loads the list again, after a load that failed.
  onRetry: () => void;
  projects: Project[];
  // The live sessions: a run's session waiting for the owner shows at once.
  sessions: readonly SessionSummary[];
  catalog?: AgentCatalog;
  onApply: (e: AppEvent) => void;
  onOpen: (scheduleId: string) => void;
  onBack?: () => void;
}) {
  const { t } = useTranslation("schedules");
  const live = liveOf(sessions);
  // The dialog: a new schedule, or the one edited (by id).
  const [editing, setEditing] = useState<string | null>(null);
  const edited = schedules.find((s) => s.id === editing);
  const add = (
    <button
      type="button"
      className="btn primary"
      onClick={() => setEditing("new")}
    >
      <Icon name="plus" />
      {t("add")}
    </button>
  );
  return (
    <Page title={t("title")} lead={t("lead")} onBack={onBack} action={add}>
      {error ? (
        <LoadFailed error={error} onRetry={onRetry} />
      ) : !loaded ? (
        <p className="page-note">{t("loading")}</p>
      ) : schedules.length === 0 ? (
        <div className="page-note">
          <p>{t("empty")}</p>
          <p>{t("emptyHint")}</p>
        </div>
      ) : (
        <ul className="sch-list" aria-label={t("title")}>
          {schedules.map((s) => (
            <ScheduleRow
              key={s.id}
              schedule={s}
              projects={projects}
              live={live}
              catalog={catalog}
              onApply={onApply}
              onOpen={() => onOpen(s.id)}
              onEdit={() => setEditing(s.id)}
            />
          ))}
        </ul>
      )}
      {(editing === "new" || edited) && (
        <ScheduleDialog
          key={editing}
          schedule={edited}
          projects={projects}
          onSaved={(s) => {
            onApply({
              kind: "schedule.updated",
              schedule: s,
              scheduleId: s.id,
            });
            setEditing(null);
          }}
          onClose={() => setEditing(null)}
        />
      )}
    </Page>
  );
}

function ScheduleRow({
  schedule: s,
  projects,
  live,
  catalog,
  onApply,
  onOpen,
  onEdit,
}: {
  schedule: Schedule;
  projects: Project[];
  live: LiveSession;
  catalog?: AgentCatalog;
  onApply: (e: AppEvent) => void;
  onOpen: () => void;
  onEdit: () => void;
}) {
  const { t } = useTranslation("schedules");
  const actions = useScheduleActions(s, onApply);
  const [confirm, setConfirm] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  const { open, setOpen, wrap, menu, onKeyDown } = useMenu({
    buttonRef: button,
  });
  const choose = (action: () => void) => {
    setOpen(false);
    button.current?.focus();
    action();
  };
  return (
    <li className={actions.enabled ? "sch-row" : "sch-row off"}>
      {/* The button's area is the whole row (schedules.css); the switch and
          the menu lie above it. */}
      <button type="button" className="sch-main" onClick={onOpen}>
        <ProjectBadges
          ids={s.projectIds}
          projects={projects}
          className="sch-proj"
        />
        <span className="sch-name">{s.name}</span>
        <span className="sch-when">
          <WhenLine schedule={s} enabled={actions.enabled} catalog={catalog} />
        </span>
        <DisabledNote schedule={s} />
      </button>
      <span className="sch-last">
        {s.lastRun && <RunPill run={s.lastRun} live={live} />}
      </span>
      <Toggle
        on={actions.enabled}
        label={t("toggle", { name: s.name })}
        disabled={actions.busy}
        onChange={actions.setEnabled}
      />
      <div className="sch-more" ref={wrap} onKeyDown={onKeyDown}>
        <button
          ref={button}
          type="button"
          className="icon-btn"
          aria-label={t("actions", { name: s.name })}
          title={t("actions", { name: s.name })}
          aria-haspopup="menu"
          aria-expanded={open}
          onClick={() => setOpen((o) => !o)}
        >
          <Icon name="moreVertical" />
        </button>
        {open && (
          <div
            className="pop down sch-pop"
            role="menu"
            aria-label={t("actions", { name: s.name })}
            ref={menu}
          >
            <button
              type="button"
              className="opt"
              role="menuitem"
              disabled={actions.busy}
              onClick={() => choose(actions.runNow)}
            >
              <Icon name="run" />
              <span className="grow">{t("runNow")}</span>
            </button>
            <button
              type="button"
              className="opt"
              role="menuitem"
              onClick={() => choose(onEdit)}
            >
              <Icon name="edit" />
              <span className="grow">{t("edit")}</span>
            </button>
            <button
              type="button"
              className="opt"
              role="menuitem"
              disabled={actions.busy}
              onClick={() => choose(() => setConfirm(true))}
            >
              <Icon name="trash" />
              <span className="grow">{t("delete")}</span>
            </button>
          </div>
        )}
      </div>
      <Icon name="chevRight" className="sch-chev" />
      {confirm && (
        <div
          className="confirm sch-confirm"
          role="alertdialog"
          aria-label={s.name}
        >
          {t("confirmDelete", { name: s.name })}
          <div className="row-inline">
            <button
              type="button"
              className="btn sm danger"
              disabled={actions.busy}
              onClick={() => {
                setConfirm(false);
                void actions.remove();
              }}
            >
              {t("confirmDeleteAction")}
            </button>
            <button
              type="button"
              className="btn sm ghost"
              onClick={() => setConfirm(false)}
            >
              {t("cancel")}
            </button>
          </div>
        </div>
      )}
    </li>
  );
}
