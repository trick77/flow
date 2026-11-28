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

// useIdentityMissing reads the profile when the new-session view mounts and
// each time it shows again (the owner may have set the identity in Settings
// meanwhile). A failed read says nothing: the notice is a hint, never a
// guess.
export function useIdentityMissing(hidden: boolean): boolean {
  const [profile, setProfile] = useState<Profile>();
  useEffect(() => {
    if (hidden) return;
    let live = true;
    getProfile().then(
      (p) => {
        if (live) setProfile(p);
      },
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [hidden]);
  return identityMissing(profile);
}
