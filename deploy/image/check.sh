#!/bin/sh
# Checks a sandbox made from the base image, as the agent user, the way Flow's units run: no login shell. Baked
# into the image at /usr/local/share/flow/check.sh; from the host:
#
#   incus exec --project flow <sandbox> -- systemd-run --quiet --wait --pipe --collect --uid=flow \
#     -p MemorySwapMax=0 sh /usr/local/share/flow/check.sh </dev/null
#
# Each tool must start and report its pinned version (versions.sh beside it), an unpinned one must start; Docker runs rootless, the agent's own
# daemon (the agent is not in the docker group, no rootful socket), and must run a container that reaches the
# internet through the nested NAT, publish a port below 1024 and reach a sandbox server through host-gateway, and
# its user slice must have no TasksMax of its own; the agent's login shell must point at that daemon;
# Chromium must launch headless with its own sandbox and take a
# screenshot, from Node and from Python, WebKit must launch; a Go program must build with the race detector; npm ci
# must install. Prints one line per check, exits 1 if any failed. Needs the internet (Docker Hub, the npm registry, example.com).
#
#   sh check.sh --versions    only the tools' versions against the pins (and the unpinned ones start), as any
#                             user, no network and no Docker
#                             daemon: provision.sh runs it in the builder and fails the build on a mismatch.
set -u

SHARE="$(dirname "$0")"
# shellcheck source=deploy/image/versions.sh
. "$SHARE/versions.sh"

FAILED=0
ok() { printf 'ok    %-16s %s\n' "$1" "$2"; }
bad() {
	printf 'FAIL  %-16s %s\n' "$1" "$2"
	FAILED=1
}
# want NAME PINNED COMMAND...: the command must exit 0 and its first output line must hold the pinned version as
# a whole word (a leading v stripped): 1.65.1 is not 1.65.10, go1.27.4 not go1.27.40.
want() {
	name="$1" pin="$2"
	shift 2
	all="$("$@" 2>&1)"
	status=$?
	if [ "$status" != 0 ]; then
		bad "$name" "exit status $status: $(printf '%s\n' "$all" | head -n 1)"
		return
	fi
	out="$(printf '%s\n' "$all" | head -n 1)"
	if printf '%s\n' "$out" | tr -s ' \t,()' '\n' | sed 's/^v\([0-9]\)/\1/' | grep -qxF "$pin"; then
		ok "$name" "$out"
	else
		bad "$name" "want $pin, got: ${out:-nothing}"
	fi
}
# versions checks every pinned tool; the Docker daemon's version only outside --versions.
versions() {
	want go "go$GO_VERSION" go version
	want node "$NODE_VERSION" node --version
	want node-usr-bin "$NODE_VERSION" /usr/bin/node --version
	want npm "$NPM_VERSION" npm --version
	want claude "$CLAUDE_VERSION" /usr/local/bin/claude --version
	want opencode "$OPENCODE_VERSION" opencode --version
	# The unpinned ones (versions.sh): they start; shellcheck at least its minimum.
	runs gh first gh --version
	runs uv uv --version
	runs uvx uvx --version
	runs yq yq --version
	have="$(shellcheck --version 2>&1 | awk '/^version:/ { print $2 }')"
	is shellcheck "$have" "want at least $SHELLCHECK_MIN, got: ${have:-nothing}" at_least "$have" "$SHELLCHECK_MIN"
	want playwright "$PLAYWRIGHT_VERSION" playwright --version
	want playwright-python "$PLAYWRIGHT_VERSION" python3 -c 'from importlib.metadata import version; print(version("playwright"))'
	# docker --version: the client alone, it never dials the daemon (docker version would, and waits on the socket).
	want docker "$DOCKER_VERSION" docker --version
	want containerd "${CONTAINERD_APT_VERSION%%-*}" containerd --version
	want compose "${COMPOSE_APT_VERSION%%-*}" docker compose version
	want buildx "${BUILDX_APT_VERSION%%-*}" docker buildx version
	for s in diagram-design frontend-design; do
		is skill "$s" "$s has no readable SKILL.md" [ -r "/etc/claude-code/.claude/skills/$s/SKILL.md" ]
	done
	browsers="${PLAYWRIGHT_BROWSERS_PATH:-/opt/ms-playwright}"
	for b in chromium chromium_headless_shell webkit; do
		is "browser" "$b" "no $b build in $browsers" sh -c "ls -d '$browsers/$b'-* >/dev/null 2>&1"
	done
	# Found the way an agent looks for a browser: on PATH.
	runs chromium chromium --version
}
# is NAME GOOD BAD TEST...: ok with GOOD when the test holds, else a failure with BAD.
is() {
	name="$1" good="$2" fail="$3"
	shift 3
	if "$@"; then ok "$name" "$good"; else bad "$name" "$fail"; fi
}
writable_dir() { [ -d "$1" ] && [ -w "$1" ]; }
# first COMMAND...: the command's first output line (stderr too), and its exit status: a pipe into head would
# report head's, and a missing tool would pass.
first() {
	out="$("$@" 2>&1)" || {
		printf '%s\n' "$out"
		return 1
	}
	printf '%s\n' "$out" | head -n 1
}
# at_least HAVE MIN: version HAVE sorts at or above MIN.
at_least() { [ -n "$1" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -n 1)" = "$2" ]; }
# runs NAME COMMAND...: the command must exit 0; its last line is shown.
runs() {
	name="$1"
	shift
	if out="$("$@" 2>&1)"; then
		ok "$name" "$(printf '%s\n' "$out" | grep . | tail -n 1)"
	else
		bad "$name" "$(printf '%s\n' "$out" | tail -n 3 | tr '\n' ' ')"
	fi
}

if [ "${1:-}" = --versions ]; then
	versions
	if [ "$FAILED" = 0 ]; then echo "versions match the pins"; else exit 1; fi
	exit 0
fi

WORK="$(mktemp -d /tmp/flow-image-check.XXXXXX)"
trap 'rm -rf "$WORK"' EXIT

# The agent's rootless daemon, whatever started this: flowd sets the pair for its units, profile.d for the agent's
# login shells, systemd-run --uid neither. The login-shell check below starts from a clean environment.
DOCKER_RUNTIME_DIR=/run/user/65532
export XDG_RUNTIME_DIR="$DOCKER_RUNTIME_DIR" DOCKER_HOST="unix://$DOCKER_RUNTIME_DIR/docker.sock"

# Who and where: the agent user, not in the docker group (Docker is rootless), with the image's environment. The
# shared caches come from the agent's own go and npm configuration (not the environment), so they hold in any of
# its processes.
is user "$(id)" "not uid 65532: $(id)" [ "$(id -u)" = 65532 ]
groups="$(id -nG)"
is docker-group "not a member" "flow is in docker: $groups" sh -c '! id -nG | tr " " "\n" | grep -qx docker'
is rootful-socket "absent" "/var/run/docker.sock exists: a rootful daemon" [ ! -e /var/run/docker.sock ]
# A login shell from a clean environment, as a terminal gets it: profile.d sets the pair.
for v in "XDG_RUNTIME_DIR=$DOCKER_RUNTIME_DIR" "DOCKER_HOST=unix://$DOCKER_RUNTIME_DIR/docker.sock"; do
	# shellcheck disable=SC2016 # expanded by the login shell
	have="$(env -i HOME="$HOME" USER="$(id -un)" PATH=/usr/bin:/bin bash -lc 'printenv "$1"' bash "${v%%=*}" 2>/dev/null)"
	is login-env "$v" "${v%%=*}=${have:-unset} in a login shell, want ${v#*=}" [ "$have" = "${v#*=}" ]
done
for v in PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright DISABLE_AUTOUPDATER=1 OPENCODE_DISABLE_AUTOUPDATE=1; do
	have="$(printenv "${v%%=*}")"
	is env "$v" "${v%%=*}=${have:-unset}, want ${v#*=}" [ "$have" = "${v#*=}" ]
done
have="$(go env GOMODCACHE)"
is go-modcache "$have" "$have" [ "$have" = /srv/flow-home/cache/go-mod ]
have="$(go env GOCACHE)"
is go-cache "$have" "$have" [ "$have" = /srv/flow-home/cache/go-build ]
have="$(go env GOFLAGS)"
is go-flags "$have" "$have" [ "$have" = -gcflags=github.com/ncruces/go-sqlite3-wasm/...=-race=false ]
have="$(npm config get cache)"
is npm-cache "$have" "$have" [ "$have" = /srv/flow-home/cache/npm ]
# Every home-volume directory layout names (CLAUDE_CONFIG_DIR, XDG_CONFIG_HOME, XDG_DATA_HOME, the config
# checkout, the caches), the browsers and the home.
for d in /srv/flow-home/claude /srv/flow-home/config /srv/flow-home/data /srv/flow-home/agent-config \
	/srv/flow-home/diagram-design \
	/srv/flow-home/cache /srv/flow-home/cache/go-mod /srv/flow-home/cache/npm /srv/flow-home/cache/go-build \
	/srv/flow-home/cache/golangci-lint /opt/ms-playwright "$HOME"; do
	is writable "$d" "$d is missing or not writable for $(id -un)" writable_dir "$d"
done
# The work volume's mount point; flowd (root) makes its directories.
is work-volume /srv/flow-work "/srv/flow-work is missing" [ -d /srv/flow-work ]

versions
want docker-server "$DOCKER_VERSION" docker version --format '{{.Server.Version}}'
# The agent's user slice holds the daemon and every container: no TasksMax of its own, the instance's
# limits.processes caps them.
have="$(systemctl show "user-$(id -u).slice" -p TasksMax --value 2>&1)"
is user-slice-tasks "TasksMax=$have" "TasksMax=$have, want infinity" [ "$have" = infinity ]
# The user manager delegates cpuset and io too: without them docker info warns and --cpuset-cpus, blkio limits
# do not apply.
cgroup_controllers() {
	info="$(docker info 2>&1)" || {
		printf '%s\n' "$info"
		return 1
	}
	warn="$(printf '%s\n' "$info" | grep -E '^WARNING: No (cpuset|io)')"
	if [ -n "$warn" ]; then
		# One line: runs shows only the last three.
		printf '%s\n' "$warn" | paste -sd ';' -
		return 1
	fi
	echo "cpuset and io delegated: $(cat "/sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers" 2>&1)"
}
runs docker-cgroup-controllers cgroup_controllers
is snapshotter "containerd snapshotter, overlayfs" "$(docker info --format '{{index .DriverStatus 0 1}} {{.Driver}}' 2>&1)" \
	sh -c 'docker info --format "{{index .DriverStatus 0 1}} {{.Driver}}" | grep -qx "io.containerd.snapshotter.v1 overlayfs"'
runs git git --version
runs make make --version
runs gcc gcc --version
runs curl curl --version
runs jq jq --version
runs python3 python3 --version
runs ripgrep rg --version
runs unzip first unzip -v
runs ssh ssh -V
runs psql psql --version
runs sqlite3 sqlite3 --version
runs ctags sh -c 'ctags --version | grep "Universal Ctags"'
runs ffmpeg ffmpeg -version
runs imagemagick magick -version
runs rsvg-convert rsvg-convert --version
# poppler prints its version on stderr, three lines; the first holds it.
runs pdftoppm first pdftoppm -v
runs pdftotext first pdftotext -v
runs pandoc first pandoc --version
runs python-venv sh -c "python3 -m venv '$WORK/venv' && '$WORK/venv/bin/pip' --version"
runs g++ first g++ --version
runs pkgconf pkgconf --version
runs git-lfs git lfs version
runs git-lfs-filters git config --system --get filter.lfs.process
runs wget first wget --version
runs rsync first rsync --version
runs patch first patch --version
runs tree tree --version
runs dig dig -v
runs nc first nc -h
runs lsof lsof -v
runs strace first strace -V
runs gpg first gpg --version
# shellcheck disable=SC2016 # the inner sh expands it
runs bc sh -c 'test "$(echo "1.5 + 2" | bc)" = 3.5 && echo "1.5 + 2 = 3.5"'
# shellcheck disable=SC2016 # the inner sh expands it
runs bzip2 sh -c 'test "$(echo flow | bzip2 | bzip2 -d)" = flow && echo "round trip"'
runs zstd zstd --version
runs column column --version
runs hexdump hexdump --version
runs envsubst first envsubst --version
runs uuidgen uuidgen
runs socat first socat -V
runs python-yaml python3 -c 'import yaml; print(yaml.__version__)'
runs python-pil python3 -c 'import PIL; print(PIL.__version__)'

# Docker (the agent's rootless daemon): pull, run, and the container reaches the internet (DNS and HTTPS) through
# the sandbox's NAT.
# An image the project already has stays; only one this check pulled is removed again.
had_alpine=0
docker image inspect alpine:3 >/dev/null 2>&1 && had_alpine=1
runs docker-run docker run --rm alpine:3 sh -c 'wget -q -O /dev/null https://example.com && echo "example.com reached from a container"'
# A published port below 1024 (rootless needs net.ipv4.ip_unprivileged_port_start, else "cannot expose privileged
# port"), reached from the sandbox: a busybox nc loop behind 127.0.0.1:999, one HTTP response per connection
# (alpine:3's busybox has no httpd applet).
low_port() {
	cid="$(docker run -d --rm -p 127.0.0.1:999:8080 alpine:3 sh -c 'while :; do
		printf "HTTP/1.0 200 OK\r\n\r\n%s\n" "port 999 reached through a published port" | nc -l -p 8080
	done')" ||
		return 1
	i=0
	until body="$(curl -fsS --max-time 2 http://127.0.0.1:999/ 2>&1)"; do
		i=$((i + 1))
		if [ "$i" -ge 20 ]; then
			printf '%s\n' "$body"
			docker rm -f "$cid" >/dev/null 2>&1
			return 1
		fi
		sleep 0.5
	done
	docker rm -f "$cid" >/dev/null 2>&1
	printf '%s\n' "$body"
}
runs docker-low-port low_port
# host-gateway reaches a server in the sandbox bound to 127.0.0.1 (rootlesskit's host loopback, host-gateway-ip
# 10.0.2.2): a compose service calling the session's dev server.
host_gateway() {
	mkdir -p "$WORK/gateway"
	want_body="sandbox server reached through host-gateway"
	printf '%s\n' "$want_body" >"$WORK/gateway/index.html"
	python3 -m http.server 18999 --bind 127.0.0.1 --directory "$WORK/gateway" >/dev/null 2>&1 &
	pid=$!
	i=0
	until curl -fsS --max-time 2 -o /dev/null http://127.0.0.1:18999/ 2>/dev/null; do
		i=$((i + 1))
		if [ "$i" -ge 20 ]; then
			echo "the sandbox server on 127.0.0.1:18999 did not start"
			kill "$pid" 2>/dev/null
			return 1
		fi
		sleep 0.5
	done
	body="$(docker run --rm --add-host host.docker.internal:host-gateway alpine:3 \
		wget -q -T 5 -O - http://host.docker.internal:18999/ 2>&1)"
	kill "$pid" 2>/dev/null
	wait "$pid" 2>/dev/null
	printf '%s\n' "$body"
	[ "$body" = "$want_body" ]
}
runs docker-host-gateway host_gateway
if [ "$had_alpine" = 0 ]; then
	docker image rm alpine:3 >/dev/null 2>&1 || true
fi

# Go with the race detector (cgo: gcc and libc headers).
mkdir -p "$WORK/race"
cat >"$WORK/race/main.go" <<'EOF'
package main

import (
	"fmt"
	"sync"
)

func main() {
	var mu sync.Mutex
	var wg sync.WaitGroup
	n := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); mu.Lock(); n++; mu.Unlock() }()
	}
	wg.Wait()
	fmt.Println("race build ran, n =", n)
}
EOF
printf 'module example.com/race\n\ngo 1.27\n' >"$WORK/race/go.mod"
runs go-race sh -c "cd '$WORK/race' && go build -race -o race . && ./race"

# npm ci against the registry and the shared cache.
mkdir -p "$WORK/npm"
printf '{"name":"flow-image-check","version":"1.0.0","private":true,"dependencies":{"ms":"2.1.3"}}\n' >"$WORK/npm/package.json"
runs npm-ci sh -c "cd '$WORK/npm' && npm install --package-lock-only --no-audit --no-fund --loglevel=error && npm ci --no-audit --no-fund --loglevel=error && node -e 'console.log(\"npm ci: ms\", require(\"ms/package.json\").version)'"

# Browsers through the global Playwright: Chromium headless with its sandbox on (refuses to start without a
# usable one) and a screenshot; WebKit launches and renders.
cat >"$WORK/browsers.cjs" <<'EOF'
const { chromium, webkit } = require("playwright");
const fs = require("fs");
(async () => {
  const shot = process.argv[2];
  const c = await chromium.launch({ headless: true, chromiumSandbox: true });
  const p = await c.newPage();
  await p.goto("https://example.com");
  await p.screenshot({ path: shot });
  console.log(`chromium ${c.version()} sandboxed, title "${await p.title()}", screenshot ${fs.statSync(shot).size} bytes`);
  await c.close();
  const w = await webkit.launch();
  const wp = await w.newPage();
  await wp.setContent("<h1>webkit</h1>");
  console.log(`webkit ${w.version()} rendered "${await wp.textContent("h1")}"`);
  await w.close();
})().catch((e) => { console.error(e.message || e); process.exit(1); });
EOF
# No NODE_PATH: /node_modules must make the global Playwright resolvable from anywhere, as it does for agents.
if out="$(cd "$WORK" && node browsers.cjs "$WORK/shot.png" 2>&1)"; then
	printf '%s\n' "$out" | while IFS= read -r l; do ok browsers "$l"; done
else
	bad browsers "$(printf '%s\n' "$out" | tail -n 5 | tr '\n' ' ')"
fi
# ESM too: import ignores NODE_PATH, only the node_modules walk reaches it.
runs esm-import sh -c "cd '$WORK' && node --input-type=module -e 'import { chromium } from \"playwright\"; console.log(\"import playwright:\", typeof chromium.launch)'"
# Python's Playwright drives the same browsers: a revision it does not know fails the launch.
cat >"$WORK/browser.py" <<'EOF'
import sys
from playwright.sync_api import sync_playwright

with sync_playwright() as p:
    b = p.chromium.launch(chromium_sandbox=True)
    page = b.new_page()
    page.set_content("<h1>python</h1>")
    shot = page.screenshot(path=sys.argv[1])
    print(f"chromium {b.version}, screenshot {len(shot)} bytes")
    b.close()
EOF
runs playwright-py python3 "$WORK/browser.py" "$WORK/shot-py.png"
# The renderer runs in Chromium's namespace sandbox, which needs unprivileged user namespaces.
runs userns unshare --user --map-root-user true

if [ "$FAILED" = 0 ]; then
	echo "image check passed"
else
	echo "image check FAILED"
	exit 1
fi
