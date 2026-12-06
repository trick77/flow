# Flow

A sandboxed, provider-independent coding environment: an agent-first IDE, or ADE. Claude Code and OpenCode sessions run in a sandbox on my own Linux server; I drive them from the browser, on the desktop or on my phone.

Flow is built to spec for my needs: one owner, my server, my workflow. Other people have other needs; this is not a general-purpose product. Above all it is the base I am extending into a software factory.

![Flow with a few projects and sessions](docs/images/flow.png)

## Why

- **No provider lock-in.** I switch to whichever agent and model I want and keep the whole history.
- **Always ready.** Every project is set up, the sandbox is always warm.
- **Sessions keep running** with the laptop and the browser closed.
- **Agents stay off my private machine.** They cannot read personal files that are none of their business, and nothing they download or run touches my Mac.
- **No VPN** into a private machine to reach the coding environment: the web app works from anywhere, phone included.
- **Extensible at will.** It is my code; whatever I need gets built in.
- As of late 2026 there are hardly any usable meta-harnesses that offer cloud-based multi-model orchestration.

## Features

**Sessions**
- Claude Code (Agent SDK) and OpenCode behind one provider-neutral event model.
- Per session: agent, model, effort, Claude auth (subscription token, subscription login or API key), plan or auto mode.
- Message queue with send-now and interrupt, attachments, context meter.
- Titles and recaps from a separate, cheap helper model.
- Scheduled agent work (`/loop`, wakeups) is shown and keeps the session alive.

**Timeline**
- Tool steps fold away; a live row shows what the agent is doing.
- Permission, question, plan, secret and preview cards answered in the browser.
- Unknown events and tools show up as generic rows.

**Projects and git**
- A project is a group of repositories. Each session gets a worktree per repository on its freshly fetched default branch, same branch name in all of them.
- Per-repository `.flow/setup.sh`, setup steps visible and retryable.
- Own GitHub App: the sandbox only ever holds an 8-hour token, renewed through the supervisor.
- Diff panel per repository and the session's pull requests.

**In the sandbox**
- Preview of dev servers through a wildcard domain (`flow-<id>-<port>.<domain>`): ticketed, cookies and auth headers stripped. The agent reads the preview's request log through a tool.
- Terminal in the browser; its scrollback survives restarts.
- MCP tools for the agents: list projects, ask me for a secret (masked in the log, gone when the session stops), read the preview.

**Anywhere**
- Installable PWA, mobile layout, Web Push per event kind (needs me, turn done, turn failed, something outside a session broke).
- Sidebar grouped by state or project, search over titles, branches and recaps.
- OIDC login for exactly one account, read-only API tokens.
- Sandbox controls (start, stop, rebuild, setup log, journal), agent versions with an outdated marker, server log.
- My agent config repository is synced into the sandbox at session start.

## Architecture

```
browser ── HTTPS/SSE ──► flow (Go, embedded React UI, SQLite)
                           │  HTTP + SSE, WebSocket for terminal bytes
                           ▼
              Incus system container (the sandbox)
                flowd (supervisor)
                  ├─ session host per session (Go) ── sidecar (Node, Claude Agent SDK)
                  │                                └─ opencode serve
                  └─ terminals, jobs, dev servers
```

- **One sandbox for all projects.** One owner on a dedicated host; a shared home with logins, transcripts and hooks already made per-project isolation void. The boundary that matters is sandbox versus host and Flow. A work volume makes a rebuild a restart.
- **Incus system container, not plain Docker.** Docker inside, root mapped to an unprivileged host uid, systemd inside, all at once. Plain Docker gets that only with `--privileged` or the host's Docker socket, both root on the host.
- **Every long-lived process is a transient systemd unit; one Go session host per session is the only writer of its event log.** Flow, flowd and browser restarts do not kill a turn, and an oversized build kills only itself, not the session.
- **The sidecar only translates.** Sequence numbers, queue and idempotency live in tested Go; the UI knows one event model, whatever the provider.
- **HTTP + SSE between Flow and flowd, WebSocket only for terminal bytes, Flow always dials.** Ordered, resumable streams on the standard library.
- **MCP over stdio (`flowd mcp`).** Survives flowd restarts, needs no port, and the same tool list in every session keeps the prompt cache stable.
- **Credentials go through flowd, pushed.** The git helper asks flowd on every use, so a renewed token is picked up at once.

Details: [docs/architecture.md](docs/architecture.md), [docs/events.md](docs/events.md).
