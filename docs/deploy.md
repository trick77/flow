# Deploying Flow

Flow runs as one container (`compose.yaml`, uid 65532, distroless) on a host prepared by `deploy/host-setup.sh`,
behind the host's existing Traefik, signing the owner in through an existing OIDC provider. Everything below runs
as root on the host, from a checkout of this repository.

## Prerequisites

- Debian 13 (systemd, cgroup v2), Docker with Compose 2.24+, firewalld, mikefarah's yq (v4) on the host (the sandbox
  base image build reads the published manifest key with it; Debian's own yq does not work); the rest
  `deploy/host-setup.sh` checks in its preflight (header of that file).
- Traefik with the Docker provider, an entrypoint `websecure`, a certificate for Flow's host name (whichever
  Traefik serves for it: its own wildcard, a file provider's; Flow's router names no certresolver), and an
  external Docker network Traefik reaches containers on (`PROXY_NETWORK`, default `traefik`; it may have IPv6).
- An OIDC provider reachable from inside Flow's container at its issuer URL.
- A DNS name for Flow (`PUBLIC_FQDN`, e.g. `flow.example.com`) pointing at Traefik.

## Sizing a dedicated host

For a host that runs Flow and nothing else, e.g. 4 cores / 8 threads, 32 GB RAM, two NVMe drives of about 450 GB.
The host scripts never format, wipe or mount a disk: the layout is the installer's and the owner's.

**One root filesystem (the usual layout).** Installer partitioning: `/` ext4 on a software RAID 1 (md) across both
drives, about 418 GB, nothing else to spare. The sandbox's storage pool is then a `dir` pool: a directory under
Incus' storage directory (`/var/lib/incus/storage-pools/`) on `/`. There is no size to pick: the sandbox shares the
free space of `/`, and the md RAID below mirrors it like everything else on `/`. No btrfs checksums there.

```sh
sh deploy/host-setup.sh --dry-run
sh deploy/host-setup.sh
```

A pool made earlier, a btrfs loop file included, keeps working: the setup does not touch an existing pool.
`POOL_SIZE` and `POOL_DRIVER` are gone; a run that still sets either refuses before any change.

Known gap: a dir pool has no size limit. The sandbox's Docker images, build caches and worktrees can grow until `/`
is full, and then the host's Docker, Flow's database and journald fail with it. The janitor prunes old flowd
releases, Docker's unused images and build cache, stopped containers outside a live session's directory whose
Compose directory is gone or that ended 14 days ago, networks no container (stopped ones included) was attached to
for 14 days, and named volumes outside a live session no container referenced and nobody read or wrote for 14 days every
`BACKEND_JANITOR_HOURS`, and empties a Go, lint or npm build cache grown past `BACKEND_JANITOR_CACHE_GB` while nothing
runs in the sandbox; systemd-tmpfiles ages `/tmp` and `/var/tmp` (7 and 14 days, from the image built with it and a
sandbox rebuilt on that). What stays unbounded is the work of live sessions (worktrees, logs) and running containers. An archived session's
log and attachments go once its final recap pass closed (an archive made without recaps closes it at once; one
left open by an earlier run keeps its log until a recap pass closes it); a session another one started (a plan check,
an implementer) keeps its log, ended or not, until its own final recap pass closed (without recaps an open one does not hold it) and the starting session's log
went, so a long-lived lead piles up its children's logs. Up to 50 per sweep, retried at every sandbox start and
every 10 minutes while it is warm; a flowd too old for that keeps them until it is updated. Where that matters, give the pool a partition of its own with `POOL_PATH` (below), which caps it at the
partition's size. Watch `/` with the host's usual disk monitoring.

**A partition of its own (the alternative).** On a host with spare partitions the pool can live on a btrfs
filesystem the owner makes and mounts himself, named with `POOL_PATH` (its mount point, or an empty directory on
it). Why btrfs: it gives the mirror with checksums on the server (RAID 1 below); nothing at runtime depends on a
btrfs feature (no clone, snapshot or quota). For a mirror across two partitions, e.g.:

```sh
mkfs.btrfs -L flow-pool -d raid1 -m raid1 /dev/nvme0n1p3 /dev/nvme1n1p3
mkdir -p /srv/flow-pool
# /etc/fstab, by the filesystem's UUID (blkid -s UUID -o value /dev/nvme0n1p3):
UUID=<uuid>  /srv/flow-pool  btrfs  user_subvol_rm_allowed,nofail  0  0
```

`user_subvol_rm_allowed` is what Incus mounts its own btrfs pools with (`btrfs.mount_options`, default
`user_subvol_rm_allowed`: [Incus btrfs driver](https://linuxcontainers.org/incus/docs/main/reference/storage_btrfs/)):
it lets unprivileged containers delete the subvolumes they create. For a filesystem given by path Incus mounts
nothing, so the fstab line has to carry it. Then `mount /srv/flow-pool` and
`POOL_PATH=/srv/flow-pool sh deploy/host-setup.sh`, which runs `incus storage create <pool> btrfs
source=/srv/flow-pool` (the existing-filesystem example of Incus' storage pool how-to). It refuses, before any
change, a path that does not exist, is no directory, is not on btrfs, lies on a root filesystem that is not btrfs,
or is not empty; a re-run with the same path changes nothing, another path is refused. `POOL_PATH` is needed on
the first run only: later runs read it from the setup's manifest. To give up a recorded path (the first run
failed before the pool existed, say), delete the `pool-path` line from the manifest
(`/var/lib/flow-host/host-setup/manifest`, under `STATE_DIR`) before running it again. The teardown deletes only
the pool (refused while the sandbox or its volumes use it); the filesystem, its mount and the fstab line stay.

A drive missing at boot: btrfs RAID 1 does not mount degraded unless told, so the mount fails; `nofail` lets the boot
go on, and the pool is unavailable with the sandbox stopped. Recovery, by hand (`btrfs filesystem show` lists the
missing devid):

```sh
mount -o degraded,user_subvol_rm_allowed /dev/nvme0n1p3 /srv/flow-pool
btrfs replace start <missing devid> /dev/nvme1n1p3 /srv/flow-pool
btrfs balance start -dconvert=raid1,soft -mconvert=raid1,soft /srv/flow-pool
```

The balance converts what was written as single copies while degraded. Nothing mounts degraded automatically: a
silently degraded pool would lose data with the next drive. Not measured: how Incus behaves while the path is an
empty directory on `/` (the mount failed); the setup refuses to run then (not btrfs).

Settings in `.env` for this host:

| Setting | Value |
|---|---|
| `BACKEND_SANDBOX_MEMORY_RESERVE_MIB` | default `4096` (the sandbox gets the host's RAM less 4 GiB for the host, Docker and Flow) |
| `BACKEND_SANDBOX_CPUS` | `0` (all of the host's threads but the reserved ones) |
| `BACKEND_SANDBOX_RESERVED_CPUS` | `1` (the host's lowest thread stays the host's; 0: no reserve) |
| `BACKEND_SANDBOX_PROCESSES` | default `32768` (the sandbox's process limit, inner Docker containers included; 0: off; at least `BACKEND_SESSION_TASKS_MAX` plus 1024; needs a session bound; reaches a running sandbox at Flow's next bring-up of it (a Flow restart does one), without a sandbox restart; a value below the sandbox's current process count waits for its next start) |

Measured: an idle session uses about 0.25 GiB and a full project check peaks near 4 GiB, so the sandbox's limit
holds many idle sessions and several builds; builds are not CPU-capped, parallel builds share the host's threads.

## 1. Host setup

```sh
sh deploy/host-setup.sh --dry-run
sh deploy/host-setup.sh
```

Creates the sandbox network (`flow` on `flowbr0`), the firewall policies, the Incus project `flow`, Incus' API on
the sandbox network's gateway (`172.30.0.1:8443`, `INCUS_LISTEN`) and Flow's restricted client certificate in
`/etc/flow-host/incus` (`CERT_DIR`), owned by 65532 so the container can read it. Only Flow's container, at its
static address on the sandbox network (`CONTAINER_ADDRESS`, default `172.30.1.2`, set in `compose.yaml`), reaches
the API; every other container is refused (firewalld policy `flow-sb-incus`). The sandbox has no IPv6: the unit
`flow-sandbox-ipv6.service` keeps the nftables table `bridge flow_sandbox` (drops every IPv6 or VLAN-tagged frame on `flowbr0`)
and `disable_ipv6` on the bridge; other Docker networks, an IPv6 one for Traefik included, are not touched, and
the preflight lists those with IPv6. A host set up before that (its `flow-sb-host` carries
`rule family="ipv6" source address="::/0" reject`): run the setup again; it loads the table and the sysctl first,
then removes that rule. Settings changed here
(`BACKEND_SANDBOX_*`, `BACKEND_INCUS_POOL`, `BACKEND_INCUS_PROJECT`, `INCUS_LISTEN`, `CONTAINER_ADDRESS`,
`EGRESS_ADDRESS`, `CERT_DIR` (in `.env`: `INCUS_CERT_DIR`), `DOCKER_NETWORK`) must reach `.env` too (step 3). The pool's place: `POOL_PATH`
("Sizing a dedicated host"). A host set up before the listen address moved to the gateway: run it again, then `.env`'s `BACKEND_INCUS_URL` is `https://<INCUS_LISTEN>`, and `docker compose up -d`
makes a running Flow container again with its static address (until then the firewall refuses its Incus calls).
It also installs the service `flow-sandbox-image.service` and the timer `flow-sandbox-image.timer` (only the timer
is enabled): the daily sandbox base image build (section 2).

## 2. Sandbox base image

```sh
sh deploy/sandbox-image.sh
```

Builds the base image and publishes it as `flow-base` (`BACKEND_SANDBOX_IMAGE`). It pulls the checkout first
(fast-forward only, as the checkout's owner) and stops when that fails; `PULL=0` builds what is checked out. Takes
a while the first time; later runs fetch only what changed from the download cache, the custom volume
`flow-image-cache` in the pool (`incus storage volume delete <pool> flow-image-cache` empties it).

host-setup.sh installs the timer `flow-sandbox-image.timer`: daily at 04:00 host time (up to 30 min random delay,
caught up after downtime) it pulls the checkout host-setup.sh ran from and builds its `deploy/image/`, with the
settings host-setup.sh ran with (the ones the build uses go into the unit): after changing them, run host-setup.sh
again with the same variables. Every run builds (minutes, most of it from the download cache) but publishes only
when the content manifest differs from the published image's; the key is the image property `user.flow.manifest`.
The build instance runs at a low soft CPU weight (`limits.cpu.allowance=10%`): an idle host builds as fast as
before, under load it yields CPU to the sandbox; I/O and the packing of the image at a publish (the Incus daemon's
work) are not slowed.
What counts: the hashes of `versions.sh`,
`provision.sh`, `check.sh` and `sandbox-image.sh`, the inventory's tool versions, every installed Debian package's
version (so security updates count) and the global npm tree. What does not: the skills
(they come with the next image that changes otherwise; a skill repository that fails leaves the last good copy); the
fingerprint of `images:debian/13`, new upstream daily (it would force a publish every day); base-image content that changes
without a package version change waits for the next real change. An unchanged run logs
`unchanged (manifest …), nothing published` and keeps the alias and its fingerprint, so no sandbox rebuild
follows; a run by hand skips an unchanged image too, `FORCE=1` publishes anyway. A second run during a build stops
with `another build is running`. The manifest is in `/usr/local/share/flow/manifest` in every sandbox and in
`/var/lib/flow-image/manifest` on the host (its diff is logged, only the property decides). A failed run is in the
journal (`systemctl status flow-sandbox-image`, `journalctl -u flow-sandbox-image`), the old alias stays. Switch
the daily build off with `systemctl disable --now flow-sandbox-image.timer`; host-setup.sh leaves a disabled timer
disabled, `systemctl enable --now flow-sandbox-image.timer` turns it on again. The timer's pull needs no TTY and no
agent: an https remote of the public repository needs no credentials, an ssh remote with a passphrase key fails.
mikefarah's yq (v4) is needed on the host (it reads the published key; Debian's own yq prints it with quotes and
would publish every run).

Trust: nothing the timer pulls runs on the host. The build runs root's copies of `sandbox-image.sh` and
`host-lib.sh` in `/usr/local/lib/flow`, made by host-setup.sh; from the pulled commit it takes only `deploy/image/`,
which runs in the builder, an unprivileged container like the sandbox. Why: the sandbox's agents hold a GitHub token
that can push to the tracked branch, and a push would be root on the host otherwise. New pins in `versions.sh`
arrive by themselves; uncommitted changes in the checkout do not (a copy that is no git checkout is built as is). A
changed `sandbox-image.sh` or `host-lib.sh` is
named in the journal and waits for the next `host-setup.sh`, the installed one goes on building. A run by hand, of
host-setup.sh too, does run the checkout's own scripts as root: look at what changed under `deploy/` first. A host
set up before the copies existed needs `host-setup.sh` once more, with the settings of its last run: until then its
timer pulls this version once and then refuses to build.

After a publish the running sandbox gets the new image by itself: it rebuilds onto it within minutes, once nothing
works (the auto-update switch in Settings, on by default), keeping the home and work volumes and losing the Docker
data inside. 04:00 only narrows the window in which a new image appears; the rebuild waits until no agent works,
background tasks and timers (a `/loop`) included; the owner's own Bash runs and dev servers do not hold it
(docs/projects.md). Rebuild by hand (Settings, or `POST /api/sandbox/rebuild`) stays possible and
applies it at once. The sandbox card shows the sandbox outdated meanwhile, at the latest after the janitor interval
(`BACKEND_JANITOR_HOURS`; with the janitor off at the next bring-up).

## 3. Settings

```sh
install -m 0600 deploy/flow.env.example .env
install -d -o 65532 -g 65532 -m 0700 data
```

Fill in `.env` (every setting is described there): `PUBLIC_FQDN`, the OIDC client (step 4), the owner's
subject or group, `BACKEND_SESSION_SECRET` (`openssl rand -hex 32`), `BACKEND_SEAL_KEY` (`openssl rand -base64 32`,
made once; a new key makes stored credentials unreadable), `PROXY_NETWORK` if Traefik's network is not `traefik`.
`./data` holds the database; it must belong to 65532 before the first start, or Docker makes it as root and Flow
cannot open its database.

## 4. OIDC client

Register Flow at the provider (details and claims: `docs/auth.md`):

| Field | Value |
|---|---|
| Client type | confidential (has a secret); authorization code flow with PKCE S256 |
| Redirect URI | `https://<PUBLIC_FQDN>/api/auth/callback`, exactly |
| Scopes | `openid profile email`, plus `groups` when `BACKEND_OIDC_ALLOWED_GROUP` is set |
| Token endpoint auth | `client_secret_basic` (tried first; `client_secret_post` also works) |
| Response type | `code` |

Client ID and secret go into `.env` (`BACKEND_OIDC_CLIENT_ID`, `BACKEND_OIDC_CLIENT_SECRET`), the issuer URL into
`BACKEND_OIDC_ISSUER`.

## 5. Start

```sh
docker compose up -d
docker compose ps
```

To build the image from this checkout instead of pulling it, run
`docker build -f backend/Containerfile -t ghcr.io/trick77/flow:latest .` before `docker compose up -d`. The container is
healthy within seconds; `docker compose logs flow` shows `OIDC sign-in` and `started`. Flow fails to start, and
says why, when a setting is missing or wrong, or when it cannot reach the provider's discovery document.

## 6. First sign-in

Open `https://<PUBLIC_FQDN>/` and sign in. Without a known subject: set only
`BACKEND_OIDC_ALLOWED_GROUP`, or a placeholder subject, sign in once, read `labels.sub` from the log line
`sign-in refused: not the configured owner` (`docker compose logs flow`), put it into
`BACKEND_OIDC_ALLOWED_SUBJECT` and `docker compose up -d` again.

## GitHub App

Private repositories, pushes and `gh` go through a GitHub App the owner registers once; agents then act as the
owner (commits and pull requests are the owner's). Without it only public repositories work. Register at
github.com → Settings → Developer settings → GitHub Apps → New GitHub App:

| Field | Value |
|---|---|
| GitHub App name | anything free, e.g. `flow-<your login>` |
| Homepage URL | `https://<PUBLIC_FQDN>` |
| Callback URL | empty; "Request user authorization (OAuth) during installation" off |
| Expire user authorization tokens | on (8-hour tokens, Flow renews them) |
| Enable Device Flow | on |
| Webhook | "Active" off, no URL |
| Repository permissions | Contents: read and write (clone, push branches); Pull requests: read and write (open and update pull requests); Workflows: read and write (edit `.github/workflows/`); Actions: read and write (read runs and logs; dispatch a workflow such as a release, but also re-run, cancel and delete runs, logs and artifacts); Metadata: read-only (implied). Nothing else, no Administration |
| Organization and account permissions | none |
| Where can this GitHub App be installed? | Only on this account |

An App registered with less (Actions was read-only before): raise the permission on the App's page, then accept the
request under Settings → Applications → Installed GitHub Apps → the App; until then a dispatch answers 403.
Settings → GitHub names any permission an installation lacks and links both pages. Reconnect only if agents still
get 403 after accepting.

Then on the App's page: Install App → your account → "Only select repositories", pick the repositories Flow may
reach (more can be added later; listGitHubRepos and new projects see them at once). Generate neither a client
secret nor a private key: Flow needs neither. Put the App's Client ID (`Iv23…`, not the numeric App ID) into
`.env` as `BACKEND_GITHUB_CLIENT_ID` and `docker compose up -d`; then Settings → GitHub → Connect in Flow, enter
the code on github.com/login/device. The authorization lasts six months from the last renewal; Flow renews it
every 8 hours while it runs. Disconnecting in Flow forgets the tokens; to revoke the authorization on GitHub too:
Settings → Applications → Authorized GitHub Apps.

## Helper model

Optional. A small model through llmwire (`github.com/trick77/toolkit/llmwire`), never through Anthropic, names a new
session with a short title, writes each session's recap and reads a schedule's "When" text. `BACKEND_HELPER_MODEL`
turns on all three; there is no separate switch. Without a model a session's title stays its first message's first
line, no session gets a recap, and a schedule's "When" cannot be read: none can be created or given another interval
(existing ones keep running).

| Setting | Value |
|---|---|
| `BACKEND_HELPER_MODEL` | an llmwire profile id, e.g. `glm-5.3-flash` (Z.ai, general pay-as-you-go host); empty: no helper model |
| `LLMWIRE_<PROVIDER>_API_KEY` | llmwire's own variable for the model's provider's API key, read by llmwire: `LLMWIRE_ZAI_API_KEY` (Z.ai), `LLMWIRE_MIMO_API_KEY`, `LLMWIRE_OPENAI_API_KEY` |

Flow's setting is only which model; host and key are llmwire's, the same variables as every other application on
llmwire. No URL: the model's llmwire profile names its provider and host (for `glm-5.3-flash` a general Z.ai key;
the Coding Plan host refuses other clients), and llmwire refuses a `LLMWIRE_<PROVIDER>_BASE_URL` for a provider whose
host it ships. The key is named after the provider, not the helper: a key set without a model is no fault. llmwire's
other variables apply too: `LLMWIRE_LITELLM_MODELS=glm-5.3-flash` with `LLMWIRE_LITELLM_BASE_URL` and
`LLMWIRE_LITELLM_API_KEY` sends the helper's calls to that LiteLLM gateway instead of Z.ai.

A model llmwire does not know, one that is not a chat model (an embeddings model), or one on Anthropic fails the
start, naming `BACKEND_HELPER_MODEL`. So does whatever llmwire refuses for the model, checked at start with or
without Incus: a missing key names its variable (`BACKEND_HELPER_MODEL: llmwire: model "glm-5.3-flash" needs
LLMWIRE_ZAI_API_KEY set in the environment (provider zai)`). The start-up log says `helper model on` with model, provider and the key's variable (never the key)
once the helper is attached to the sessions, `helper model off` without a model, or `helper model not used` without
Incus; llmwire adds its own `llmwire client` line with the host.

What leaves the server, always with Flow's fixed instruction, to that provider (or the gateway):
- Title: the first 2000 characters of each new session's first message, once per session.
- Recap: the session title, the session's earlier recap entries, and what happened since the last entry: the
  owner's messages (also those from another session or the chat, never a child's report), the title and start of the
  plan of a spec a message carries (the approved one, or the one in force that a revision changes), the start of the
  plan a turn proposed last (unless rejected or expired), the agent's last reply of each turn, counts of commits per
  repository, a merge Flow refused (with what was missing) or the owner let through (with the short commit id), and how
  a turn ended that an earlier entry found running (finished, interrupted, failed, cut off). Each text is cut
  to 1500 characters; one call's new material is packed to about 12'000 (a single longer turn goes whole), the earlier
  entries to 16'000, and the current recap is added when older entries no longer fit. Never tool output, file contents, thinking, subagent text or attachments. Secrets entered through a
  secret request never reach an event, and the host masks known secrets in content events (docs/credentials.md,
  Session secrets). A recap call runs once a session with a finished turn has been quiet for 15 minutes, or once its
  finished turns have waited 15 minutes in a session that stays busy (an archived one at once), and every 15 minutes
  for a turn running longer, on what it logged since (its latest reply instead of a final one), checked every minute
  while the sandbox is warm.
- Doing: while a turn runs, what the main agent wrote since the last call (its text to the owner and the short
  descriptions of the subagent calls it starts), the newest 3000 characters; at once for a turn's first text, then at
  most once a minute per session and only when there is new text. Never tool output, thinking or subagent text. The
  agent's text may quote code, paths or command output: those go with it.
- Schedule: the first 200 characters of a schedule's "When" text, on each preview while the owner types it (after
  a pause) and on "Another slot". Never the schedule's name or projects.
- Schedule name: the first 2000 characters of a schedule's prompt, when it is saved without a name of the owner's:
  once per create, and per update unless the helper named it already and the prompt did not change.
- Egress hosts: the hostnames and `*.domain` patterns of the sandbox's egress (questions, rules, the recent log,
  the built-in list), 20 per call, once per host; never ports, projects or sessions.

No repository content, no credential, nothing else of the session. One attempt per call, 20 s. Every call is a row in
`metering_helper_calls` with its task (`title`, `recap`, `doing`, `schedule`, `schedule_name`, `egress_hosts`; the
embedding model's are `embed` and `embed_query`; tokens; cost at llmwire's list rate where it has one),
except one still running when the server shuts down: Flow ends it, waits up to 5 s, and writes no row for it.

Push notifications: with push on (`BACKEND_SEAL_KEY` set), the server posts to the push service of each subscribed
browser (Google, Mozilla, Apple, Microsoft hosts). The payload (session title, project name, one fixed sentence) is
encrypted for the browser; the push service sees the endpoint, the size and the time. Nothing is sent until the
owner turns notifications on for a device. It needs egress to those hosts on 443, and to each deploy server's URL
("Deploy servers") once one is registered.

## Decision model

Optional. A decision model through llmwire, named in `BACKEND_DECISION_MODEL`, reads two texts, redacted:
- the final reply of a turn that ends with a question (up to 6000 characters): a session whose reply leaves a decision
  to you shows "asks you", and its push says that it has a question;
- the sentence a scheduled run reports: a run that left something undone says "Left open".

The model is `gpt-6-luna` (OpenAI, `LLMWIRE_OPENAI_API_KEY`), the only one the thresholds are measured with; run
another one llmwire knows (`microsoft-decision-1.1`, gateway only) through the live tests first (course.md, "Course
decisions"). Host, key and the LiteLLM route are llmwire's, as for the helper model, and so are the refusals at start:
an unknown model, one that is no decision model, a missing key. The start-up log says `decision model on` with model,
provider and the key's variable. Without a model nothing is read, and it says `decision model off`; a key alone does
not turn it on.

## Embedding model

Optional. `BACKEND_EMBEDDING_MODEL=text-embedding-3-small` (OpenAI, `LLMWIRE_OPENAI_API_KEY`) turns on the search over
archived sessions by meaning: an agent's `list_sessions` with `scope` `archived` in its own project, the Flow chat's
`search_history` in all of them (docs/tools.md). Without it both send the agent to grep `.history/INDEX.md`. Host, key
and the LiteLLM route are llmwire's, as for the helper model.

A model llmwire does not know, or one that is no embeddings model, fails the start, naming `BACKEND_EMBEDDING_MODEL`.
A missing key does not, unlike the other two models': the log warns, naming the key's variable, and the search stays
off. The start-up log says `embedding model on` with model, provider and the key's variable, or `embedding model off`
without a model; a key alone does not turn it on.

What leaves the server, to that provider (or the gateway), redacted and cut to 8000 bytes:
- title and recap of every archived session of every project, sessions archived before the model was set included:
  once per state of that text, once its final recap pass closed. Up to 64 sessions per call;
- every search query.

Nothing else of a session. Both are metered as helper calls (tasks `embed` and `embed_query`). The vectors are in
Flow's database (`session_embeddings`) and go with their session or project. Another model embeds everything again;
until then the old vectors find nothing. What a failed call left is sent again at the next archived session or within
10 minutes, with or without a sandbox running. A text the provider refuses, once it has taken any other, stays
unsearchable until it changes.

## Previews

A session's dev server is opened from Flow at `https://preview-<12 hex>-<port>.<BACKEND_PREVIEW_DOMAIN>`
(docs/previews.md, "Previews"). Set `BACKEND_PREVIEW_DOMAIN`, usually to the same name as `PUBLIC_FQDN`
(`preview-….flow.example.com`). It needs wildcard DNS `*.flow.example.com` pointing at Traefik and a certificate
covering `*.flow.example.com` that Traefik serves: a `*.example.com` wildcard does not cover it (a wildcard covers one
level only). Any other domain works as well (`preview.example.com`, or a site of its own), with the same DNS and
certificate for its names. Unset, previews are off (the start logs it). A preview domain inside Flow's site (Flow's
FQDN or any other name under `example.com`) makes the browser send the preview hosts every cookie set for
`example.com`: `BACKEND_PREVIEW_DROP_COOKIES` (default `authelia_session`) names the ones Flow keeps from the apps;
add any other sign-in cookie your apps set for the parent domain. A site of its own (`example-preview.com`) avoids
that entirely. `compose.yaml`'s second router, `flow-preview`, matches `preview-<12 hex>-<port>.` under any domain
with Traefik v3's `HostRegexp` and sends it to the same service; Flow checks the exact host and answers 404 to any
other. Other names under the domain stay with whatever serves them. Port 0 (`preview-<12 hex>-0.`, the files of a
session's directory) matches the same `[0-9]{1,5}`: no new router, no new certificate, `compose.yaml` stays as it is.

## Sandbox egress

`BACKEND_EGRESS_PROXY=1` sends the sandbox's internet traffic through Flow's proxy (docs/network.md, Sandbox
egress). Run this release's `deploy/host-setup.sh` first: it adds the accept in `flow-sb-lan` that lets the
sandbox reach the proxy on `CONTAINER_ADDRESS:EGRESS_PORT` (3128); without it flowd's probe fails and the sandbox
stays as it was. Then set `BACKEND_EGRESS_LISTEN=<CONTAINER_ADDRESS>:3128` in `.env` and restart Flow. The proxy
dials from Flow's container (IPv4 only), which host-setup's `flow-sb-lan` does not cover: Flow refuses private,
link-local and shared ranges itself (every default of `LAN_DESTINATIONS`) and its own public address (the A records
of `PUBLIC_FQDN`, and of a preview name under `BACKEND_PREVIEW_DOMAIN` and its apex when it differs, read at
start and every 10 min). A public network you added to `LAN_DESTINATIONS` must also go into Network › Blocked
(user menu; it takes IPv4 addresses and CIDR networks, checked after resolution in every mode, even for an allowed
host), or the sandbox reaches it through the proxy.

**The egress gate.** A restart of Flow closes every connection its proxy carries, an agent's model stream among them:
the agent starts that answer again, minutes lost. Compose's service `egress-gate` carries them in a container of its
own that an update of Flow leaves alone; Flow still decides every target. Once per host: run this release's
`deploy/host-setup.sh` (`flow-sb-lan` also accepts `EGRESS_ADDRESS`, default the address after `CONTAINER_ADDRESS`,
172.30.1.3; with a `CONTAINER_ADDRESS` of your own put `EGRESS_ADDRESS` into `.env` too), make the shared directory with `install -d -o 65532 -g 65532 -m 0700 gate`, set
`COMPOSE_PROFILES=egress-gate` and `BACKEND_EGRESS_GATE=<EGRESS_ADDRESS>:3128` in `.env` (`BACKEND_EGRESS_LISTEN`
stays: sessions started before still use it), `docker compose up -d`. A deploy agent's update of Flow does not touch
the gate; `docker compose pull && docker compose up -d` renews it too and cuts the connections that once. An older
gate works with a newer Flow. Back: empty both settings, `docker compose up -d flow` (Flow keeps answering the gate, for the
sessions started meanwhile), and once those have ended `docker compose --profile egress-gate rm -sf egress-gate`.

Order of switching on, each step only after the one before looks right:

1. `BACKEND_EGRESS_PROXY=1`, restart Flow. The mode (Network page) starts `off`: everything is allowed and
   logged.
2. Watch Network › Activity for a few days: every host the sandbox reaches shows there. Allow the ones it
   needs, block the rest, until nothing unexpected shows.
3. The lock: `EGRESS_LOCK=1 sh deploy/host-setup.sh`. firewalld policy `flow-sb-egress` refuses everything the
   sandbox's address sends outside the sandbox subnet, DNS included, so Flow's proxy is its only way out (the
   image builder is not locked). With a `BACKEND_SANDBOX_ADDRESS` of your own in `.env`, put it in front of the
   call too: the script does not read `.env` and would lock the default address. The manifest records the lock and
   its address: later runs without `EGRESS_LOCK` and `BACKEND_SANDBOX_ADDRESS` keep both, and a run that cannot
   tell the address is refused. After changing the address in `.env`, run the script once with the new one.
4. Mode `ask`: an unknown host waits for your answer in a banner (Always allow, Allow for 1 h, Block), or `strict`.

The status line on the Network page: green "Egress lock active" (the sandbox cannot get past Flow), orange "Not
locked" (it can: step 3 is missing or was undone), red "Proxy not running" (Flow's listener, the gate, or flowd's DNS and
interception, with the reason), grey "Unknown" (sandbox stopped, or the check got no answer). Checked at each
sandbox start and every 10 min; red and orange also send a push note.

Switching back: `EGRESS_LOCK=0 sh deploy/host-setup.sh` removes the lock first, then `BACKEND_EGRESS_PROXY=0` with
the listen address kept: sessions started while it was on keep using the proxy until they end. Switching off with
the lock still in place cuts the sandbox off the internet. `host-teardown.sh` removes the lock with the rest.

## Deploy servers

A deploy server is a Docker host running the deploy agent (`ghcr.io/trick77/ship-agent`, from `trick77/ship`, set up
as its `agent/README.md` says) behind Traefik, with a bearer token. The agent lists the compose services running
there and updates one to the image its compose file names (`compose pull`, then `up -d --wait`). It writes nothing
on the host. Only services labelled `ship.deploy=true` take part.

Settings › Deploy servers registers one: a name, its URL, the token. A host name alone is enough: Flow stores
`https://<host>/ship-agent`, the path the agent's example compose file routes. A full `https://` URL is kept as
typed, so an agent on its own host name is registered with its full URL (`https://deploy.example.org`). Flow
stores only that (table
`deploy_servers`, the token sealed with `BACKEND_SEAL_KEY` like the other secrets) and asks each server live what
runs there: no static map of images to servers. A running image belongs to a project when its repository is
`ghcr.io/<owner>/<repo>` or `ghcr.io/<owner>/<repo>-<suffix>` for one of the project's GitHub repos and no other
project's repo matches it longer (`trick77/ship-kit`'s images are not `trick77/ship`'s). Flow's server
needs outbound HTTPS to every registered URL.

While at least one server is registered, every session no session started gets the MCP tools `deploy` and `deploy_status`,
Claude and OpenCode alike; a started session never does. It is decided when the session's host starts: a server added
later reaches a running session at its next host start.

- `deploy` with `server`, `project` (the compose project), `service`, optionally `version` to expect: deploys and
  follows the run;
- `deploy_status` without arguments: the project's targets, per server, with version and last run;
- `deploy_status` with `server` and `id`: a run's status.

Flow talks to the agent; the token never enters the sandbox. A session deploys only targets whose image belongs to
its own project; Claude's subagents cannot call either tool, OpenCode's can (their call reaches the parent's tool
server, which cannot tell them apart). A release the owner asked for is deployed too, without asking again (an
orchestrator's role text says so, any other session gets the rule beside the flow note): the session waits for the
release's run (a failed run deploys nothing), lists the targets (`deploy_status`) and deploys, one after another, each deployable one
that runs the released image, with the released version; the others it names. A deploy without a release happens only
on the owner's word; once a session called `deploy` or `deploy_status`, its
course shows `deploy` after `release`, only in a project with a labelled target.

Flow itself: `compose.yaml` labels Flow's service `ship.deploy=true`, so an agent on Flow's host is all it takes. Flow
restarts in the middle of the run, and `deploy` usually loses its answer: it then says that the run may still go on
(`flowd_unreachable`). The session does not repeat the deploy; it waits 45 s and reads the result with
`deploy_status`, without arguments, since the lost answer held the run's id. An answer that nothing was started means
flowd was not reached: that deploy may be tried again.

Settings › Deploy servers lists only services with that label; the others on a host are only counted. The agent checks
whether a service runs before its label, so a stopped one is listed only once it was deployed (a failed deploy stays
in sight).

Limits: no rollback (compose keeps naming `:latest`, the agent writes no files), public images only, the agent does
not update itself.

## Signals (Radar)

Radar (`trick77/radar`) is a vulnerability scanner that pushes its findings at Flow, where one unattended session
per affected repository fixes them and, where the project allows it, releases and deploys (docs/lifecycles.md,
Signals). On the Radar side set the hook in its environment:

- `BACKEND_HOOK_URL=https://<flow>/api/signals/radar`
- `BACKEND_HOOK_TOKEN=<the token>`: made in Flow under Settings › Signals and shown there once (a new one replaces
  the old at once, so make it while Radar is at hand to take it down).
- `BACKEND_MCP_TOKEN` stays set: the `radar` MCP server answers the signal sessions through it.

In Flow, enter Radar under Settings › MCP servers (name `radar`, its URL, the token header) and choose that server
under Settings › Signals: Flow loads it in the signal sessions alone, where its tools tell the agent what Radar
knows, and the Projects page stops offering it once it is chosen. Set there too the inbound's switch (off answers
every push forbidden) and the per-project switch "Release and deploy", off by default. On, a signal session merges, releases and deploys the
fixed version without asking (the owner's standing word for that project, in the prompt); off, it stops after the
merge and says so in its report, and the release and deploy are yours.

Flow reads a finding whose `ecosystem` is `compose-image` as a third-party image the repository's compose files
start: `package` its repository without tag and digest, `image` the ref the container runs, `fixed_in` the first
fixed version. The session bumps its tag in the compose files instead of a dependency (docs/lifecycles.md, Signals).

Radar retries every non-2xx answer for 72 hours: a push Flow could not store arrives again later. One whose
`Idempotency-Key` Flow has seen is answered 202 and changes nothing.

## Backup

Flow brings no backup of its own; the host's file backup reads its data, made consistent first:

| What | Where on the host | How |
|---|---|---|
| Database | `./data/backup/flow.db` | Flow's copy (`VACUUM INTO`) every `BACKEND_BACKUP_HOURS` (default 1, 0 off); the live `flow.db` with its `-wal` is no consistent copy |
| Work volume (checkouts, worktrees, session logs) | `<pool>/.flow-backup/flow-work` | read-only btrfs snapshot, `deploy/backup-hook.sh pre`; without `node_modules`, `.venv`, `__pycache__` and ship's gate output (`.git/ship`, `.git/worktrees/*/ship`), which are most of its size and come back with the next install or gate run |
| Home volume (logins, transcripts, agent config) | `<pool>/.flow-backup/flow-home` | same; without `cache/` and `data/uv/python` (uv's Pythons) |
| `.env` | `./.env` | holds `BACKEND_SEAL_KEY`: without it the stored credentials cannot be read. Only into an encrypted backup |

`<pool>` is `/var/lib/incus/storage-pools/<BACKEND_INCUS_POOL>`. Not backed up: the sandbox's root filesystem and
its Docker data (a rebuild makes them again), `/etc/flow-host` (host-setup makes it again; Flow then needs
`docker compose up -d`). Snapshots need the pool on btrfs (`POOL_PATH`, "Sizing a dedicated host"); a dir pool's
volumes can only be read live, and the hook refuses one. The copy is a second full database in `./data`, one more
while one is written, up to three more from before migrations: on a dir pool they share `/` with everything else (the
known gap above).

Before a start migrates the database, Flow copies it to `./data/backup/flow.pre-<migration>.db`, named after the first
pending migration, also with `BACKEND_BACKUP_HOURS=0`: the way back to the release before (the hourly copy is replaced
soon after the update). A copy that fails stops the start, the schema unchanged. The newest 3 stay, the one just
written always. They are for this host only: the hook's selection lines leave them out of the file backup.

With duply, in the profile's `pre` and `post`:

```sh
sh /path/to/flow/deploy/backup-hook.sh pre || exit 1     # pre
sh /path/to/flow/deploy/backup-hook.sh post               # post
```

Run it as `duply <profile> pre+bkp_post` (cron too), never `duply <profile> backup`: `backup` is
`pre_bkp_post`, whose `_` runs `bkp` even when `pre` failed (duply 2.5.6), and a backup without the snapshots
records every volume file as deleted. `+` skips `bkp` then; `post` runs either way. The selection lines go first into the profile's `exclude` file (`sh deploy/backup-hook.sh excludes` prints them
with this host's paths; first match decides). They need a `SOURCE` holding both the pool and the checkout,
usually `/`. The hook takes the settings host-setup takes (`BACKEND_INCUS_POOL`, `BACKEND_INCUS_PROJECT`,
`BACKEND_HOME_VOLUME`, `BACKEND_WORK_VOLUME`) from the environment, and `COMPOSE_DIR` when the checkout is not the
compose directory. A run that failed before `post` leaves the snapshots; the next `pre` replaces them, and refuses while
another duplicity runs (it may be reading them). `pre` warns when the database copy is missing or older than a day
(Flow down).

Restore, with Flow and the sandbox stopped (`docker compose down`; the sandbox first, in Settings):
- Database: the copy becomes `data/flow.db`, `flow.db-wal` and `flow.db-shm` go, owner 65532. To go back to the
  release before an update take that update's `flow.pre-<migration>.db`, then start the older image; what Flow stored
  since the update is lost.
- Volumes: the snapshot's tree back into `<pool>/custom/flow_flow-work` and `…/flow_flow-home` (`rsync -aHAX
  --delete`), owners as backed up: files carry host uid 1065532, the agent's in the sandbox (shared idmap,
  docs/transport.md, "Sandbox layout").

## Update

```sh
git pull --ff-only
docker compose pull && docker compose up -d
docker image prune -f
```

(When building from the checkout, `docker build -f backend/Containerfile -t ghcr.io/trick77/flow:latest .` replaces
`docker compose pull`.) The prune drops the image the update replaced;
every update leaves one behind otherwise. The sandbox keeps running across Flow's restart; Flow pushes its own flowd
into it when the versions differ. The old releases pile up inside the sandbox: Flow's janitor removes
those nothing runs from after each bring-up and, with Docker's old images and build cache, every
`BACKEND_JANITOR_HOURS` (default 24, 0 off) while the sandbox runs; a build cache past `BACKEND_JANITOR_CACHE_GB`
(default 10, 0 off) it empties then, or at an hourly retry once nothing runs (docs/lifecycles.md, Janitor). Flow's own
container logs through Docker's `local` driver (compose.yaml), which rotates them. After a change to `deploy/`, run
`deploy/host-setup.sh` again (it completes what is missing) and `deploy/sandbox-image.sh` for new base images, or
wait for the daily timer (section 2).

A release with new migrations copies the database first ("Backup"). There is no way back by image alone: a Flow older
than the database's schema refuses to start and names the migration it does not know; start the newer one again, or
put back the copy from before the update.

An installation older than 0.1.26 updates to 0.1.28 first (that release moves the per-project sandboxes into the one
sandbox), then further. A later release finding per-project sandboxes not yet moved refuses to start and says so.

## Tear down

```sh
docker compose down
sh deploy/host-teardown.sh --dry-run
sh deploy/host-teardown.sh --delete-sandboxes
```

The teardown refuses while a container is attached to the sandbox network (`docker compose down` first) and while
the Incus project still holds an instance (the sandbox) or a custom volume (home, work) unless `--delete-sandboxes`
is given. It removes only what host-setup created, the daily image build's timer and service included; `./data`,
`.env`, the image `flow-base` and `/var/lib/flow-image/manifest` stay (`incus image delete flow-base`).
