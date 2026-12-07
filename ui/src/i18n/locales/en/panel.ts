// The right panel: diff with repository picker, or the session's latest
// plan. Owned by the right panel area.
export const panel = {
  label: "Diff",
  diff: "Diff",
  repository: "Repository",
  noChanges: "No changes yet.",
  close: "Close panel",
  refresh: "Refresh diff",
  resize: "Resize panel",
  loading: "Loading the diff…",
  // The meta line: the worktree's branch against the commit it was cut from.
  versus: "{{branch}} vs {{base}} · read-only",
  noChangesAgainst: "No changes against {{base}} yet.",
  noWorktree:
    "No worktree yet. It is created with the session's first message.",
  noRepo: "This session has no repository.",
  // A session working in another's directory; the title links to that one.
  worksIn: "Works in the directory of <owner>{{title}}</owner>",
  worksInUnknown: "Works in its orchestrator's directory.",
  filesLabel: "Changed files",
  added: "+{{n}}",
  removed: "−{{n}}",
  // Read out with the counts.
  countsLabel: "{{added}} lines added, {{removed}} removed",
  changeAdded: "new file",
  changeDeleted: "deleted",
  changeRenamed: "renamed",
  renamedFrom: "{{from}} → {{to}}",
  binary: "Binary file, not shown.",
  // A changed HTML file's header: the page, signed in, in a new tab.
  openPage: "Open in new tab",
  fileTruncated:
    "This file's diff is cut off past the size limit; its counts are complete.",
  diffTruncated:
    "More files changed than shown: the rest is past the file-count or size limit.",
  sandboxDown: "The sandbox is not running, so the diff cannot be read.",
  sandboxStarting: "Starting the sandbox…",
  startSandbox: "Start sandbox",
  failed: "The diff could not be read.",
  retry: "Try again",
  // The plan view: the session's latest plan.
  plan: "Plan",
  planLabel: "Plan",
  copyPlan: "Copy plan",
  planCopied: "Plan copied",
  planCopyFailed: "Copy failed",
  planBroken: "The plan could not be shown.",
  oldLine: "Old line",
  newLine: "New line",
};
