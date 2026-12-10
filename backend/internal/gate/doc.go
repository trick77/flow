// Package gate admits an agent's shell commands by the sandbox's load (docs/architecture.md, "Load admission"). All
// projects share one sandbox; two heavy checks at once run 35-40 % slower, near the agent's tool limit, and flip
// load-sensitive tests. Before a command runs, a hook in the agent asks flowd, which holds a heavy one while the
// sandbox is under pressure and another admitted heavy one still runs. Decided locally in flowd from the sandbox's own
// cgroup, so it needs neither Flow nor a round trip; it never fails a call: at the longest wait, it admits. Which
// commands are heavy is learnt from the CPU time their runs used, per command of a chain; whole-suite checks are
// listed until measured. Owner: flowd runtime.
package gate
