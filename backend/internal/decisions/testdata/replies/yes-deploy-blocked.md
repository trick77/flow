I updated the pins, merged PR #519 and published release **0.9.0**. **It is not deployed:** the server still runs 0.8.8.

The push gate and the release workflow passed, the code review had no findings.

**Deploy blocked**

Auto mode refused the call as a potentially destructive action, and I did not try another way. For such runs to deploy by themselves it takes a permission rule for the deploy tool.

Should I deploy 0.9.0 now?
