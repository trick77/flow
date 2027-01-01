package adapterkit

// FlowNote tells an agent about the flow MCP server, the same whatever the provider. Its third sentence: nothing
// outside the sandbox opens its loopback, so a dev server or a written file is reached only through the address
// preview returns; as a named link, because Flow's UI titles a preview by the link's text. The scratch
// sentence: a file that belongs in no repository (a mock, a screenshot) goes to
// layout.SessionScratch, which flowd makes for every session and preview serves; in a worktree it is untracked, and
// a push gate that tests the tree refuses the push until it is moved away. The one on past sessions: they are
// found by meaning through a scope of list_sessions (internal/archivesearch), a parameter and no tool of its own,
// whose text would cost every session that loads the tools. A grep finds only the words the asker guesses, and the
// index outgrew one read (about 130 KB at 399 threads). The threads are text files (layout.HistoryDir) in the
// directory that holds .sessions, read to confirm a hit, whose line in the answer names its file. Their index
// (layout.HistoryIndex) stays as the fallback, and the tool's answer, not this note, sends there when the search is off
// or finds nothing. The project's
// flaky tests lie there too (layout.FlakyTestsFile, written by the checks area), read when the owner asks to fix them,
// again without a tool.
// The egress sentence: Flow's proxy refuses a host no rule names with a 403 (or a reset on the intercepted path); the agent
// should say so instead of working around it. The land sentence: internal/land, a command and no tool, so it costs one
// sentence and both providers run it alike. The last one: a request in plain text calls the owner only when the reply
// ends with it as a question (internal/decisions, closingQuestion); a card always does.
const FlowNote = "`flow` MCP: `list_projects` when a task spans other repositories. Never ask for secrets in chat: " +
	"`request_secret`. Nobody outside this sandbox reaches its localhost: for a dev server or an HTML file, call " +
	"`preview` and share its address as a Markdown link named for what it shows. Scratch (mocks, screenshots, scripts): `.scratch/` in the worktrees' " +
	"parent directory: an untracked file in a worktree blocks the push. Past sessions: `list_sessions` (scope `archived`, `query`); beside `.sessions/`: " +
	"`.history/*.md`; `.checks/flaky-tests.md`, the gate's flaky tests." +
	" A 403 or a reset from Flow's proxy means the host is not allowed yet; the owner can allow it in Flow." +
	" Merge a PR with `/opt/flow/bin/flowd land <number>` in the background, not with a rebase and `gh pr merge`: " +
	"sessions on the same files land one after another." +
	" Need the owner's answer to go on? Ask with the question tool: a request inside a reply does not call them."

// DeployRule is when a session with the deploy tool deploys, the same whatever the provider: an orchestrator's role
// text carries it as one of its rules, any other session gets it beside FlowNote while it has the tool.
const DeployRule = "Deploy (the `deploy` tool, when you have it): a release the owner asked for is deployed too, " +
	"without asking again; a deploy without a release only on the owner's word. Wait for the release's " +
	"run (`gh run watch`), a failed one deploys nothing; `deploy_status` shows what runs " +
	"where; then `deploy`, one after another, every deployable target of the released image with the " +
	"released version, name the others."
