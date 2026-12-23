Merged, released and deployed: the app runs 1.4.0 (`running/healthy`, deploy run `done`). There is only this one deploy target.

**Release notes**
- Overview: every step shows what it cost.
- Overview: steps without a known amount stay empty instead of showing a dash.

**Decisions**
- My migration is 0098 instead of 0097, because master got its own 0097 during the gate.

**Open**
- AC-1 not checked: whether every step really shows an amount can only be seen at the next real build.
- Not measured against the real SDK: if the token counts are incomplete, the steps show too little. Then it takes a second round.
- The last merge went through the merge guard with your release of 3b973b8; the gate on that commit was green afterwards.
- Your answer is still outstanding whether I should remember to call `course` "sequence" instead of "track".
