The display is indeed stale. The app remembers the session's last deploy run, and a `failed` stays even when the target has long been healthy on a newer version.

**My proposal, two rules:**

1. If the target already runs a newer version than the one asked for, `deploy` answers "already superseded" and records no failure.
2. If a later list shows the target healthy on that version or a newer one, the step counts as done.

The drawback of both: a newer version is taken as proof that your change is live. After a revert that can be wrong.

Should I implement both rules, on the branch of PR #515?
