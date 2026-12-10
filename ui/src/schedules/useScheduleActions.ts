import { useState } from "react";
import { useTranslation } from "react-i18next";

import { deleteSchedule, errorCode, runSchedule, updateSchedule } from "../api";
import type { AppEvent, Schedule } from "../api/types.gen";
import { clear, show } from "../notify";

// useScheduleActions are what a schedule's row and its own page do with it:
// pause and resume, run now, delete. One request at a time (busy). An
// answer goes to onApply at once; a refusal is told in a notice of the
// action's own slot, which the next try takes down.
export function useScheduleActions(
  schedule: Schedule,
  onApply: (e: AppEvent) => void,
) {
  const { t } = useTranslation("schedules");
  const [busy, setBusy] = useState(false);
  // The state the owner switched to, shown until the answer.
  const [wanted, setWanted] = useState<boolean | null>(null);
  const id = schedule.id;

  const send = (slot: string, call: () => Promise<void>) => {
    clear(slot);
    setBusy(true);
    return call()
      .catch((err: unknown) =>
        show(slot, {
          title: t("actionFailed", { ns: "notify" }),
          body: t(errorCode(err), { ns: "errors" }),
          icon: "alert",
          error: true,
        }),
      )
      .finally(() => setBusy(false));
  };

  const setEnabled = (enabled: boolean) => {
    setWanted(enabled);
    void send(`schedule-toggle-${id}`, () =>
      updateSchedule(id, { enabled }).then((s) =>
        onApply({ kind: "schedule.updated", schedule: s, scheduleId: s.id }),
      ),
    ).finally(() => setWanted(null));
  };

  // The run shows through the stream's schedule.updated; the notice says it
  // was taken.
  const runNow = () => {
    const slot = `schedule-run-${id}`;
    void send(slot, () =>
      runSchedule(id).then(() =>
        show(slot, {
          title: t("runStarted"),
          body: schedule.name,
          icon: "clock",
        }),
      ),
    );
  };

  const remove = () =>
    send(`schedule-delete-${id}`, () =>
      deleteSchedule(id).then(() =>
        onApply({ kind: "schedule.removed", scheduleId: id }),
      ),
    );

  return {
    busy,
    enabled: wanted ?? schedule.enabled,
    setEnabled,
    runNow,
    remove,
  };
}
