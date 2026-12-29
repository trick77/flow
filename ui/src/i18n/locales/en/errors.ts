import type { ErrorCode } from "../../../api/types.gen";

// One sentence per API error code (backend/api/openapi.json, ErrorCode). The
// type makes a missing or stale code a compile error.
export const errors: Record<ErrorCode, string> = {
  not_implemented: "This part of Flow is not built yet.",
  unauthenticated: "You are logged out. Log in again.",
  forbidden: "This account may not use Flow.",
  preview_origin: "Requests from a preview page are not allowed.",
  not_found: "Not found. It may have been deleted.",
  invalid_request: "The request was not valid.",
  conflict: "That changed in the meantime. Reload and try again.",
  internal: "Something went wrong on the server.",
  upstream: "GitHub or the sandbox did not answer as expected.",
  github_not_connected: "Connect GitHub in Settings first.",
  sandbox_unavailable: "The sandbox is not reachable right now.",
  sandbox_busy:
    "The sandbox is busy with setup or a rebuild. Try again shortly.",
  session_archived: "This session is archived.",
  request_not_pending: "This request was already answered or has expired.",
  mode_above_cap:
    "This session cannot use a mode above the one its starting session allows.",
  provider_unavailable: "This agent is not logged in or has no API key.",
  repo_in_use: "A session still works in this repository.",
  too_many_sessions: "Too many sessions are running. Wait for one to finish.",
  sandbox_network_missing:
    "The sandbox network is missing on the server. Run the host setup again.",
  project_has_sessions:
    "Sessions of this project are still open. Archive them first.",
  sandbox_setup_failed:
    "A setup script failed. Its setup log is in Settings under Sandbox; fix the script or retry setup on the project's card.",
  project_setup_failed:
    "A setup script of this project failed. Its setup log is on the project's card under Projects; fix the script or retry setup there.",
  work_would_be_lost:
    "Archiving would delete unsaved work. Confirm to archive anyway.",
  schedule_not_understood:
    "Flow could not read that as a recurring time. Try other words.",
  schedule_too_often: "Runs must be at least an hour apart.",
  schedule_never_runs: "That time never comes. Pick another.",
  schedule_busy: "The last run is still going in every project.",
  too_many_schedules: "There are 50 schedules already. Delete one first.",
  spec_required: "Orchestrating starts from an approved spec.",
  work_volume_full:
    "The sandbox's work volume is full. Free some space, then try again.",
};
