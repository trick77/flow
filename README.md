# Flow

Flow is a coding environment where AI agents do the work and are steered from the browser. Claude Code and OpenCode run side by side in a sandbox on a self-hosted Linux server, a cloud environment of its own, reachable from the desktop or the phone. It is built for agents first, not around an editor: an ADE, an agentic development environment.

Flow is built to spec for one person's needs: one owner, one server, one workflow. Other people have other needs, so this is not a general-purpose product. Above all, it is the base for growing into a software factory.

![Flow with a few projects and sessions](docs/images/flow.png)

## Why Flow

- **Agents stay off the personal machine.** They work in a sandbox on a server, not on the laptop: no access to personal files, keys, browser sessions or the home network, and whatever they download or run stays in the sandbox.
- **Egress under control.** Agents cannot send anything out unseen: all of the sandbox's egress goes through Flow's proxy, every host lands in a log, and the owner decides which ones the agents may reach, down to asking for each new one.
- **Reachable from anywhere, no VPN.** A web app behind single sign-on, phone included; nothing at home has to be opened up.
- **Free choice of provider.** Agent and model are picked per job, and the whole history stays.
- **Always ready.** Every project is set up and the sandbox is always warm.
- **Work keeps going.** Laptop closed, browser closed: the agents carry on, and everything is still there later.
- **Extensible at will.** Whatever is missing gets built in.
- As of late 2026, hardly any usable tools orchestrate several models and agents in a cloud environment.

## What it does

- **Sessions side by side.** Agent, model and effort per session. Follow-up messages queue up, files can be attached, a running turn can be interrupted, plan and auto mode can be switched mid-session.
- **Orchestrated sessions.** An orchestrator plans, briefs and checks; the code is written by implementers on other models: Claude only, or mixed with DeepSeek or MiMo through OpenCode. A plan reviewer checks the plan, a code review checks the result.
- **A course from plan to deploy.** An orchestrated task runs through fixed stations: mock, plan, plan check, units, review, gate, merge, release, deploy. Flow stamps each step from what it saw, not from what the agent says, and refuses the merge while one is missing. The session page shows the work grouped by station.
- **A readable timeline.** Tool calls fold away, and a live row shows what the agent is doing right now. Questions, plans, permission and secret requests appear as cards, answered right in the timeline.
- **Projects with several repositories.** A session can span a backend and a frontend repository at once, each in its own worktree on the same branch. Diffs and pull requests are visible per session.
- **GitHub as the owner.** Through a GitHub App the agents clone private repositories, push branches and open pull requests in the owner's name.
- **Egress control.** All of the sandbox's internet traffic goes through Flow's proxy. Every host shows in a log; hosts are allowed or blocked by rule, and in ask mode an unknown host waits for the owner's answer in a banner. A firewall lock on the server makes the proxy the sandbox's only way out.
- **Deploys.** Deploy servers running ship's deploy agent are registered once; the orchestrator deploys a released image to the services of its own project. The token never enters the sandbox.
- **Preview of dev servers.** Whatever the agent starts in the sandbox is reachable under its own address, and so are the files a session produced; the agent can read what the preview received.
- **A terminal in the browser** for direct access to the sandbox.
- **Schedules.** Prompts that run on their own, with the interval written in plain words ("once a day, early in the morning").
- **Titles and recaps.** An optional small helper model names sessions and keeps a short recap of each.
- **Usage.** Tokens and API cost per model, session and day.
- **On the go.** Installable as an app, push notifications when an agent needs attention or is done, a layout for the phone.
- **Secrets on request.** An agent can ask for a key; it is entered in the UI, masked in the log and gone when the session stops.

## How it is built

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/architecture-dark.svg">
  <img alt="The browser talks to the Flow server; the server drives flowd in the Incus sandbox, where each session runs Claude Code or OpenCode; the sandbox reaches the internet only through Flow's egress proxy, and Flow deploys to deploy servers." src="docs/images/architecture.svg">
</picture>

- **One sandbox for all projects.** With a single owner, walls between projects would add little. The boundary that counts is between the sandbox and the server.
- **An Incus system container instead of a plain Docker container.** It offers Docker, systemd and root inside the sandbox without root rights on the server. Plain Docker would need `--privileged` or the server's Docker socket for that. Inside the sandbox, Docker runs rootless and the agent as an unprivileged user.
- **Egress through Flow, locked by the host.** flowd sends the sandbox's DNS and connections to Flow's proxy, which decides per host and refuses the server's own networks; a firewall policy on the host drops everything else.
- **Every session runs as its own systemd unit.** Restarting Flow, the supervisor or the browser does not interrupt a running turn, and a build that runs out of memory only takes itself down.
- **One event model for all agents.** A small sidecar translates Claude's output, a Go adapter translates OpenCode's; queueing and ordering live in tested Go code. The UI reads one event model, whatever the agent.
- **Simple, resumable streams.** HTTP and server-sent events between the parts, a WebSocket only for terminal bytes; after a dropped connection the stream picks up where it left off.

Details: [docs/architecture.md](docs/architecture.md), [docs/events.md](docs/events.md), [docs/auth.md](docs/auth.md), [docs/deploy.md](docs/deploy.md).
