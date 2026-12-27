#!/bin/sh
# Runs inside the builder instance as root (sandbox-image.sh pushes it with versions.sh and check.sh into
# /usr/local/share/flow/ and runs it once): installs the toolchain, the agent user and the environment, then
# writes the inventory and the manifest. Not for a running sandbox.
set -eu

SHARE=/usr/local/share/flow
# shellcheck source=deploy/image/versions.sh
. "$SHARE/versions.sh"

# Flow's paths (backend/internal/layout): agent user and uid, the home volume's caches, the work volume.
AGENT=flow
AGENT_UID=65532
HOME_DIR=/home/flow
HOME_VOLUME=/srv/flow-home
WORK_VOLUME=/srv/flow-work
CLAUDE_CONFIG=$HOME_VOLUME/claude
XDG_CONFIG=$HOME_VOLUME/config
XDG_DATA=$HOME_VOLUME/data
AGENT_CONFIG=$HOME_VOLUME/agent-config
DIAGRAM_PROFILES=$HOME_VOLUME/diagram-design
GO_MOD_CACHE=$HOME_VOLUME/cache/go-mod
NPM_CACHE=$HOME_VOLUME/cache/npm
GO_BUILD_CACHE=$HOME_VOLUME/cache/go-build
LINT_CACHE=$HOME_VOLUME/cache/golangci-lint
# layout.GoFlags: SQLite's generated Go out of -race (why: there).
GO_FLAGS=-gcflags=github.com/ncruces/go-sqlite3-wasm/...=-race=false
# layout.PlaywrightDir: browsers live in the image, the home volume is not there at build time.
BROWSERS=/opt/ms-playwright
# layout.ImageSkills: Claude Code's managed skills directory.
SKILLS=/etc/claude-code/.claude/skills

ARCH="$(dpkg --print-architecture)"
case "$ARCH" in
amd64) NODE_ARCH=x64 CLAUDE_ARCH=linux-x64 OPENCODE_ARCH=linux-x64 SC_ARCH=x86_64 UV_ARCH=x86_64-unknown-linux-gnu ;;
arm64) NODE_ARCH=arm64 CLAUDE_ARCH=linux-arm64 OPENCODE_ARCH=linux-arm64 SC_ARCH=aarch64 UV_ARCH=aarch64-unknown-linux-gnu ;;
*)
	echo "provision: unsupported architecture $ARCH" >&2
	exit 1
	;;
esac
pinned() { eval "printf '%s' \"\${$1_SHA256_$ARCH}\""; }

step() { printf '%s provision: %s\n' "$(date -u +%H:%M:%S)" "$*"; }
DL=/var/tmp/flow-downloads
rm -rf "$DL"
mkdir -p "$DL"
# The download cache: sandbox-image.sh mounts its volume here, so a rebuild still starts from an empty Debian but
# fetches only what changed. dl/ holds downloads by SHA-256, apt/ the .debs, playwright/ one browser set per
# Playwright version; the prune step keeps only what this build used. Not mounted (a build by other means): no
# cache, nothing written here, the build runs as without one.
CACHE=/var/cache/flow-image
CACHED=0
if mountpoint -q "$CACHE"; then
	CACHED=1
	mkdir -p "$CACHE/dl" "$CACHE/apt/partial" "$CACHE/playwright" "$CACHE/skills"
	# Leftovers of a build that died mid-copy.
	rm -rf "$CACHE"/dl/.tmp-* "$CACHE"/playwright/.tmp-*
	: >"$CACHE/.used"
fi
# fetch URL SHA256 FILE: into $DL, from the cache or downloaded; refuses a file whose hash differs.
fetch() {
	if [ "$CACHED" = 1 ] && [ -f "$CACHE/dl/$2" ] && cp "$CACHE/dl/$2" "$DL/$3" &&
		printf '%s  %s\n' "$2" "$DL/$3" | sha256sum -c --quiet - >/dev/null 2>&1; then
		echo "$2" >>"$CACHE/.used"
		return
	fi
	curl -fsSL --retry 3 --retry-delay 2 -o "$DL/$3" "$1"
	printf '%s  %s\n' "$2" "$DL/$3" | sha256sum -c --quiet - || {
		echo "provision: checksum mismatch for $1" >&2
		exit 1
	}
	if [ "$CACHED" = 1 ]; then
		cp "$DL/$3" "$CACHE/dl/.tmp-$2"
		mv "$CACHE/dl/.tmp-$2" "$CACHE/dl/$2"
		echo "$2" >>"$CACHE/.used"
	fi
}
# latest REPO ASSET: the newest release of a GitHub repository, for the tools that take no pin (versions.sh).
# ASSET is the asset's exact name, {v} standing for the version (the tag without a leading v): a pattern would
# also match its siblings (.tar.gz beside a bare binary, .sha256, .deb). Sets LATEST_VERSION, LATEST_URL and
# LATEST_SHA256, the digest GitHub computed for the asset; refuses a release without exactly one such asset.
# Unauthenticated: 60 API requests an hour per address, shared with the host and every sandbox behind its NAT.
latest() {
	code="$(curl -sS --retry 3 --retry-delay 2 -o "$DL/latest.json" -D "$DL/latest.headers" -w '%{http_code}' \
		-H 'Accept: application/vnd.github+json' "https://api.github.com/repos/$1/releases/latest")" || code=000
	if [ "$code" != 200 ]; then
		printf 'provision: GitHub answered %s for the latest release of %s (%s)\n' "$code" "$1" \
			"$(grep -i -E '^x-ratelimit-(remaining|reset):' "$DL/latest.headers" 2>/dev/null | tr -d '\r' | paste -sd ';' -)" >&2
		exit 1
	fi
	tag="$(jq -r '.tag_name // empty' "$DL/latest.json")"
	LATEST_VERSION="${tag#v}"
	name="$(printf '%s' "$2" | sed "s/{v}/$LATEST_VERSION/g")"
	found="$(jq -r --arg n "$name" '[.assets[] | select(.name == $n)] | if length == 1 then .[0] | "\(.browser_download_url) \(.digest // "")" else empty end' "$DL/latest.json")"
	LATEST_URL="${found%% *}"
	LATEST_SHA256="${found#* sha256:}"
	case "$found" in
	"https://"*" sha256:"*) ;;
	*)
		printf 'provision: %s %s has no single asset %s with a sha256 digest\n' "$1" "${tag:-?}" "$name" >&2
		exit 1
		;;
	esac
}

export DEBIAN_FRONTEND=noninteractive
# No service starts while packages install (Docker's would fail in the builder, and none should run there);
# installs still enable their units. Removed again at the end.
printf '#!/bin/sh\nexit 101\n' >/usr/sbin/policy-rc.d
chmod 0755 /usr/sbin/policy-rc.d
# Never install documentation (copyright files stay).
cat >/etc/dpkg/dpkg.cfg.d/01-flow-nodoc <<'EOF'
path-exclude=/usr/share/doc/*
path-include=/usr/share/doc/*/copyright
path-exclude=/usr/share/man/*
path-exclude=/usr/share/info/*
EOF
cat >/etc/apt/apt.conf.d/01-flow-norecommends <<'EOF'
APT::Install-Recommends "false";
APT::Install-Suggests "false";
EOF
# Every apt-get keeps its .debs in the cache, Playwright's --with-deps included; apt checks each cached one against
# the index. Removed again before the clean-up's apt-get clean, which would empty the cache.
if [ "$CACHED" = 1 ]; then
	printf 'Dir::Cache::Archives "%s/apt/";\n' "$CACHE" >/etc/apt/apt.conf.d/02-flow-cache
fi

step "Debian packages"
apt-get update -qq
# shellcheck disable=SC2086 # the package list is meant to split
apt-get install -y -qq $DEBIAN_PACKAGES >/dev/null
# LFS' filters in the system git config: without them a clone of an LFS repository holds only pointer files.
git lfs install --system >/dev/null

step "Docker Engine $DOCKER_VERSION from Docker's repository"
install -d -m 0755 /etc/apt/keyrings
curl -fsSL --retry 3 -o /etc/apt/keyrings/docker.asc https://download.docker.com/linux/debian/gpg
printf '%s  %s\n' "$DOCKER_KEY_SHA256" /etc/apt/keyrings/docker.asc | sha256sum -c --quiet -
chmod 0644 /etc/apt/keyrings/docker.asc
printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian trixie stable\n' \
	"$ARCH" >/etc/apt/sources.list.d/docker.list
apt-get update -qq
apt-get install -y -qq "docker-ce=$DOCKER_APT_VERSION" "docker-ce-cli=$DOCKER_APT_VERSION" \
	"docker-ce-rootless-extras=$DOCKER_APT_VERSION" "containerd.io=$CONTAINERD_APT_VERSION" \
	"docker-buildx-plugin=$BUILDX_APT_VERSION" "docker-compose-plugin=$COMPOSE_APT_VERSION" >/dev/null
apt-mark hold docker-ce docker-ce-cli docker-ce-rootless-extras containerd.io docker-buildx-plugin \
	docker-compose-plugin >/dev/null
# Docker runs rootless, as the agent user (its own daemon in its systemd user manager, below), not as root with
# the agent in the docker group: that group is root in the sandbox. The rootful units stay off for good; the
# packages stay, rootless runs their dockerd and containerd. Both systemctl calls work offline. Without a rootful
# daemon /var/run/docker.sock does not exist.
systemctl disable --quiet docker.service docker.socket containerd.service
systemctl mask --quiet docker.service docker.socket containerd.service

step "agent user $AGENT ($AGENT_UID) and Flow's directories"
getent group "$AGENT" >/dev/null || groupadd --gid "$AGENT_UID" "$AGENT"
# UID_MAX is 60000 on Debian; 65532 is deliberate (layout.AgentUID): useradd's warning about it is dropped, any
# other output is shown.
if ! id "$AGENT" >/dev/null 2>&1; then
	out="$(useradd --uid "$AGENT_UID" --gid "$AGENT_UID" --create-home --home-dir "$HOME_DIR" --shell /bin/bash \
		"$AGENT" 2>&1)" || {
		printf 'provision: useradd %s failed: %s\n' "$AGENT" "$out" >&2
		exit 1
	}
	printf '%s\n' "$out" | grep -v -e '^$' -e 'outside of the UID_MIN' >&2 || true
fi
install -d -m 0755 /opt/flow/releases /var/lib/flow
# /etc/flow holds flowd.json (root 0600, pushed by Flow) and the Claude settings layer, which the agent user's CLI
# reads: the directory itself must be searchable.
install -d -m 0755 /etc/flow
# The work volume's mount point (checkouts, worktrees, session logs: what a rebuild keeps). flowd makes its
# directories at its start and on every environment push, with or without the volume.
install -d -m 0755 "$WORK_VOLUME"
# The home volume's mount point with every directory layout names on it (claude.Env points CLAUDE_CONFIG_DIR,
# XDG_CONFIG_HOME and XDG_DATA_HOME there in every session), agent-owned, so a sandbox works without the volume too.
# A volume mounted over it hides these: a new custom volume's root is root 0711 (measured), so whoever attaches it
# must create the same directories on it, owned 65532:65532.
install -d -m 0755 "$HOME_VOLUME"
install -d -o "$AGENT" -g "$AGENT" -m 0700 "$CLAUDE_CONFIG"
install -d -o "$AGENT" -g "$AGENT" -m 0755 "$XDG_CONFIG" "$XDG_DATA" "$AGENT_CONFIG" "$DIAGRAM_PROFILES" "$HOME_VOLUME/cache" \
	"$GO_MOD_CACHE" "$NPM_CACHE" "$GO_BUILD_CACHE" "$LINT_CACHE"

step "rootless Docker for $AGENT"
# All by files, no running user session: dockerd-rootless-setuptool.sh needs one (and refuses on some kernels).
# The agent's subordinate ids for the containers' user namespaces. They must exist inside the instance's own id
# map, else every container fails to start: refuse a map that does not cover them.
SUB_FIRST=100000 SUB_LAST=165535
for map in /proc/self/uid_map /proc/self/gid_map; do
	if ! awk -v lo="$SUB_FIRST" -v hi="$SUB_LAST" '$1 <= lo && $1 + $3 - 1 >= hi { found = 1 } END { exit !found }' \
		"$map"; then
		printf 'provision: %s does not cover ids %s-%s: the host'\''s Incus id map is too small for rootless Docker, it needs at least %s ids (%s)\n' \
			"$map" "$SUB_FIRST" "$SUB_LAST" "$((SUB_LAST + 1))" "$(tr -s ' ' <"$map" | tr '\n' ';')" >&2
		exit 1
	fi
done
usermod --add-subuids "$SUB_FIRST-$SUB_LAST" --add-subgids "$SUB_FIRST-$SUB_LAST" "$AGENT"
# The daemon as a user unit, started by the agent's user manager. flowd tells a rootless image by this path.
# DISABLE_HOST_LOOPBACK=false lets rootlesskit forward 10.0.2.2 to the sandbox's own loopback: with host-gateway-ip
# below, a container's host.docker.internal (a compose service calling a dev server the session runs in the
# sandbox) reaches sandbox servers, also ones bound to 127.0.0.1. Without it host-gateway is docker0 inside
# rootlesskit's namespace and reaches nothing in the sandbox (measured).
install -d -m 0755 /etc/systemd/user /etc/systemd/user/default.target.wants
cat >/etc/systemd/user/docker.service <<'EOF'
[Unit]
Description=Docker Application Container Engine (rootless)
ConditionUser=flow

[Service]
Environment=PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
Environment=DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false
ExecStart=/usr/bin/dockerd-rootless.sh
ExecReload=/bin/kill -s HUP $MAINPID
TimeoutSec=0
RestartSec=2
Restart=always
StartLimitBurst=3
StartLimitInterval=60s
LimitNOFILE=infinity
LimitNPROC=infinity
LimitCORE=infinity
TasksMax=infinity
Delegate=yes
Type=notify
NotifyAccess=all
KillMode=mixed

[Install]
WantedBy=default.target
EOF
chmod 0644 /etc/systemd/user/docker.service
ln -sf /etc/systemd/user/docker.service /etc/systemd/user/default.target.wants/docker.service
# Linger without logind: this file alone starts user@65532.service at boot (measured), with the daemon in it and
# its socket at /run/user/65532/docker.sock.
install -d -m 0755 /var/lib/systemd/linger
: >"/var/lib/systemd/linger/$AGENT"
# systemd caps a user slice at TasksMax=33% (user-.slice.d/10-defaults.conf; measured 10813 of limits.processes
# 32768), and the daemon with every container runs in it. Lifted: containers and the agent's own user units are
# capped by the instance's limits.processes, as inner rootful Docker was.
install -d -m 0755 "/etc/systemd/system/user-$AGENT_UID.slice.d"
printf '[Slice]\nTasksMax=infinity\n' >"/etc/systemd/system/user-$AGENT_UID.slice.d/50-flow.conf"
# The user manager gets only cpu, memory and pids by default: cpuset and io too, so --cpuset-cpus and blkio limits
# apply as under rootful Docker (measured: no "No cpuset/io" warnings in docker info).
install -d -m 0755 "/etc/systemd/system/user@$AGENT_UID.service.d"
printf '[Service]\nDelegate=cpu cpuset io memory pids\n' >"/etc/systemd/system/user@$AGENT_UID.service.d/50-flow.conf"
# Inside a sandbox (an unprivileged Incus container with security.nesting): containerd's snapshotter gives native
# overlayfs on the sandbox's root filesystem (spike 4: no fuse-overlayfs or vfs fallback, no warnings; measured
# again rootless). No IPv6: the sandbox has none. The local log driver rotates, so a chatty test container cannot
# fill the disk. Rootless reads the agent's own configuration, not /etc/docker.
install -d -o "$AGENT" -g "$AGENT" -m 0755 "$HOME_DIR/.config" "$HOME_DIR/.config/docker"
cat >"$HOME_DIR/.config/docker/daemon.json" <<'EOF'
{
  "features": { "containerd-snapshotter": true },
  "host-gateway-ip": "10.0.2.2",
  "ipv6": false,
  "ip6tables": false,
  "log-driver": "local"
}
EOF
chown "$AGENT:$AGENT" "$HOME_DIR/.config/docker/daemon.json"
# Rootless refuses to publish a port below 1024 ("cannot expose privileged port"); rootful published them, so
# projects' -p 80:80 keeps working. Settable inside the sandbox (measured).
install -d -m 0755 /etc/sysctl.d
cat >/etc/sysctl.d/60-flow-unprivileged-ports.conf <<'EOF'
# Flow: rootless Docker publishes ports below 1024 too (-p 80:80), as rootful Docker did.
net.ipv4.ip_unprivileged_port_start=0
EOF

step "Go $GO_VERSION"
fetch "https://go.dev/dl/go$GO_VERSION.linux-$ARCH.tar.gz" "$(pinned GO)" go.tar.gz
rm -rf /usr/local/go
tar -C /usr/local -xzf "$DL/go.tar.gz"
# Go's own test suite; nothing builds against it.
rm -rf /usr/local/go/test
ln -sf /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/

step "Node $NODE_VERSION"
fetch "https://nodejs.org/dist/v$NODE_VERSION/node-v$NODE_VERSION-linux-$NODE_ARCH.tar.xz" "$(pinned NODE)" node.tar.xz
# Into /usr/local itself: node, npm and npx on the default PATH, npm's global prefix /usr/local. Headers stay
# (node-gyp builds against them).
tar -C /usr/local --strip-components=1 --no-same-owner -xJf "$DL/node.tar.xz" \
	--exclude='*/share/doc' --exclude='*/share/man' --exclude='*/CHANGELOG.md' --exclude='*/README.md'
# Flow's units and the sidecar find Node at /usr/bin/node (layout).
ln -sf /usr/local/bin/node /usr/bin/node

step "npm $NPM_VERSION"
bundled="$(npm --version)"
[ "$(printf '%s\n%s\n' "$bundled" "$NPM_VERSION" | sort -V | tail -n 1)" = "$NPM_VERSION" ] || {
	echo "provision: Node bundles npm $bundled, newer than the pin $NPM_VERSION: bump NPM_VERSION" >&2
	exit 1
}
fetch "https://registry.npmjs.org/npm/-/npm-$NPM_VERSION.tgz" "$NPM_SHA256" npm.tgz
# The bundled npm installs its successor into the same prefix, /usr/local.
npm_config_cache="$DL/npm" npm install -g --no-fund --no-audit --no-update-notifier --loglevel=error "$DL/npm.tgz"

step "Claude Code $CLAUDE_VERSION"
fetch "https://storage.googleapis.com/claude-code-dist-86c565f3-f756-42ad-8dfa-d59b1c096819/claude-code-releases/$CLAUDE_VERSION/$CLAUDE_ARCH/claude" \
	"$(pinned CLAUDE)" claude
install -m 0755 "$DL/claude" /usr/local/bin/claude

step "OpenCode $OPENCODE_VERSION"
fetch "https://github.com/anomalyco/opencode/releases/download/v$OPENCODE_VERSION/opencode-$OPENCODE_ARCH.tar.gz" \
	"$(pinned OPENCODE)" opencode.tar.gz
mkdir -p "$DL/opencode"
tar -C "$DL/opencode" -xzf "$DL/opencode.tar.gz"
install -m 0755 "$(find "$DL/opencode" -type f -name opencode | head -n 1)" /usr/local/bin/opencode

step "GitHub CLI, latest release"
latest cli/cli "gh_{v}_linux_$ARCH.tar.gz"
GH_VERSION="$LATEST_VERSION"
fetch "$LATEST_URL" "$LATEST_SHA256" gh.tar.gz
mkdir -p "$DL/gh"
tar -C "$DL/gh" -xzf "$DL/gh.tar.gz"
install -m 0755 "$(find "$DL/gh" -type f -path '*/bin/gh' | head -n 1)" /usr/local/bin/gh

step "shellcheck, latest release"
latest koalaman/shellcheck "shellcheck-v{v}.linux.$SC_ARCH.tar.xz"
SHELLCHECK_VERSION="$LATEST_VERSION"
fetch "$LATEST_URL" "$LATEST_SHA256" shellcheck.tar.xz
mkdir -p "$DL/shellcheck"
tar -C "$DL/shellcheck" -xJf "$DL/shellcheck.tar.xz"
install -m 0755 "$(find "$DL/shellcheck" -type f -name shellcheck | head -n 1)" /usr/local/bin/shellcheck

step "uv, latest release"
latest astral-sh/uv "uv-$UV_ARCH.tar.gz"
UV_VERSION="$LATEST_VERSION"
fetch "$LATEST_URL" "$LATEST_SHA256" uv.tar.gz
mkdir -p "$DL/uv"
tar -C "$DL/uv" -xzf "$DL/uv.tar.gz"
for b in uv uvx; do
	install -m 0755 "$(find "$DL/uv" -type f -name "$b" | head -n 1)" "/usr/local/bin/$b"
done

# mikefarah's yq (Go, YAML like jq), not Debian's yq (a Python wrapper around jq): a bare binary.
step "yq, latest release"
latest mikefarah/yq "yq_linux_$ARCH"
YQ_VERSION="$LATEST_VERSION"
fetch "$LATEST_URL" "$LATEST_SHA256" yq
install -m 0755 "$DL/yq" /usr/local/bin/yq

step "Playwright $PLAYWRIGHT_VERSION with Chromium and WebKit"
npm_config_cache="$DL/npm" npm install -g --no-fund --no-audit --loglevel=error "playwright@$PLAYWRIGHT_VERSION"
install -d -m 0755 "$BROWSERS"
# Cached browsers carry Playwright's INSTALLATION_COMPLETE markers: install then skips their download and only adds
# the system dependencies. A set enters the cache under a temporary name and is renamed when whole, so a build that
# dies mid-copy never leaves a marked, broken set behind. Keyed by the browser list too: a set is written once.
PW_BROWSERS="chromium webkit"
PW_SET="$PLAYWRIGHT_VERSION-$ARCH-$(printf '%s' "$PW_BROWSERS" | tr ' ' '-')"
PW_CACHE="$CACHE/playwright/$PW_SET"
if [ "$CACHED" = 1 ] && [ -d "$PW_CACHE" ]; then
	cp -a "$PW_CACHE/." "$BROWSERS/"
fi
# shellcheck disable=SC2086 # the browser list is meant to split
PLAYWRIGHT_BROWSERS_PATH="$BROWSERS" playwright install --with-deps $PW_BROWSERS >"$DL/playwright.log" 2>&1 || {
	tail -n 40 "$DL/playwright.log" >&2
	exit 1
}
if [ "$CACHED" = 1 ] && [ ! -d "$PW_CACHE" ]; then
	tmp="$CACHE/playwright/.tmp-$PW_SET"
	cp -a "$BROWSERS/." "$tmp/"
	# Playwright's per-install bookkeeping, not part of a browser set.
	rm -rf "$tmp/.links"
	mv "$tmp" "$PW_CACHE"
fi
# The agent may add browser builds of other Playwright versions here (a repository pinning another one).
chown -R "$AGENT:$AGENT" "$BROWSERS"
# `chromium` on PATH: the browsers sit in versioned directories, so an agent looking for a browser with `which`
# found none and concluded the sandbox had no browser.
CHROMIUM="$(PLAYWRIGHT_BROWSERS_PATH="$BROWSERS" NODE_PATH="$(npm root -g)" node -e \
	'process.stdout.write(require("playwright").chromium.executablePath())')"
[ -x "$CHROMIUM" ] || {
	echo "provision: Playwright's Chromium not found at $CHROMIUM" >&2
	exit 1
}
ln -sf "$CHROMIUM" /usr/local/bin/chromium
# npm's global modules (prefix /usr/local) as /node_modules: Node's lookup walks every directory up to the root, so a
# script anywhere resolves the global Playwright, import (ESM ignores NODE_PATH) and require alike. A repository's
# own node_modules comes first on the way up and still wins.
ln -sfn /usr/local/lib/node_modules /node_modules
# Playwright for Python too, for scripts that bring none (the diagram-design skill's export). The same version, so it
# drives the browsers above. --target: a plain install would put its own `playwright` command over npm's.
PY_SITE="$(python3 -c 'import sysconfig; print(sysconfig.get_path("purelib"))')"
python3 -m pip install --quiet --disable-pip-version-check --root-user-action=ignore --no-cache-dir \
	--only-binary :all: --target "$PY_SITE" "playwright==$PLAYWRIGHT_VERSION"
rm -rf "${PY_SITE:?}/bin"

# skill REPO NAME: skills/NAME of a GitHub repository's default branch, into the image's skills directory (root's: a
# skill cannot rewrite itself). Its git tree hash is its version in the inventory. A repository that does not answer
# or lost the skill must not hold back the toolchain and Debian's security updates: the last good copy, from the
# cache, goes in instead.
skill() {
	src="$DL/skill-$2" copy="$CACHE/skills/$2"
	for try in 1 2 3; do
		rm -rf "$src"
		if timeout 120 git clone -q --depth 1 --filter=blob:none --sparse "https://github.com/$1" "$src" &&
			timeout 120 git -C "$src" sparse-checkout set "skills/$2"; then
			break
		fi
		sleep "$((try * 2))"
	done
	if [ -s "$src/skills/$2/SKILL.md" ]; then
		git -C "$src" rev-parse "HEAD:skills/$2" >"$DL/skill-$2.hash"
		cp -R "$src/skills/$2" "$SKILLS/"
		if [ "$CACHED" = 1 ]; then
			rm -rf "$copy" "$copy.hash"
			cp -R "$src/skills/$2" "$copy"
			cp "$DL/skill-$2.hash" "$copy.hash"
		fi
	elif [ "$CACHED" = 1 ] && [ -s "$copy/SKILL.md" ] && [ -s "$copy.hash" ]; then
		echo "provision: WARNING: no skills/$2 from $1, the last good copy goes in" >&2
		cp "$copy.hash" "$DL/skill-$2.hash"
		cp -R "$copy" "$SKILLS/"
	else
		echo "provision: no skills/$2 from $1 and no earlier copy" >&2
		exit 1
	fi
	printf 'skill\t%s\t%s\n' "$2" "$(cat "$DL/skill-$2.hash")" >>"$DL/skills"
}
step "skills, latest"
install -d -m 0755 "$SKILLS"
skill cathrynlavery/diagram-design diagram-design
skill anthropics/skills frontend-design
chmod -R u=rwX,go=rX /etc/claude-code
# diagram-design keeps the owner's style profiles in ~/.diagram-design, on the root filesystem: on the home volume
# they outlive a rebuild.
ln -sfn "$DIAGRAM_PROFILES" "$HOME_DIR/.diagram-design"

step "environment"
# For every user and every way a process starts: systemd units (flowd's run as the agent user without a shell)
# through DefaultEnvironment, PAM sessions (su, login) through /etc/environment, other shells through profile.d.
# Every tool sits in /usr/local/bin, on the default PATH of all three; PATH only adds go install's directory.
# PLAYWRIGHT_BROWSERS_PATH is on the image's root filesystem, not the shared home volume, so root may see it too.
ENVIRONMENT="PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:$HOME_DIR/go/bin
LANG=C.UTF-8
PLAYWRIGHT_BROWSERS_PATH=$BROWSERS
DISABLE_AUTOUPDATER=1
OPENCODE_DISABLE_AUTOUPDATE=1"
printf '%s\n' "$ENVIRONMENT" >/etc/environment
install -d -m 0755 /etc/systemd/system.conf.d
{
	printf '# Flow: the sandbox environment for every unit (same list as /etc/environment).\n[Manager]\nDefaultEnvironment='
	printf '%s\n' "$ENVIRONMENT" | sed 's/.*/"&"/' | tr '\n' ' ' | sed 's/ $//'
	printf '\n'
} >/etc/systemd/system.conf.d/flow-environment.conf
# The shared caches only for the agent user: root's go and npm keep their own under /root, so nothing root runs
# leaves root-owned files in the caches every project shares. Set in the agent's own tool configuration, which go
# and npm read in any process of that user (units without these variables included), and for its shells;
# golangci-lint has no such file, its cache comes from the shells and claude.Env.
install -d -o "$AGENT" -g "$AGENT" -m 0755 "$HOME_DIR/.config" "$HOME_DIR/.config/go"
printf 'GOMODCACHE=%s\nGOCACHE=%s\nGOFLAGS=%s\n' "$GO_MOD_CACHE" "$GO_BUILD_CACHE" "$GO_FLAGS" >"$HOME_DIR/.config/go/env"
printf 'cache=%s\n' "$NPM_CACHE" >"$HOME_DIR/.npmrc"
chown "$AGENT:$AGENT" "$HOME_DIR/.config/go/env" "$HOME_DIR/.npmrc"
# The agent's Docker daemon (XDG_RUNTIME_DIR, DOCKER_HOST) likewise only for the agent's shells: not in
# /etc/environment or DefaultEnvironment, root's units must not carry the agent's runtime directory; flowd sets the
# pair for the units it starts.
cat >/etc/profile.d/flow-environment.sh <<EOF
# Flow: the sandbox environment for shells that do not come through PAM (incus exec bash -l, terminals); the
# shared caches and the rootless Docker daemon only for the agent user ($AGENT_UID).
set -a
. /etc/environment
set +a
if [ "\$(id -u)" = $AGENT_UID ]; then
	export GOMODCACHE=$GO_MOD_CACHE GOCACHE=$GO_BUILD_CACHE GOFLAGS=$GO_FLAGS GOLANGCI_LINT_CACHE=$LINT_CACHE npm_config_cache=$NPM_CACHE
	export XDG_RUNTIME_DIR=/run/user/$AGENT_UID DOCKER_HOST=unix:///run/user/$AGENT_UID/docker.sock
fi
EOF
install -d -m 0755 /etc/systemd/journald.conf.d
printf '[Journal]\nSystemMaxUse=64M\n' >/etc/systemd/journald.conf.d/flow.conf
# Temp files age out through systemd-tmpfiles-clean.timer (static, pulled in by timers.target; nothing here masks
# it). Debian 13's systemd ships upstream's /usr/lib/tmpfiles.d/tmp.conf with exactly the two lines for /tmp and
# /var/tmp (10d and 30d; the systemd-private-* exclusions live in systemd-tmp.conf). Lines for one path in two
# files conflict, so this file takes the same name and replaces it whole.
install -d -m 0755 /etc/tmpfiles.d
cat >/etc/tmpfiles.d/tmp.conf <<'EOF'
# The sandbox lives for weeks: temp files nothing read, wrote or changed for this long go.
q /tmp 1777 root root 7d
q /var/tmp 1777 root root 14d
EOF

step "inventory"
INVENTORY="$SHARE/inventory"
first() { env DISABLE_AUTOUPDATER=1 OPENCODE_DISABLE_AUTOUPDATE=1 "$@" 2>&1 | head -n 1; }
{
	printf 'tool\tpinned\treported\n'
	printf 'debian\t%s\t%s\n' "13" "$(cat /etc/debian_version)"
	printf 'go\t%s\t%s\n' "$GO_VERSION" "$(first go version)"
	printf 'node\t%s\t%s\n' "$NODE_VERSION" "$(first node --version)"
	printf 'npm\t%s\t%s\n' "$NPM_VERSION" "$(first npm --version)"
	printf 'claude\t%s\t%s\n' "$CLAUDE_VERSION" "$(HOME=/tmp first claude --version)"
	printf 'opencode\t%s\t%s\n' "$OPENCODE_VERSION" "$(HOME=/tmp first opencode --version)"
	printf 'gh\t%s\t%s\n' "$GH_VERSION" "$(first gh --version)"
	printf 'shellcheck\t%s\t%s\n' "$SHELLCHECK_VERSION" "$(shellcheck --version | awk '/^version:/ { print $2 }')"
	printf 'uv\t%s\t%s\n' "$UV_VERSION" "$(first uv --version)"
	printf 'yq\t%s\t%s\n' "$YQ_VERSION" "$(first yq --version)"
	printf 'playwright\t%s\t%s\n' "$PLAYWRIGHT_VERSION" "$(first playwright --version)"
	printf 'playwright-python\t%s\t%s\n' "$PLAYWRIGHT_VERSION" \
		"$(first python3 -c 'from importlib.metadata import version; print(version("playwright"))')"
	cat "$DL/skills"
	for b in "$BROWSERS"/*/; do
		printf 'browser\t-\t%s\n' "$(basename "$b")"
	done
	printf 'docker\t%s\t%s\n' "$DOCKER_VERSION" "$(first docker --version)"
	printf 'docker-rootless\t%s\t%s\n' "$DOCKER_APT_VERSION" "$(dpkg-query -W -f='${Version}' docker-ce-rootless-extras)"
	printf 'containerd\t%s\t%s\n' "$CONTAINERD_APT_VERSION" "$(first containerd --version)"
	printf 'docker-compose\t%s\t%s\n' "$COMPOSE_APT_VERSION" "$(first docker compose version)"
	printf 'docker-buildx\t%s\t%s\n' "$BUILDX_APT_VERSION" "$(first docker buildx version)"
	# shellcheck disable=SC2086 # the package list is meant to split
	dpkg-query -W -f='${Package}\tdebian\t${Version}\n' $DEBIAN_PACKAGES
} >"$INVENTORY"
chmod 0644 "$INVENTORY"

# The manifest: the content a publish's key is hashed from (sandbox-image.sh appends its own hash). Deterministic,
# no timestamps, the whole file sorted: two builds of the same content make the same key. What counts: the scripts'
# hashes, the inventory without the skills, every installed package's version and the global npm tree.
step "manifest"
# npm's exit status is not its output's: it exits non-zero on extraneous or peer issues. A silently empty section
# would hide changes, so it must hold at least one line. The root line (path:name@) has no version and goes; what
# stays is name@version.
npm_lines="$(npm ls -g --all --parseable --long | awk -F: '$2 ~ /@/ && $2 !~ /@$/ { print $2 }' | sort -u)"
[ -n "$npm_lines" ] || {
	echo "provision: the global npm tree is empty (the manifest would hide changes)" >&2
	exit 1
}
{
	for f in versions.sh provision.sh check.sh; do
		printf 'script\t%s\t%s\n' "$f" "$(sha256sum "$SHARE/$f" | cut -c1-64)"
	done
	# Not the skills: upstream edits diagram-design every other day, and each publish costs the sandbox a rebuild with
	# its Docker data. They ride along with the next image that changes for another reason.
	tail -n +2 "$INVENTORY" | grep -v '^skill	'
	# Every installed package (Status-Abbrev: 3 chars, "ii " is installed), so a security update counts as a change.
	dpkg-query -W -f='${db:Status-Abbrev}\t${Package}\t${Version}\t${Architecture}\n' |
		awk -F '\t' 'substr($1, 1, 2) == "ii" { printf "dpkg\t%s\t%s\t%s\n", $2, $3, $4 }'
	printf '%s\n' "$npm_lines" | sed 's/^/npm\t/'
} | LC_ALL=C sort >"$SHARE/manifest"
chmod 0644 "$SHARE/manifest"

# The inventory only records; this refuses: every pinned tool must start and report exactly its pin, every latest
# one must start (check.sh's own comparison), else the build fails here and nothing is published.
step "versions against the pins"
HOME=/tmp sh "$SHARE/check.sh" --versions || {
	echo "provision: a tool does not start or does not report its pinned version (above)" >&2
	exit 1
}

# The cache keeps what this build used, nothing more: so it never grows past one build. A build that fails before
# this point keeps its extras until the next one that passes.
if [ "$CACHED" = 1 ]; then
	step "download cache: keep only this build's files"
	rm -f /etc/apt/apt.conf.d/02-flow-cache
	# Only the .debs of the installed versions: autoclean keeps whatever an index still offers, and Docker's lists
	# every old release. apt names them <package>_<version>_<arch>.deb, an epoch's colon as %3a (measured).
	dpkg-query -W -f='${Package}_${Version}_${Architecture}.deb\n' | sed 's/:/%3a/g' >"$DL/debs"
	find "$CACHE/apt" -maxdepth 1 -type f -name '*.deb' | while IFS= read -r f; do
		grep -qxF "${f##*/}" "$DL/debs" || rm -f "$f"
	done
	find "$CACHE/dl" -type f | while IFS= read -r f; do
		grep -qxF "${f##*/}" "$CACHE/.used" || rm -f "$f"
	done
	find "$CACHE/playwright" -mindepth 1 -maxdepth 1 ! -path "$PW_CACHE" -exec rm -rf {} +
	rm -f "$CACHE/.used"
	printf 'cache: %s\n' "$(du -sh "$CACHE" | cut -f 1)"
fi

step "clean-up"
rm -f /usr/sbin/policy-rc.d
apt-get clean
rm -rf "$DL" /var/lib/apt/lists/* /var/cache/apt/*.bin /var/cache/debconf/*-old /var/lib/dpkg/*-old \
	/var/log/apt/* /root/.npm /root/.cache /root/.config /root/.local /root/.claude* /tmp/* /tmp/.[!.]* \
	/var/tmp/* /usr/local/share/doc /usr/local/share/man
find /var/log -type f -name '*.log' -exec truncate -s 0 {} +
cat "$INVENTORY"
