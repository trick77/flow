**Release notes**
- Sessions: from any session you can now say "start a spec session on X". The new session is yours and stands as its own row.
- Version 0.9.3 runs on the server (running/healthy).

**Decisions**
- Rebased onto the new master before the merge and ran the gate again (green, 9m31s).
- The open decision on the default model (see Open) shipped unchanged, because you said nothing about it.

**Open**
- Your decision: with a model of its own in the profile, the build session starts on the profile's model. The spec says "the catalog's default model". I recommend the catalog's default; that is a small fix.
- The red test of the very first gate run is not identified. The two runs after it were green.
- I did not do the live check. It is possible now on 0.9.3.
