# Flow

Flow is a coding environment where AI agents do the work and are steered from the browser. Claude Code and OpenCode run side by side in a sandbox on a Linux server, reachable from the desktop or the phone. It is built for agents first, not around an editor: an ADE, an agentic development environment.

Flow is built to spec for one person's needs: one owner, one server, one workflow. Other people have other needs, so this is not a general-purpose product. Above all, it is the base for growing into a software factory.

![Flow with a few projects and sessions](docs/images/flow.png)

## Why Flow

- **Free choice of provider.** Agent and model are picked per job, and the whole history stays.
- **Always ready.** Every project is set up and the sandbox is always warm.
- **Work keeps going.** Laptop closed, browser closed: the agents carry on, and everything is still there later.
- **The private machine stays private.** Agents work in the sandbox, away from personal files and from anything they download or run.
- **Reachable from anywhere.** A web app, phone included, with no VPN into a home machine.
- **Extensible at will.** Whatever is missing gets built in.
- As of late 2026, hardly any usable tools orchestrate several models and agents in the cloud.

## What it does

- **Sessions side by side.** Agent, model and effort per session. Follow-up messages queue up, files can be attached, a running turn can be interrupted, plan and auto mode can be switched mid-session.
- **A readable timeline.** Tool calls fold away, and a live row shows what the agent is doing right now. Questions, plans, permission and secret requests appear as cards, answered right in the timeline.
- **Projects with several repositories.** A session can span a backend and a frontend repository at once, each in its own worktree on the same branch. Diffs and pull requests are visible per session.
- **Preview of dev servers.** Whatever the agent starts in the sandbox is reachable under its own subdomain, and the agent can read what the preview received.
- **A terminal in the browser** for direct access to the sandbox.
- **On the go.** Installable as an app, push notifications when an agent needs attention or is done, a layout for the phone.
- **Secrets on request.** An agent can ask for a key; it is entered in the UI, masked in the log and gone when the session stops.

## How it is built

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

- **One sandbox for all projects.** With a single owner, walls between projects would add little. The boundary that counts is between the sandbox and the server.
- **An Incus system container instead of a plain Docker container.** It offers Docker, systemd and root inside the sandbox without root rights on the server. Plain Docker would need `--privileged` or the server's Docker socket for that. Inside the sandbox, Docker runs rootless and the agent as an unprivileged user.
- **Every session runs as its own systemd unit.** Restarting Flow, the supervisor or the browser does not interrupt a running turn, and a build that runs out of memory only takes itself down.
- **One event model for all agents.** A small sidecar translates Claude's output, a Go adapter translates OpenCode's; queueing and ordering live in tested Go code. The UI reads one event model, whatever the agent.
- **Simple, resumable streams.** HTTP and server-sent events between the parts, a WebSocket only for terminal bytes; after a dropped connection the stream picks up where it left off.

Details: [docs/architecture.md](docs/architecture.md), [docs/events.md](docs/events.md), [docs/auth.md](docs/auth.md).
