Merged (PR #489), released as 0.8.2 and deployed: the only target runs 0.8.2 and is healthy.

**Release notes**
- `wait`: after a message to a finished child the old result no longer comes back.
- Reports cut to 4000 bytes end with a line that points to the full text.

**Decisions**
- Did not fix the review finding (see Open): it changes a rule the spec sets explicitly, that is your decision.
- Merged without a rebase: master had only moved in files the branch does not touch.

**Open**
- Review finding, not fixed and live now: if a finished child's unit stays active without its host ever saying hello, every look counts it as behind and can block for up to 3 s. The review proposes to count a missing hello only while the unit is activating. Recommendation: revise the spec that way if the stuck host matters more to you than this short window.
