# Flow

Flow is a self-hosted software factory: coding agents take a task from the plan to the deploy, and the owner steers them from the browser. Several models share the work, Claude Code and OpenCode run side by side in a sandbox on a Linux server, and an orchestrated build ships on the owner's go.

Flow is built for a time when developers hardly ever look at code. The owner decides on the plan and on the result; what a reviewer used to catch by reading the diff is caught by other models, the repository's gate and a check against the spec. The diff is still there, one click away.

Flow is built to spec for one person's needs: one owner, one server, one workflow. It is not a general-purpose product.

![One task from plan to deploy: a second model objects to the plan, the owner approves version 2, two builders work at the same time, a review sends three findings back, the acceptance check and the gate pass, and on the owner's go the change is merged, released and deployed](docs/images/run.webp)

## Why Flow

- **Agents stay off the personal machine.** They work in a sandbox on a server: no access to personal files, keys, browser sessions or the home network.
- **Egress under control.** Switched on, all of the sandbox's traffic goes through Flow's proxy: every host lands in a log, and the owner decides which ones the agents may reach, down to asking for each new one.
- **Work keeps going.** Laptop closed, browser closed: the agents carry on. Flow is a web app behind single sign-on, reachable from the desktop and the phone without a VPN.
- **Free choice of model.** Agent and model are picked per job, and the whole history stays.

## The software factory

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/factory-dark.svg">
  <img alt="An orchestrated task from idea to deploy: the owner's idea goes to a spec session for a mock, a plan and a plan check; from the approved spec the orchestrator briefs builders unit by unit and commits their work; an inspector reviews the whole change, and the result is checked against the spec; gate, merge, release and deploy follow on the owner's go, while Flow stamps every step and guards the merge." src="docs/images/factory.svg">
</picture>

An orchestrated task passes four stations:

- **Planning.** A spec session reads the code, asks, and writes the plan, with a UI mock when it needs one. Other models read the plan first and object; what holds is worked in. The owner approves the result.
- **Workshop.** An orchestrator cuts the spec into units, briefs a builder for each, checks the results and commits them. Units that do not touch each other are built at the same time. The builders are Claude subagents, or cheaper DeepSeek or MiMo sessions through OpenCode.
- **Inspection.** An inspector reviews the whole change once, and its findings go back to the workshop as one brief. Then a fresh pair of eyes checks the result against each acceptance criterion of the spec.
- **Shipping.** Merge, release and deploy run on the owner's go; one control says how far it reaches.

Planning up close: another model objects, the plan is revised, the owner approves it.

![A spec session: another model reads version 1 and objects, one objection opens with its reason, version 2 marks what changed, the owner approves it and picks how it is built](docs/images/spec.webp)

Flow stamps each step from what it saw, not from what the agent says. In an orchestrated build a merge guard refuses the merge while the code review or the repository's gate is missing; the owner can let a single commit through. The acceptance check is a model's judgement: it informs the owner and never holds the merge.

Not every task needs the factory. With one model a build is one plain conversation, started from a spec or straight from a message: no stations and no merge guard, the owner asks for the review, the merge and the release in the chat.

## What else it does

- **Sessions side by side**, each with its own agent, model and effort, and its own worktrees. One session can span several repositories.
- **Previews and a terminal.** A dev server the agent starts is reachable under its own address, and the sandbox has a terminal in the browser.
- **GitHub and deploys.** Agents push branches and open pull requests through a GitHub App in the owner's name. Released images are deployed to registered servers; the deploy token never enters the sandbox.
- **Unattended work.** Schedules run prompts on their own. Switched on, Flow takes findings from a vulnerability scanner and fixes them without asking, from the version bump to the merge, and on to release and deploy where the project allows it.
- **Flow chat.** One chat across all projects and about Flow itself. It proposes, the owner applies.
- **Usage.** Tokens and API cost per model, project, session and day.
- **On the go.** Installable as an app, with push notifications when an agent needs the owner or is done.

## Run it

Flow needs a Debian 13 host with Docker, Traefik in front of it, an OIDC provider and a Claude credential. Private repositories, pushes and pull requests need a GitHub App, plan checks by other models and the cheaper builders a key for those models. [INSTALL.md](INSTALL.md) is the short path to the first session, [docs/deploy.md](docs/deploy.md) has every setting. The egress proxy and its firewall lock are off at first; [Sandbox egress](docs/deploy.md#sandbox-egress) says how to switch them on.

## How it is built

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/architecture-dark.svg">
  <img alt="The browser talks to the Flow server; the server drives flowd in the Incus sandbox, where each session runs Claude Code or OpenCode; with the egress lock on, the sandbox reaches the internet only through Flow's egress proxy; Flow deploys to deploy servers." src="docs/images/architecture.svg">
</picture>

The diagram shows Flow with the egress proxy and its lock switched on.

- **One sandbox for all projects.** With a single owner, walls between projects would add little. The boundary that counts is between the sandbox and the server.
- **An Incus system container instead of a plain Docker container.** It offers Docker, systemd and root inside the sandbox without root rights on the server. Plain Docker would need `--privileged` or the server's Docker socket for that.
- **Egress locked by the host.** With the lock on, a firewall policy on the host refuses everything that does not go through Flow's proxy.
- **Every session runs as its own systemd unit.** Restarting Flow, the supervisor or the browser does not interrupt a running turn.
- **One event model for all agents.** A small sidecar translates Claude's output, a Go adapter translates OpenCode's. The UI reads one event model, whatever the agent.

Details: [docs/architecture.md](docs/architecture.md), [docs/events.md](docs/events.md), [docs/network.md](docs/network.md), [docs/auth.md](docs/auth.md).
