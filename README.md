# Flow

Flow is a coding environment where AI agents do the work and are steered from the browser. Claude Code and OpenCode run side by side in a sandbox on a self-hosted Linux server, a cloud environment of its own, reachable from the desktop or the phone. It is built for agents first, not around an editor: an ADE, an agentic development environment.

Flow is built to spec for one person's needs: one owner, one server, one workflow. Other people have other needs, so this is not a general-purpose product. Above all, it is a software factory: a task passes planning, workshop, inspection and shipping, staffed by several models, and ships on the owner's go.

![The factory view of an orchestrated build: every step with its model and cost, the orchestrator's latest word, and the merge waiting for the owner's go](docs/images/flow.png)

## Why Flow

- **Agents stay off the personal machine.** They work in a sandbox on a server, not on the laptop: no access to personal files, keys, browser sessions or the home network, and whatever they download or run stays in the sandbox.
- **Egress under control.** Agents cannot send anything out unseen: all of the sandbox's egress goes through Flow's proxy, every host lands in a log, and the owner decides which ones the agents may reach, down to asking for each new one.
- **Reachable from anywhere, no VPN.** A web app behind single sign-on, phone included; nothing at home has to be opened up.
- **Free choice of provider.** Agent and model are picked per job, and the whole history stays.
- **Always ready.** Every project is set up and the sandbox is always warm.
- **Work keeps going.** Laptop closed, browser closed: the agents carry on, and everything is still there later.
- **Extensible at will.** Whatever is missing gets built in.
- As of late 2026, hardly any usable tools orchestrate several models and agents in a cloud environment.

## The software factory

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/factory-dark.svg">
  <img alt="An orchestrated task from idea to deploy: the owner's idea goes to a spec session for a mock, a plan and a plan check; from the approved spec the orchestrator briefs builders unit by unit and commits their work; an inspector reviews the whole change, and the result is checked against the spec; gate, merge, release and deploy follow on the owner's go, while Flow stamps every step and guards the merge." src="docs/images/factory.svg">
</picture>

An orchestrated task passes four stations, and Flow keeps track of each step.

- **Planning.** A spec session reads the code and asks, writes a UI mock when the spec needs one, then the plan. Other models read the plan before the owner does, each in a session of its own, and object; what holds is worked in. A spec session commits nothing. The plan opens as a page of its own, with what changed since the last version marked and the reviewers' objections beside it. Approved by the owner, it is a ready spec.
- **Workshop.** A build starts from a ready spec or straight from a message. With one model it is one plain conversation without stations: the session builds, and the owner asks for a review, the merge and the release in the chat. Orchestrated, which takes a ready spec, an orchestrator cuts the spec into units, briefs a builder per unit, checks each result and commits it. Units that do not touch each other are built at the same time. The builders are Claude subagents, or cheaper DeepSeek or MiMo sessions through OpenCode; they never commit.
- **Inspection.** In an orchestrated build an inspector reviews the whole change once; its findings go back to the workshop as one brief. Then a fresh pair of eyes checks the result against the spec's acceptance criteria, one by one; what is not met goes back once, and the owner sees every criterion with its evidence before the merge.
- **Shipping.** Merge, release and deploy run on the owner's go; one control says how far it reaches.

Flow stamps each step from what it saw, not from what the agent says. An orchestrated build opens as the factory view: the whole run step by step, who did what at which cost, and what waits on the owner; the conversation with the orchestrator is one click away. In such a build a merge guard refuses the merge while the code review or the repository's gate is missing; the owner can let a single commit through. The acceptance check is a model's judgement: it informs the owner and never holds the merge.

![A spec session: the checked plan waits for the owner's approval, the reviewer's objections beside it](docs/images/spec.png)

## What it does

- **Sessions side by side.** Agent, model and effort per session. Follow-up messages queue up, files can be attached, a running turn can be interrupted, plan and auto mode can be switched mid-session.
- **Spec or build.** A new session either plans or writes code. A build and its specs stand as one group in the sidebar, their cost counted together.
- **A readable timeline.** Tool calls fold away, and a live row shows what the agent is doing right now. Questions, plans, permission and secret requests appear as cards, answered right in the timeline.
- **Projects with several repositories.** A session can span a backend and a frontend repository at once, each in its own worktree on the same branch. Diffs and pull requests are visible per session.
- **GitHub as the owner.** Through a GitHub App the agents clone private repositories, push branches and open pull requests in the owner's name.
- **Egress control.** All of the sandbox's internet traffic goes through Flow's proxy. Every host shows in a log; hosts are allowed or blocked by rule, and in ask mode an unknown host waits for the owner's answer in a banner. A firewall lock on the server makes the proxy the sandbox's only way out.
- **Deploys.** Deploy servers running ship's deploy agent are registered once; the orchestrator deploys a released image to the services of its own project. A release that does not run yet shows on the project and on its session, and the owner deploys it with a click. The token never enters the sandbox.
- **Preview of dev servers.** Whatever the agent starts in the sandbox is reachable under its own address, and so are the files a session produced; the agent can read what the preview received.
- **A terminal in the browser** for direct access to the sandbox.
- **Schedules.** Prompts that run on their own, with the interval written in plain words ("once a day, early in the morning").
- **Signals.** A vulnerability scanner reports a finding, and Flow fixes it unattended: one session per affected repository, from the version bump to the merge, and on to release and deploy where the project allows it.
- **MCP servers.** Entered once in the settings, switched on per project.
- **Flow chat.** One chat across all projects and about Flow itself. It reads the code, the archived sessions and Flow's own state, and can answer with a diagram. It changes nothing itself: it proposes, say, archiving all finished sessions, and the owner applies it with a click.
- **Titles and recaps.** A small helper model names sessions and keeps a short recap of each, every 15 minutes while a turn runs long.
- **Usage.** Tokens and API cost per model, project, session and day, and the agents' working time apart from the time spent waiting for the owner.
- **A sandbox that updates itself.** When a new base image is out, the sandbox rebuilds on its own; a switch in the settings turns that off.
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
