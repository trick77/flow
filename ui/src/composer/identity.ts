import { useEffect, useState } from "react";

import { getProfile } from "../api";
import type { Profile } from "../api/types.gen";

// identityMissing: a session started now gets no git identity, so its
// commits fail. Sessions get one only when both name and email are set (the
// Settings page says so of half a one). Not known yet (no profile read):
// false, so nothing flickers in before the answer.
export function identityMissing(
  p: Pick<Profile, "gitName" | "gitEmail"> | undefined,
): boolean {
  if (!p) return false;
  return p.gitName.trim() === "" || p.gitEmail.trim() === "";
}

export interface StartProfile {
  // No git identity: a session started now cannot commit (identityMissing).
  identityMissing: boolean;
  // The owner's stored default model ("" for none), as last read.
  defaultModel: string;
  // This showing's first read has answered or failed: until then the
  // default model may still be an earlier one, or none.
  settled: boolean;
}

// knownDefault is the owner's default model as last read, kept across
// mounts: the app mounts the new-session view anew after every start, and
// each opening must begin on it, not on the remembered model until its own
// read answers (or stay there when that read fails).
let knownDefault = "";

// resetStartProfile drops the kept default model (tests).
export function resetStartProfile(): void {
  knownDefault = "";
}

// useStartProfile reads the profile when the new-session view mounts, each
// time it shows again (the owner may have changed it in Settings meanwhile)
// and on every profile.updated of the app stream (profileRev, useSessions).
// A "missing" identity counts only for the showing it was read in: hidden,
// it is dropped, so a view shown again says nothing until its own read
// answers. A failed read says nothing either: the notice is a hint, never a
// guess. The default model is kept while hidden and on a failed read: a
// preselected model must not jump back when the view shows again; the next
// read corrects it. settled turns false on mount and each time the view
// shows again, true once that showing's read answers or fails; a re-read on
// profile.updated leaves it as it is. A read superseded by a newer one (or
// by an unmount) changes nothing, the kept default included: answering late,
// it would overwrite a newer answer.
export function useStartProfile(hidden: boolean, profileRev = 0): StartProfile {
  const [missing, setMissing] = useState(false);
  const [defaultModel, setDefaultModel] = useState(knownDefault);
  const [settled, setSettled] = useState(false);
  const [wasHidden, setWasHidden] = useState(hidden);
  if (hidden !== wasHidden) {
    setWasHidden(hidden);
    setSettled(false);
    if (hidden) setMissing(false);
  }
  useEffect(() => {
    if (hidden) return;
    let live = true;
    getProfile().then(
      (p) => {
        if (!live) return;
        knownDefault = p.defaultModel;
        setMissing(identityMissing(p));
        setDefaultModel(p.defaultModel);
        setSettled(true);
      },
      () => {
        if (!live) return;
        setMissing(false);
        setSettled(true);
      },
    );
    return () => {
      live = false;
    };
  }, [hidden, profileRev]);
  return { identityMissing: missing, defaultModel, settled };
}
