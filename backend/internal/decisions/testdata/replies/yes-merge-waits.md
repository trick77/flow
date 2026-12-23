The build is done and ready as PR #533; it is not merged yet, that waits for your word.

**State**
- Branch `feature/step-costs`, pushed, gate green (11m51s).
- Code review (high): 6 findings, all fixed. Acceptance: 5 of 7 met, none missed.

**Decisions**
- An unexplained rest stays in "Orchestrating" instead of being spread over the calls.

**Open**
- Merge, release and deploy are outstanding.
- AC-1 not checked: it can only be seen at a real build after the deploy.
- Known inaccuracy: a review in the turn after a lost turn is charged with its cost.
