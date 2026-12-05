const PREFIX = "flow/";

// shortBranch drops Flow's prefix from a session branch: every session
// branch is flow/<name> (backend/internal/sessions/service.go). The prefix
// marks the branch as Flow's on GitHub and for the archive cleanup; in the
// UI it says nothing. Any other branch comes back unchanged.
export function shortBranch(branch: string): string {
  return branch.startsWith(PREFIX) && branch.length > PREFIX.length
    ? branch.slice(PREFIX.length)
    : branch;
}
