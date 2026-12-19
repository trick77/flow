import { useCallback, useEffect, useRef, useState } from "react";

import { getProfile, updateProfile } from "../api";
import type { SidebarGrouping } from "../api/types.gen";
import { readStored, STORAGE_KEYS, writeStored } from "../shell/storage";
import { isGrouping } from "./group";

function stored(): SidebarGrouping {
  const v = readStored(STORAGE_KEYS.grouping);
  return isGrouping(v) ? v : "status";
}

// useGrouping is the sidebar's grouping. The owner profile holds it
// (sidebarGrouping); this browser keeps a copy, shown before the profile
// answers and used alone while the profile cannot be read. A profile answer
// never overrides a choice made after it was asked for, while that choice is
// still being saved, or once its save was refused (until a choice saves).
// profileRev changes on every profile.updated of the app stream: the profile
// is read again then.
export function useGrouping(
  profileRev = 0,
): [SidebarGrouping, (g: SidebarGrouping) => void] {
  const [grouping, setLocal] = useState<SidebarGrouping>(stored);
  // Bumped by every choice; a read started before the latest one is stale.
  const choices = useRef(0);
  const saving = useRef(0);
  // The latest choice was refused: it stays in charge of this tab, a profile
  // read does not take it back, until a later choice saves.
  const unsaved = useRef(false);

  useEffect(() => {
    let live = true;
    const asked = choices.current;
    getProfile().then(
      (p) => {
        if (!live || asked !== choices.current || saving.current > 0) return;
        if (unsaved.current) return;
        if (!isGrouping(p.sidebarGrouping)) return;
        setLocal(p.sidebarGrouping);
        writeStored(STORAGE_KEYS.grouping, p.sidebarGrouping);
      },
      () => {
        // No profile: the browser's copy stays in charge.
      },
    );
    return () => {
      live = false;
    };
  }, [profileRev]);

  const choose = useCallback((g: SidebarGrouping) => {
    const choice = ++choices.current;
    saving.current++;
    setLocal(g);
    writeStored(STORAGE_KEYS.grouping, g);
    updateProfile({ sidebarGrouping: g })
      .then(
        () => {
          if (choice === choices.current) unsaved.current = false;
        },
        () => {
          if (choice === choices.current) unsaved.current = true;
        },
      )
      .finally(() => {
        saving.current--;
      });
  }, []);

  return [grouping, choose];
}
