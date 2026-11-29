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

// useIdentityMissing reads the profile when the new-session view mounts,
// each time it shows again (the owner may have set the identity in Settings
// meanwhile) and on every profile.updated of the app stream (profileRev,
// useSessions). A "missing" answer counts only for the showing it was read
// in: hidden, it is dropped, so a view shown again says nothing until its
// own read answers. A failed read says nothing either: the notice is a hint,
// never a guess.
export function useIdentityMissing(hidden: boolean, profileRev = 0): boolean {
  const [missing, setMissing] = useState(false);
  const [wasHidden, setWasHidden] = useState(hidden);
  if (hidden !== wasHidden) {
    setWasHidden(hidden);
    if (hidden) setMissing(false);
  }
  useEffect(() => {
    if (hidden) return;
    let live = true;
    getProfile().then(
      (p) => {
        if (live) setMissing(identityMissing(p));
      },
      () => {
        if (live) setMissing(false);
      },
    );
    return () => {
      live = false;
    };
  }, [hidden, profileRev]);
  return missing;
}
