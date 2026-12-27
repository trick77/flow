#!/bin/sh
# Builds the sandbox base image and publishes it under the alias flow-base (BACKEND_SANDBOX_IMAGE) in Incus' default
# project, whose images the restricted project shares (features.images=false). Runs as root on the host after
# host-setup.sh; the restricted certificate cannot publish images, so this is an admin step. Every run builds from
# scratch, but publishes only when the content manifest differs from the published image's (image property
# user.flow.manifest): the hashes of versions.sh, provision.sh, check.sh and this script, the inventory's tool
# versions, every installed Debian package's version (so security updates count) and the global npm tree. Not the
# fingerprint of images:debian/13: new upstream daily, it would force a publish every day (base-image content that
# changes without a package version change waits for the next real change). FORCE=1 publishes anyway. An unchanged
# run logs `unchanged (manifest …), nothing published` and leaves the alias and its fingerprint, so no sandbox
# rebuild follows. host-setup.sh installs the timer flow-sandbox-image.timer (daily, 04:00) that runs
# root's copy of this script (FLOW_CHECKOUT below); a run by hand skips an unchanged image too. One build at a time (/run/flow-sandbox-image.lock, taken
# before the pull): a second run stops with `another build is running`. mikefarah's yq (v4) on the host reads the
# published key (Debian's own yq prints it with quotes). Downloads come from the cache
# volume flow-image-cache in the pool (made by the first run; what changed is fetched again, the rest is reused); to
# empty it: incus storage volume delete <pool> flow-image-cache.
#
#   sh deploy/sandbox-image.sh
#
# What the image holds: the versions in image/versions.sh (the one place to bump them), installed by
# image/provision.sh: Debian 13 with systemd; Go, Node with npm, Claude Code's CLI (/usr/local/bin/claude),
# OpenCode, gh, shellcheck, uv and yq (latest releases, no pin), Playwright (Node and Python) with Chromium and WebKit (/opt/ms-playwright), the skills diagram-design and
# frontend-design (/etc/claude-code/.claude/skills, latest, no pin), Docker Engine with compose and
# buildx, rootless: the agent's own daemon in its systemd user manager (/etc/systemd/user/docker.service, socket
# /run/user/65532/docker.sock), the rootful units masked; git, make, gcc, PostgreSQL client tools and the rest of
# versions.sh's Debian list; the agent user flow (uid and gid 65532, never 1000: layout.AgentUID), not in the docker
# group, Flow's directories, and one environment for units, PAM sessions and shells (/etc/environment,
# DefaultEnvironment, profile.d). Inside the image,
# /usr/local/share/flow/ keeps versions.sh, check.sh, the inventory (tool, pinned, reported version) and the
# manifest (the content the publish key is hashed from).
# Not in it: flowd and the sidecar, which Flow pushes into the sandbox. No network configuration of its own: Flow
# writes eth0's before each start (layout.NetworkConfig), and the image's DHCP unit is removed (Docker bridges have
# no DHCP).
#
# Check a sandbox made from it (image/check.sh: versions, rootless Docker with nested NAT and a port below 1024,
# Chromium and WebKit, the race detector, npm ci):
#
#   incus exec --project flow <sandbox> -- systemd-run --quiet --wait --pipe --collect --uid=flow \
#     -p MemorySwapMax=0 sh /usr/local/share/flow/check.sh </dev/null
#
# The build instance sits on Flow's bridge like a sandbox, isolated and filtered, at BUILDER_ADDRESS: the highest
# usable address of the sandbox range, which Flow never assigns (sandbox.Network.BuilderAddress). It runs at a low
# soft CPU weight (limits.cpu.allowance=10%): an idle host builds as fast as before, under load the build yields to
# the sandbox and the other containers on the host. It is deleted when the script ends, also when it fails.
set -eu

SCRIPT=sandbox-image
DIR="$(dirname "$0")"
# Bridge, subnet, range and gateway as host-setup.sh and Flow read them (BACKEND_SANDBOX_*).
# shellcheck source=deploy/host-lib.sh
. "$DIR/host-lib.sh"

[ "$(id -u)" -eq 0 ] || die "run as root"
# One build at a time, taken before the pull below: a second run must not pull (that moves the checkout under a
# running build's hands, and the build pushes image/*.sh only later), delete the builder or publish over it. Held
# until the script ends (its fd 9 closes then), the incus exec children inherit it and end with the script. The
# re-exec below reopens fd 9 and takes the lock again: the old lock goes with the old description's close.
exec 9>/run/flow-sandbox-image.lock
flock -n 9 || die "another build is running"
# This script's hash, once per stage right after the lock: the stage the re-exec starts hashes the new script, and
# no pull may let the key claim a script that did not build this image.
script_sha="$(sha256sum "$0" | cut -c1-64)"

# Build from the upstream's state, not from the last pull: pull first (fast-forward only). PULL=0 builds what is
# checked out; a copy that is no checkout is built as is.
#
# Under the timer (FLOW_CHECKOUT, set by host-setup.sh's unit) this is root's copy in /usr/local/lib/flow, and nothing
# the pull brought runs on the host: whoever can push to the tracked branch, the sandbox's agents among them, would
# have root here otherwise. The image/ files come out of the pulled commit, never from their path (a pushed symlink
# would carry a host file into the image), and run in the builder alone. A build script changed upstream waits for
# the next host-setup.sh; until then this one goes on building.
#
# By hand the owner runs the checkout's own script: when the pull moved HEAD, the new one from the start (sh reads a
# script while running it, the rest of this one may have changed).
FLOW_CHECKOUT="${FLOW_CHECKOUT:-}"
repo="${FLOW_CHECKOUT:-$(cd "$DIR/.." && pwd)}"
owner="$(stat -c %U "$repo")"
# as_owner CMD...: runs CMD as the checkout's owner: their git credentials and config, files stay theirs, and root in
# a foreign checkout trips git's safe.directory. HOME from the passwd database on both branches: a root system service
# has none, and git under the timer would then read no ~/.gitconfig while a run by hand reads root's. Without fd 9: a
# pull may leave git's maintenance running in the background, which would hold the lock past the pull, and the re-exec
# below would be refused as a second build.
as_owner() {
	if [ "$owner" = "$(id -un)" ]; then
		HOME="$(getent passwd "$owner" | cut -d: -f6)" "$@" 9>&-
	else
		runuser -u "$owner" -- env HOME="$(getent passwd "$owner" | cut -d: -f6)" "$@" 9>&-
	fi
}
# A unit of an earlier host-setup.sh runs the checkout's script without FLOW_CHECKOUT: stopped here, before the pull.
[ -n "$FLOW_CHECKOUT" ] || ! grep -q "/$IMAGE_UNIT\$" /proc/self/cgroup ||
	die "$IMAGE_UNIT is an earlier setup's and would run pulled code as root: run deploy/host-setup.sh again, with the settings of its last run"
if [ "${PULL:-1}" = 1 ] && [ -z "${SANDBOX_IMAGE_PULLED:-}" ]; then
	if [ -e "$repo/.git" ]; then
		before="$(as_owner git -C "$repo" rev-parse HEAD </dev/null)" || die "git rev-parse failed in $repo"
		log "pulling $repo as $owner"
		as_owner git -C "$repo" pull --ff-only </dev/null ||
			die "git pull failed in $repo: fix the checkout, or PULL=0 to build what is checked out"
		after="$(as_owner git -C "$repo" rev-parse HEAD </dev/null)" || die "git rev-parse failed in $repo"
		if [ "$before" != "$after" ]; then
			log "updated to $(printf '%.12s' "$after")"
			[ -n "$FLOW_CHECKOUT" ] || SANDBOX_IMAGE_PULLED=1 exec sh "$0" "$@"
		fi
	else
		log "$repo is no git checkout: building what is there"
	fi
fi

image_dir="$repo/deploy/image"
made_image_dir=""
unit=""
manifest=""
made_builder=""
# The builder never outlives the script: not after success, not after a failure or an interrupt.
cleanup() {
	[ -z "$unit" ] || rm -f "$unit"
	[ -z "$manifest" ] || rm -f "$manifest"
	if [ -n "$made_image_dir" ]; then
		rm -f "$made_image_dir/versions.sh" "$made_image_dir/provision.sh" "$made_image_dir/check.sh"
		rmdir "$made_image_dir" || true
	fi
	[ -z "$made_builder" ] || incus delete --force "$BUILDER" </dev/null >/dev/null 2>&1 || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [ -n "$FLOW_CHECKOUT" ] && [ -e "$repo/.git" ]; then
	commit="$(as_owner git -C "$repo" rev-parse HEAD </dev/null)" || die "git rev-parse failed in $repo"
	made_image_dir="$(mktemp -d /tmp/flow-image-src.XXXXXX)"
	image_dir="$made_image_dir"
	for f in versions.sh provision.sh check.sh; do
		case "$(as_owner git -C "$repo" ls-tree "$commit" "deploy/image/$f" </dev/null)" in
		"100644 blob "* | "100755 blob "*) ;;
		*) die "deploy/image/$f is no regular file in $commit" ;;
		esac
		as_owner git -C "$repo" show "$commit:deploy/image/$f" </dev/null >"$image_dir/$f" ||
			die "deploy/image/$f could not be read from $commit"
	done
	for f in sandbox-image.sh host-lib.sh; do
		as_owner git -C "$repo" show "$commit:deploy/$f" </dev/null 2>/dev/null | cmp -s - "$DIR/$f" ||
			warn "deploy/$f changed upstream: building with the installed one; read what changed under deploy/ (diff $DIR/$f $repo/deploy/$f), then run deploy/host-setup.sh to take the new one"
	done
elif [ -z "$FLOW_CHECKOUT" ]; then
	# The key covers this script: the timer's next build with another one publishes over what this run publishes.
	for f in $IMAGE_LIB_FILES; do
		[ ! -f "$IMAGE_LIB/$f" ] || cmp -s "$IMAGE_LIB/$f" "$DIR/$f" ||
			warn "the timer builds with another $f ($IMAGE_LIB/$f) and will replace this image: run deploy/host-setup.sh to install this one"
	done
fi

for f in versions.sh provision.sh check.sh; do
	[ -f "$image_dir/$f" ] || die "$image_dir/$f missing"
done
# pin NAME PATTERN: the value versions.sh gives NAME. Read, never sourced: the file comes with the pull and must not
# run on the host.
pin() {
	v="$(sed -n "s/^$1=//p" "$image_dir/versions.sh")"
	case "$v" in
	*"
"*) die "versions.sh sets $1 more than once" ;;
	esac
	printf '%s\n' "$v" | LC_ALL=C grep -Eqx "$2" || die "versions.sh: $1 is missing or no plain value"
	printf '%s' "$v"
}
SOURCE_IMAGE="$(pin SOURCE_IMAGE 'images:[a-z0-9][a-z0-9./-]*')"
GO_VERSION="$(pin GO_VERSION '[0-9][0-9A-Za-z.+-]*')"
NODE_VERSION="$(pin NODE_VERSION '[0-9][0-9A-Za-z.+-]*')"
CLAUDE_VERSION="$(pin CLAUDE_VERSION '[0-9][0-9A-Za-z.+-]*')"
OPENCODE_VERSION="$(pin OPENCODE_VERSION '[0-9][0-9A-Za-z.+-]*')"

ALIAS="${ALIAS:-${BACKEND_SANDBOX_IMAGE:-flow-base}}"
SOURCE="${SOURCE:-$SOURCE_IMAGE}"
RESOLVERS="${BACKEND_SANDBOX_RESOLVERS:-1.1.1.1,9.9.9.9}"
BUILDER="flow-image-build"
NETWORK_UNIT=/etc/systemd/network/00-flow-eth0.network
SHARE=/usr/local/share/flow
CACHE_VOLUME=flow-image-cache
CACHE_PATH=/var/cache/flow-image
# The last published manifest on the host: only the log's diff reads it, the decision is the image property.
HOST_MANIFEST=/var/lib/flow-image/manifest

check_settings
BUILDER_ADDRESS="${BUILDER_ADDRESS:-$(builder_address)}"
ip_in "$BUILDER_ADDRESS" "$RANGE" || die "builder address $BUILDER_ADDRESS is outside the sandbox range $RANGE"

ip link show "$BRIDGE" >/dev/null 2>&1 || die "bridge $BRIDGE missing: run host-setup.sh first"

# The published key is read with mikefarah's yq (v4): without it every run sees no key and publishes, and Debian's
# own yq (a Python wrapper around jq) prints the value with quotes, so the keys would never match either.
command -v yq >/dev/null 2>&1 || die "yq is missing on the host: install mikefarah's yq (v4)"
yq --version 2>/dev/null | grep -q mikefarah ||
	die "the host's yq is not mikefarah's yq (v4): install mikefarah's yq (v4), not Debian's yq"

started="$(date +%s)"
unit="$(mktemp /tmp/flow-image-net.XXXXXX)"
manifest="$(mktemp /tmp/flow-image-manifest.XXXXXX)"

# A builder left by a killed run (SIGKILL skips the trap).
made_builder=1
incus delete --force "$BUILDER" </dev/null >/dev/null 2>&1 || true
log "creating $BUILDER from $SOURCE at $BUILDER_ADDRESS"
incus init -q "$SOURCE" "$BUILDER" --storage "$POOL" --no-profiles </dev/null
# A low soft CPU weight (a percentage, applied only under contention): an idle host builds as fast as before,
# under load the build yields to the sandbox. I/O is not weighted (no I/O weight controller in use on the host),
# and the publish's tarball is packed by the Incus daemon outside the builder, so it is not covered either.
incus config set "$BUILDER" limits.cpu.allowance=10% </dev/null
# For the journal only: the source image's fingerprint is new upstream daily and never enters the manifest.
src_fp="$(incus config get "$BUILDER" volatile.base_image </dev/null 2>/dev/null || true)"
if [ -n "$src_fp" ]; then
	log "source image ${src_fp%"${src_fp#????????????}"} (information only)"
fi
# The download cache (provision.sh): a custom volume, not a host directory, so Incus maps it like the builder's
# root filesystem (idmapped mounts are not on every pool). No size: the dir driver refuses one, on btrfs it would
# switch quotas on for the whole filesystem; provision.sh's prune bounds it to one build.
if ! incus storage volume show "$POOL" "$CACHE_VOLUME" </dev/null >/dev/null 2>&1; then
	log "creating the download cache $CACHE_VOLUME"
	incus storage volume create "$POOL" "$CACHE_VOLUME" </dev/null >/dev/null
fi
incus config device add "$BUILDER" cache disk pool="$POOL" source="$CACHE_VOLUME" path="$CACHE_PATH" \
	</dev/null >/dev/null
incus config device add "$BUILDER" eth0 nic nictype=bridged parent="$BRIDGE" name=eth0 \
	security.port_isolation=true security.mac_filtering=true security.ipv4_filtering=true \
	ipv4.address="$BUILDER_ADDRESS" </dev/null >/dev/null
{
	printf '[Match]\nName=eth0\n\n[Network]\nAddress=%s/%s\nGateway=%s\n' "$BUILDER_ADDRESS" "${SUBNET#*/}" "$GATEWAY"
	printf '%s\n' "$RESOLVERS" | tr ',' '\n' | sed 's/^ *//; s/ *$//; /^$/d; s/^/DNS=/'
	printf 'LinkLocalAddressing=no\nIPv6AcceptRA=no\n'
} >"$unit"
# Pushed files are root's: without --uid/--gid Incus keeps the source file's owner (measured: a checkout owned by
# uid 1234 lands as 1234).
incus file push -q --uid 0 --gid 0 --mode 0644 "$unit" "$BUILDER$NETWORK_UNIT" </dev/null
incus start "$BUILDER" </dev/null

# Wait for the network: apt needs DNS and a route.
i=0
until incus exec "$BUILDER" -- getent hosts deb.debian.org </dev/null >/dev/null 2>&1; do
	i=$((i + 1))
	[ "$i" -le 60 ] || die "no network in $BUILDER after 60 s"
	sleep 1
done

log "provisioning (image/provision.sh)"
incus exec "$BUILDER" -- install -d -m 0755 "$SHARE" </dev/null
for f in versions.sh provision.sh check.sh; do
	incus file push -q --uid 0 --gid 0 --mode 0644 "$image_dir/$f" "$BUILDER$SHARE/$f" </dev/null
done
incus exec "$BUILDER" -- sh "$SHARE/provision.sh" </dev/null
incus exec "$BUILDER" -- rm -f "$SHARE/provision.sh" </dev/null
# The unpinned tools' versions this build resolved (the inventory's second column), for the image's description.
inventory="$(incus file pull "$BUILDER$SHARE/inventory" - </dev/null)"
unpinned="$(printf '%s\n' "$inventory" |
	awk -F '\t' '$1 == "gh" || $1 == "shellcheck" || $1 == "uv" || $1 == "yq" { printf ", %s %s", $1, $2 }')"
# This build's manifest (provision.sh) with this script appended: its post-processing is part of the content, so
# the key covers it too. Appended at the end, the file stays as provision.sh sorted it.
incus file pull "$BUILDER$SHARE/manifest" - </dev/null >"$manifest"
printf 'script\tsandbox-image.sh\t%s\n' "$script_sha" >>"$manifest"
key="$(sha256sum "$manifest" | cut -c1-64)"
# The published key (image property user.flow.manifest): no alias or a failed call reads as empty = changed.
published="$(incus image show "$ALIAS" </dev/null 2>/dev/null | yq '.properties["user.flow.manifest"] // ""' || true)"
FORCE="${FORCE:-0}"
if [ -n "$published" ] && [ "$published" = "$key" ] && [ "$FORCE" != 1 ]; then
	log "unchanged (manifest $(printf '%.12s' "$key")), nothing published"
	exit 0
fi
# For the journal only: what changed since the last publish (the decision is the image property).
if [ -f "$HOST_MANIFEST" ]; then
	changes="$(diff "$HOST_MANIFEST" "$manifest" || true)"
	if [ -n "$changes" ]; then
		log "changed since the last published manifest ($HOST_MANIFEST):"
		printf '%s\n' "$changes" | sed 's/^/    /'
	else
		log "no lines differ from the last published manifest, publishing anyway"
	fi
else
	log "no earlier manifest to compare with ($HOST_MANIFEST)"
fi

log "publishing as $ALIAS"
incus stop "$BUILDER" </dev/null
# Nor the cache: publish never exports a custom volume, but its mount point stays in the root filesystem.
incus config device remove "$BUILDER" cache </dev/null >/dev/null
incus file delete "$BUILDER$CACHE_PATH" </dev/null 2>/dev/null || true
# Neither the builder's address nor the image's DHCP unit belong in the image.
incus file delete "$BUILDER$NETWORK_UNIT" </dev/null
incus file delete "$BUILDER/etc/systemd/network/eth0.network" </dev/null 2>/dev/null || true
# Nor the builder's machine identity (measured: every sandbox of an earlier image had the builder's machine id) or
# its journal, which is filed under that id. An empty /etc/machine-id makes systemd generate a new id on each
# sandbox's first boot.
machine_id="$(incus file pull "$BUILDER/etc/machine-id" - </dev/null 2>/dev/null | tr -cd '0-9a-f')"
empty="$(mktemp /tmp/flow-image-empty.XXXXXX)"
incus file push -q --uid 0 --gid 0 --mode 0444 "$empty" "$BUILDER/etc/machine-id" </dev/null
rm -f "$empty"
if [ -n "$machine_id" ]; then
	incus file delete -f "$BUILDER/var/log/journal/$machine_id" </dev/null 2>/dev/null || true
fi
# Other per-machine secrets systemd makes at boot, so neither the builder nor an earlier instance shares them with the sandbox.
for f in /var/lib/systemd/random-seed /var/lib/systemd/credential.secret; do
	incus file delete "$BUILDER$f" </dev/null 2>/dev/null || true
done
# The alias stays on the old image until the new one is published (--reuse moves it then), so Flow always has a
# base image, also when publishing fails. Incus 6.0.4's --reuse also deletes the superseded image (measured); one
# that is left is deleted here. Instances made from it do not need it.
image_fp() { incus image info "$1" </dev/null 2>/dev/null | awk '/^Fingerprint:/ { print $2 }'; }
old_fp="$(image_fp "$ALIAS")"
incus publish -q "$BUILDER" --alias "$ALIAS" --reuse \
	description="Flow sandbox base ($(date -u +%Y-%m-%d), Go $GO_VERSION, Node $NODE_VERSION, Claude Code $CLAUDE_VERSION, OpenCode $OPENCODE_VERSION$unpinned)" \
	user.flow.manifest="$key" \
	</dev/null
new_fp="$(image_fp "$ALIAS")"
if [ -n "$old_fp" ] && [ "$old_fp" != "$new_fp" ] && [ -n "$(image_fp "$old_fp")" ]; then
	log "deleting the superseded image ${old_fp%"${old_fp#????????????}"}"
	incus image delete "$old_fp" </dev/null
fi
# The manifest of the publish just made, on the host for the next run's log diff. Atomic in its own directory: a
# half file would fake changes there.
mkdir -p "$(dirname "$HOST_MANIFEST")"
cat "$manifest" >"$HOST_MANIFEST.flow-tmp"
chmod 0644 "$HOST_MANIFEST.flow-tmp"
mv -f "$HOST_MANIFEST.flow-tmp" "$HOST_MANIFEST"
log "done in $(($(date +%s) - started)) s: $(incus image list "$ALIAS" --format csv -c lfs </dev/null)"
