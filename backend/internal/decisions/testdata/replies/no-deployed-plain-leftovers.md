PR #531 is merged, released as 0.9.1 and deployed: the target runs 0.9.1 and reports `running/healthy`.

**Release notes**
- Orchestrated sessions: the two reviewer roles run at effort `high` instead of `medium`.
- Settings: the list shows the effort at these roles.

**Decisions**
- Merged without a rebase: no file was on both sides.

**Open**
- Running sessions take the new level only when their agent process starts the next time.
- The benefit of `high` is not measured; the level should be reviewed when the model alias moves to a new version.
- Spec sessions stay on the default for now, as discussed.
