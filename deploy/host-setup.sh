#!/bin/sh
# Prepares a systemd host that already runs Docker behind firewalld for Flow's sandbox, without touching anything
# it did not create. Run by the owner by hand, as root, never by Flow:
#
#   sh deploy/host-setup.sh --dry-run    prints what it would change, changes nothing
#   sh deploy/host-setup.sh              applies, then verifies
#   sh deploy/host-teardown.sh           the reverse (see there)
#
# What it adds (docs/network.md, "Sandbox network"; measured in the lab, flow-net-findings):
#   1. Docker network $DOCKER_NETWORK on bridge $BRIDGE ($SUBNET, Docker allocating only from $DOCKER_RANGE): Docker
#      provides forwarding, masquerading, the firewalld zone `docker` and the separation from other Docker networks.
#   2. firewalld policies flow-sb-host (the sandbox range may not reach the host), flow-sb-docker (nor other
#      Docker bridges, including a routed hairpin back onto $BRIDGE),
#      flow-sb-lan (nor $LAN_DESTINATIONS behind the host: LAN, cloud metadata; the internet stays reachable; but
#      Flow's egress proxy, $CONTAINER_ADDRESS:$EGRESS_PORT, and the egress gate, $EGRESS_ADDRESS:$EGRESS_PORT, accepts
#      ahead of the 172.16/12 reject) and
#      flow-sb-incus (no container but Flow's, $CONTAINER_ADDRESS, reaches the Incus API at $INCUS_LISTEN: every
#      Docker bridge is in zone `docker`, and a client certificate alone was the only bar before). Matched by source
#      address: a container on $DOCKER_NETWORK with raw sockets could forge it or take the address over on the
#      bridge (not measured); Incus' client certificate stays the other bar.
#   2b. With EGRESS_LOCK=1 the egress lock, firewalld policy flow-sb-egress: the sandbox's address
#      (BACKEND_SANDBOX_ADDRESS) reaches nothing outside $SUBNET, DNS included, so its only way out is Flow's proxy
#      (docs/deploy.md, "Sandbox egress": only once Flow's switch is on and its log looked sane). Recorded
#      (`egress-lock`, `egress-lock-address IP`): later runs keep lock and address without the variables, only
#      BACKEND_SANDBOX_ADDRESS moves it; EGRESS_LOCK=0 removes it. The image builder's address is not locked.
#   3. One DOCKER-USER rule: the sandbox may not reach other containers' published ports (firewalld accepts DNAT'd
#      traffic before any policy). Persistence: the systemd unit flow-sandbox-published.service, bound to
#      docker.service (WantedBy + PartOf + After) and ordered before incus.service, inserts it once Docker has made
#      DOCKER-USER (at boot, before Incus autostarts the sandbox) and checks it again whenever Docker restarts.
#      Chosen as the least invasive: it owns exactly this one rule; the teardown deletes it.
#      Rejected: iptables-persistent (saves and restores the whole ruleset, fighting Docker and firewalld over
#      theirs), firewalld direct rules (deprecated; applied when firewalld starts, before Docker made the chain).
#      Docker itself never flushes DOCKER-USER (measured: restart, firewalld reload, network re-create).
#   3b. No IPv6 on $BRIDGE (host-lib.sh, IPV6_NFT): the nftables table `bridge flow_sandbox` drops every IPv6
#      (and VLAN-tagged) frame entering it, without br_netfilter and before any route; the host's side of the bridge gets
#      disable_ipv6=1 (none on a kernel without IPv6). Kept by the unit flow-sandbox-ipv6.service, bound to
#      docker.service like the rule's unit; applied before the policies change (an upgrade's reload drops the
#      earlier zone-wide IPv6 reject).
#      Other Docker networks keep their IPv6 untouched (firewalld rejects no IPv6: its rules cannot name a bridge).
#   4. Incus (containers only; installed with apt-get as incus-base when missing, before any other change, elsewhere
#      install it first) without any managed network; the storage pool $BACKEND_INCUS_POOL (when missing); the API
#      on $INCUS_LISTEN (default: $BRIDGE's gateway, which Flow's container reaches and the sandbox does not). The
#      project's default profile gets its root disk on that pool; a root disk on another pool is refused, never
#      re-pointed.
#      The pool is a dir pool under $INCUS_DIR (no size limit: it can fill the filesystem it lies on;
#      docs/deploy.md), or with POOL_PATH an existing btrfs filesystem the owner made and
#      mounted himself (docs/deploy.md, "Sizing a dedicated host"), handed to Incus by path (`source=<path>`, as
#      Incus' storage pool how-to documents it). This setup never formats, wipes or mounts anything. Refused unless
#      the path exists, is a directory on btrfs, is not on a non-btrfs root filesystem, and is empty (or holds what
#      an earlier run with this manifest started); a pool made on another path is refused, never moved. POOL_PATH is
#      needed on the first run only: later runs read it from the manifest. An existing
#      pool of any driver (a loop file of earlier setups included) is left as it is.
#   5. systemd drop-in: incus.service starts after Docker has made $BRIDGE (else autostart fails three times and
#      leaves the sandbox stopped; measured), waiting at most 120 s. The unit flow-incus-listen.service (bound to
#      docker.service like the rule's unit, after incus.service) makes Incus listen on $INCUS_LISTEN once the
#      address exists: Incus started before it (Docker slow at boot) tries once more after 30 s and then never.
#   6. The restricted Incus project $PROJECT and Flow's client certificate, trusted for that project only. The
#      project needs restricted.devices.nic=allow: a restricted project refuses NICs on an unmanaged bridge
#      ("Only managed network devices are allowed", measured), and Incus has nothing narrower. $CERT_DIR (client
#      certificate and key, Incus' server certificate) belongs to $CERT_OWNER, the uid Flow's container runs as and
#      reads them with through a read-only mount; set again on every run.
#   7. The daily sandbox base image build (docs/deploy.md, "Sandbox base image"): the service $IMAGE_UNIT runs
#      root's copy of deploy/sandbox-image.sh in $IMAGE_LIB, made here; it pulls this checkout and takes only the
#      image's own files from it, which run in the builder. The timer $IMAGE_TIMER starts it daily (04:00 plus
#      up to 30 min random delay, caught up after downtime). Only the timer is enabled here: a build takes minutes
#      and is never started by this setup. sandbox-image.sh reads the published manifest key with yq, so yq must be
#      on the host.
#   Flow's container (not made here) joins $DOCKER_NETWORK at $CONTAINER_ADDRESS (compose.yaml) to dial flowd and
#   Incus, and must also be on the reverse proxy's network, where the proxy reaches it (Traefik: label
#   traefik.docker.network=<the proxy's network>). Flow refuses every browser request arriving over $DOCKER_NETWORK,
#   which the sandbox reaches at L2; with no other network it answers nothing and logs that at start. A Flow container
#   made before flow-sb-incus existed has another address: `docker compose up -d` makes it again.
#
# Required, else it refuses before changing anything (preflight in host-lib.sh): firewalld on nftables with
# Docker's zone `docker`, Docker on iptables-nft as docker.service, FORWARD's policy DROP with DOCKER-USER before
# DOCKER-FORWARD, Incus (if installed) as incus.service without a managed network, a free $SUBNET; Incus installed
# or installable with apt-get (a candidate for each package), openssl and sha256sum, btrfs tooling for a new pool
# on POOL_PATH.
# Asked, never guessed: a third party's chain kept first in FORWARD (a ban or intrusion-prevention tool's). While
# FORWARD jumps to any chain that is not Docker's (first or further down, any matches) and nothing is recorded, the
# setup refuses before any change, names them and asks: BAN_CHAIN=<name> (that chain must stay first) or BAN_CHAIN=
# (none needs to). Without such jumps it proceeds and records nothing. The answer is recorded (`ban-chain NAME`,
# `ban-chain-none`), so later runs and the teardown need no variable. A named chain must exist and be first now;
# the setup waits up to $BAN_WAIT s after applying for its owner to put it first again, and its churn is shown in
# the difference. A recorded name never switches off, also while its owner restarts it (refused until it is back).
#
# Safety: records a baseline of the whole ruleset and firewalld's zones and policies before the first firewall
# change ($STATE_DIR/baseline, written once) and a snapshot before each run (after an Incus install, to keep the
# window short); after applying (and the wait for a kept-first chain) it prints the difference and fails on anything Flow's
# changes do not explain, except what OTHER_CHURN names (shown, not counted; default none). It writes a manifest
# of what it creates, each entry before the thing is made, so the teardown removes exactly that, also after an
# interrupted run. A re-run completes what is missing, the DOCKER-USER rule included.
#
# Settings (environment): BACKEND_SANDBOX_BRIDGE, _SUBNET, _RANGE, _GATEWAY, BACKEND_INCUS_POOL
# and BACKEND_INCUS_PROJECT as Flow reads them (PROJECT overrides the latter); DOCKER_NETWORK, DOCKER_RANGE,
# BAN_CHAIN (empty: none), BAN_REQUIRE, BAN_WAIT, INCUS_LISTEN, CONTAINER_ADDRESS, EGRESS_ADDRESS, EGRESS_PORT,
# EGRESS_LOCK (1 lock, 0 unlock, unset as recorded), BACKEND_SANDBOX_ADDRESS (as Flow reads it), INCUS_DIR, CERT_DIR,
# CERT_OWNER,
# POOL_PATH (empty: the path an earlier run recorded in the manifest, else a dir pool), STATE_DIR, OTHER_CHURN.
# Defaults in host-lib.sh.
set -eu

SCRIPT=host-setup
# The settings this run's environment holds set whose values the image build uses: the ones sandbox-image.sh
# itself reads, and the three the topology checks around them read (DOCKER_RANGE, CONTAINER_ADDRESS and EGRESS_ADDRESS
# are only validated there too, but their defaults can fail that check against a carried subnet or range). Snapshotted here:
# host-lib.sh below settles defaults into some of these names. One Environment= line each goes into the build's
# unit (section 7), unset ones none: the build keeps its defaults. Out on purpose: INCUS_LISTEN, EGRESS_PORT,
# EGRESS_LOCK, BACKEND_SANDBOX_ADDRESS and OTHER_CHURN (sandbox-image.sh only hands them to check_settings for
# validation, and their defaults validate fine), PULL (the unit's own line, the timer must pull) and FORCE (a flag
# of one run by hand).
IMAGE_SETTINGS=""
for name in BACKEND_SANDBOX_BRIDGE BACKEND_SANDBOX_SUBNET BACKEND_SANDBOX_RANGE BACKEND_SANDBOX_GATEWAY \
	BACKEND_INCUS_POOL DOCKER_RANGE CONTAINER_ADDRESS EGRESS_ADDRESS BACKEND_SANDBOX_IMAGE ALIAS SOURCE \
	BACKEND_SANDBOX_RESOLVERS BUILDER_ADDRESS; do
	if eval "[ -n \"\${$name+x}\" ]"; then
		IMAGE_SETTINGS="$IMAGE_SETTINGS $name"
	fi
done
# The checkout this runs from: the image build pulls it and takes deploy/image/ out of the pulled commit.
CHECKOUT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck source=deploy/host-lib.sh
. "$(dirname "$0")/host-lib.sh"

for arg in "$@"; do
	case "$arg" in
	--dry-run) DRY_RUN=1 ;;
	*) die "unknown argument $arg (only --dry-run)" ;;
	esac
done
[ "$(id -u)" -eq 0 ] || die "run as root"
# Settings of the loop-file pool that is gone: an old command line must not silently get another pool.
[ -z "${POOL_SIZE+x}${POOL_DRIVER+x}" ] ||
	die "POOL_SIZE and POOL_DRIVER are gone: set POOL_PATH to a btrfs filesystem for a btrfs pool, or leave it unset for a dir pool"

check_settings
manifest_settings
# The image build's unit (section 7) carries this run's settings and the checkout's path: refused here, next to the
# preflight and before anything changes (the header promises it). systemd takes an Environment= value as typed (splits at whitespace, expands % and $, quotes with " and \), so a path or value
# holding whitespace, ", \, % or $ would arrive mangled in the build. The resolvers go in whitespace-stripped
# (sandbox-image.sh takes them so), every other value as it is.
env_unsafe() { printf '%s' "$1" | LC_ALL=C grep -qz '[[:space:]"\\%$]'; }
if env_unsafe "$CHECKOUT"; then
	die "$CHECKOUT holds whitespace, %, \$, \" or \\: systemd would mangle it on an Environment= line; move the checkout elsewhere"
fi
env_text=""
value="" # assigned by the eval below (shellcheck cannot follow that)
for name in $IMAGE_SETTINGS; do
	eval "value=\${$name}"
	if [ "$name" = BACKEND_SANDBOX_RESOLVERS ]; then
		value="$(printf '%s' "$value" | tr -d '[:space:]')"
	fi
	if env_unsafe "$value"; then
		die "$name='$value' holds whitespace, %, \$, \" or \\: systemd would mangle it on an Environment= line; set $name without those"
	fi
	env_text="$env_text
Environment=$name=$value"
done
# A pool the setup made on a path: later runs take that path from the manifest, every check as if it were given.
if [ -z "$POOL_PATH" ]; then
	POOL_PATH="$(pool_path_line "$POOL")"
	[ -z "$POOL_PATH" ] || log "pool $POOL: POOL_PATH from the manifest: $POOL_PATH"
fi
ban_from_manifest
preflight
egress_address
# The bridge family with meta ibrname (Incus' own filters need the family too); -c changes nothing.
nft -c "$IPV6_NFT" >/dev/null 2>&1 ||
	die "nftables cannot load Flow's bridge table (bridge family, meta ibrname): $(nft -c "$IPV6_NFT" 2>&1 | head -n 1)"
for n in $(docker network ls -q --filter driver=bridge); do
	if [ "$(docker network inspect -f '{{.EnableIPv6}}' "$n")" = true ]; then
		log "Docker network $(docker network inspect -f '{{.Name}}' "$n") has IPv6: left alone, IPv6 is dropped on $BRIDGE only"
	fi
done
# Incus, or what installs it, and the tools the later steps need: checked before anything changes.
pkgs="incus-base incus-client openssl"
[ -n "$POOL_PATH" ] && pkgs="$pkgs btrfs-progs"
# apt_candidate PKG: apt's lists hold an installable version (apt-cache prints "Candidate: (none)" for a package it
# knows without one, nothing for one it does not know).
apt_candidate() {
	cand="$(apt-cache policy "$1" 2>/dev/null | awk '$1 == "Candidate:" { print $2 }')"
	[ -n "$cand" ] && [ "$cand" != "(none)" ]
}
if command -v incus >/dev/null 2>&1; then
	for c in openssl sha256sum; do
		command -v "$c" >/dev/null 2>&1 || die "$c not found (Flow's client certificate needs it)"
	done
	if incus info </dev/null >/dev/null 2>&1; then
		[ -f "$INCUS_DIR/server.crt" ] || die "no $INCUS_DIR/server.crt: set INCUS_DIR to Incus' directory"
		if [ -n "$POOL_PATH" ] && ! incus storage show "$POOL" </dev/null >/dev/null 2>&1; then
			command -v btrfs >/dev/null 2>&1 || die "btrfs not found: install btrfs-progs for the pool $POOL on POOL_PATH"
		fi
		# Flow creates the sandbox from the project's default profile: its root disk must be on the configured pool.
		# Never re-pointed here: a sandbox made since keeps its disk on the old pool.
		root_pool="$(incus profile device get default root pool --project "$PROJECT" </dev/null 2>/dev/null || true)"
		[ -z "$root_pool" ] || [ "$root_pool" = "$POOL" ] ||
			die "project $PROJECT's default profile puts root disks on pool $root_pool, not $POOL (BACKEND_INCUS_POOL): set BACKEND_INCUS_POOL=$root_pool, or move the sandbox and the profile's root device by hand"
	fi
else
	for c in apt-get apt-cache; do
		command -v "$c" >/dev/null 2>&1 ||
			die "Incus is not installed and there is no $c to install it: install Incus (no managed network) first"
	done
	for pkg in $pkgs; do
		apt_candidate "$pkg" ||
			die "package $pkg cannot be installed (no candidate in apt's lists): run apt-get update, or install Incus (no managed network) first"
	done
fi

# The pool on the owner's btrfs filesystem (POOL_PATH), checked before anything changes, in a dry run too. Nothing
# here or later formats, wipes or mounts: the filesystem and its mount are the owner's.
pool_path_check() {
	command -v findmnt >/dev/null 2>&1 || die "findmnt not found (POOL_PATH needs it)"
	# One spelling for the manifest and Incus' source.
	[ "$POOL_PATH" = / ] || POOL_PATH="${POOL_PATH%/}"
	case "$POOL_PATH" in
	/*) ;;
	*) die "POOL_PATH must be an absolute path: $POOL_PATH" ;;
	esac
	rec="$(pool_path_line "$POOL")"
	[ -z "$rec" ] || [ "$rec" = "$POOL_PATH" ] ||
		die "the setup made pool $POOL on $rec (manifest $MANIFEST), POOL_PATH says $POOL_PATH: a pool is never moved"
	[ -e "$POOL_PATH" ] || die "POOL_PATH $POOL_PATH does not exist (create and mount the btrfs filesystem first: docs/deploy.md, 'Sizing a dedicated host')"
	[ -d "$POOL_PATH" ] || die "POOL_PATH $POOL_PATH is not a directory"
	fstype="$(stat -f -c %T "$POOL_PATH")"
	[ "$fstype" = btrfs ] ||
		die "POOL_PATH $POOL_PATH is on $fstype, not btrfs (nothing mounted there? a device missing at boot: docs/deploy.md, 'Sizing a dedicated host')"
	# The filesystem the path lies on: not the root filesystem, unless that is btrfs itself.
	fs_root="$(findmnt -nro TARGET -T "$POOL_PATH")"
	if [ "$fs_root" = / ] && [ "$(findmnt -nro FSTYPE --mountpoint /)" != btrfs ]; then
		die "POOL_PATH $POOL_PATH lies on the root filesystem, which is not btrfs"
	fi
	if command -v incus >/dev/null 2>&1 && incus storage show "$POOL" </dev/null >/dev/null 2>&1; then
		src="$(incus storage get "$POOL" source </dev/null)"
		[ "$(incus storage show "$POOL" </dev/null | awk '$1 == "driver:" { print $2 }')" = btrfs ] && [ "$src" = "$POOL_PATH" ] ||
			die "pool $POOL exists elsewhere (source '$src'), not on POOL_PATH $POOL_PATH: choose another BACKEND_INCUS_POOL, or leave POOL_PATH unset for this pool"
		log "pool $POOL is on $POOL_PATH (btrfs, mounted at $fs_root): nothing to create"
		return 0
	fi
	# Empty, or what an earlier run with this manifest started there (Incus' own directories, a create cut short).
	if [ -n "$(find "$POOL_PATH" -mindepth 1 -maxdepth 1 -print -quit)" ] && [ "$rec" != "$POOL_PATH" ]; then
		die "POOL_PATH $POOL_PATH is not empty: $(find "$POOL_PATH" -mindepth 1 -maxdepth 1 | head -n 5 | tr '\n' ' ')"
	fi
	log "pool $POOL: on the btrfs filesystem at $POOL_PATH (mounted at $fs_root); nothing is formatted or mounted"
}
if [ -n "$POOL_PATH" ]; then
	pool_path_check
fi

# The Docker network: either ours with exactly these settings, or absent with its subnet free.
net_want="$SUBNET $DOCKER_RANGE $GATEWAY $BRIDGE"
if docker network inspect "$DOCKER_NETWORK" >/dev/null 2>&1; then
	net_have="$(docker network inspect -f '{{range .IPAM.Config}}{{.Subnet}} {{.IPRange}} {{.Gateway}}{{end}} {{index .Options "com.docker.network.bridge.name"}}' "$DOCKER_NETWORK")"
	[ "$net_have" = "$net_want" ] || die "Docker network $DOCKER_NETWORK exists as '$net_have', not '$net_want'"
	net_new=0
else
	[ -z "$(ip -4 route show root "$SUBNET")" ] || die "$SUBNET is in use on this host: $(ip -4 route show root "$SUBNET" | head -n 1)"
	covering="$(ip -4 route show match "$SUBNET" | grep -v '^default' || true)"
	[ -z "$covering" ] || die "a route covers $SUBNET: $covering"
	! ip link show "$BRIDGE" >/dev/null 2>&1 || die "an interface $BRIDGE exists already"
	net_new=1
fi
# An existing policy of ours may be incomplete (a run interrupted while making it) but must hold no rule of
# anyone else's: what is missing is added below.
policy_exists() { firewall-cmd --permanent --get-policies | tr ' ' '\n' | grep -qx "$1"; }
# Rules of Flow's earlier settings or versions are not foreign (own_stale, host-lib.sh): policy() removes them.
for p in $POLICIES $POLICY_EGRESS; do
	policy_exists "$p" || continue
	foreign="$(firewall-cmd --permanent --policy="$p" --list-rich-rules | while IFS= read -r r; do
		[ -z "$r" ] || policy_rules "$p" | grep -qxF "$r" || own_stale "$p" "$r" || printf '%s; ' "$r"
	done)"
	[ -z "$foreign" ] || die "firewalld policy $p holds rules that are not Flow's: $foreign remove them by hand"
done

# Everything is recorded in the manifest before it is made, so an interrupted run leaves nothing the teardown does
# not know (it skips what it finds missing).
if [ "$DRY_RUN" = 0 ]; then
	mkdir -p "$STATE_DIR"
	chmod 0700 "$STATE_DIR"
fi
# The decision on a chain kept first in FORWARD: from now on the teardown and every later setup follow it
# (ban_from_manifest).
[ "$BAN_SEEN" = 0 ] || record "ban-chain $BAN_CHAIN"
[ "$BAN_NONE" = 0 ] || record "ban-chain-none"

# Incus first, containers only, no managed network (no dnsmasq): the slowest step stays out of the window the
# verification compares (others' changes in it would count), and a failing install changes no firewall.
if ! command -v incus >/dev/null 2>&1; then
	log "installing $pkgs"
	record "package incus"
	run apt-get update -qq
	# shellcheck disable=SC2086 # the package list is meant to split
	run env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends $pkgs
	if [ "$DRY_RUN" = 0 ]; then
		for c in incus openssl sha256sum; do
			command -v "$c" >/dev/null 2>&1 || die "$c not found after installing $pkgs"
		done
	fi
fi

if [ "$DRY_RUN" = 0 ]; then
	RUN_DIR="$STATE_DIR/run-$(date -u +%Y%m%dT%H%M%SZ)"
	snapshot "$RUN_DIR/before"
	if [ ! -d "$BASELINE" ]; then
		cp -R "$RUN_DIR/before" "$BASELINE"
		log "baseline recorded: $BASELINE/rules ($(wc -l <"$BASELINE/rules" | tr -d ' ') lines)"
	fi
fi

# 1. Docker network.
if [ "$net_new" = 1 ]; then
	log "creating Docker network $DOCKER_NETWORK ($SUBNET on $BRIDGE, Docker allocates from $DOCKER_RANGE)"
	record "docker-network $DOCKER_NETWORK"
	run docker network create --driver bridge --subnet "$SUBNET" --ip-range "$DOCKER_RANGE" --gateway "$GATEWAY" \
		-o com.docker.network.bridge.name="$BRIDGE" "$DOCKER_NETWORK"
fi

# 3b (header). No IPv6 on the bridge, and its unit, before any policy changes: on an upgrade the reload below
# takes the earlier zone-wide IPv6 reject away, and a running sandbox must not see a gap. The table needs no
# bridge; the sysctl waits for it (ip link, as Incus' drop-in), and a kernel without IPv6 (ipv6.disable=1: no
# /proc/sys/net/ipv6) has none to switch off. $$ is systemd's escape for a literal $.
if ! nft list table bridge "$IPV6_TABLE" >/dev/null 2>&1; then
	record "nft-table $IPV6_TABLE"
elif ! recorded "nft-table $IPV6_TABLE"; then
	log "nftables table bridge $IPV6_TABLE exists, not made by a setup with $STATE_DIR: completed if needed, not recorded"
fi
sysctl_file="$(ipv6_sysctl)"
# Docker's value was 0 (the teardown restores it while the bridge stays); recorded before the unit changes it.
if ipv6_kernel && { [ ! -e "$sysctl_file" ] || [ "$(cat "$sysctl_file")" != 1 ]; }; then
	record "ipv6-off $BRIDGE"
fi
unit6_text="[Unit]
Description=Flow: no IPv6 on $BRIDGE (nftables table bridge $IPV6_TABLE, disable_ipv6)
After=docker.service
PartOf=docker.service
Before=incus.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=nft '$IPV6_NFT'
ExecStart=/bin/sh -c 'i=0; until ip link show $BRIDGE >/dev/null 2>&1; do [ \$\$i -lt 120 ] || { echo \"$BRIDGE missing after 120s\" >&2; exit 1; }; i=\$\$((i+1)); sleep 1; done; [ -d $IPV6_PROC ] || exit 0; echo 1 >$sysctl_file'

[Install]
WantedBy=docker.service"
if put_file "$IPV6_UNIT_FILE" 0644 "$unit6_text" "unit $IPV6_UNIT"; then
	run systemctl daemon-reload
	run systemctl restart "$IPV6_UNIT"
fi
if ! systemctl is-enabled --quiet "$IPV6_UNIT" 2>/dev/null || ! systemctl is-active --quiet "$IPV6_UNIT"; then
	log "enabling $IPV6_UNIT"
	run systemctl enable --now --quiet "$IPV6_UNIT"
fi
# On every run, as for the DOCKER-USER rule: a ruleset flushed or a bridge re-created since the unit started.
if ! ipv6_table_ok; then
	log "loading nftables table bridge $IPV6_TABLE (IPv6 dropped on $BRIDGE)"
	run nft "$IPV6_NFT"
fi
if ipv6_kernel && [ -e "$sysctl_file" ] && [ "$(cat "$sysctl_file")" != 1 ]; then
	log "switching IPv6 off on $BRIDGE"
	run sh -c 'echo 1 >"$1"' sh "$sysctl_file"
fi

# 2. firewalld policies, permanent (survive reloads, restarts and Docker restarts; measured). Each one this run
# makes is recorded before it is made (one found is completed, not recorded) and completed piece by piece, so an
# interrupted run leaves nothing the next run or the teardown does not know: flow-sb-host (range -> host),
# flow-sb-docker (range -> other Docker bridges), flow-sb-lan (range -> private, link-local and
# shared networks behind the host, which the host would forward; the internet stays reachable), flow-sb-incus (any container but Flow's -> the Incus API).
reload=0
policy() {
	name="$1"
	egress="$(policy_egress "$name")"
	# Recorded only when this run makes it (before it does), as the network and the project: a policy found that
	# this state directory never recorded was made by another setup (another STATE_DIR), and the teardown with this
	# manifest must leave it. One recorded by an earlier run here stays ours.
	if ! policy_exists "$name"; then
		record "policy $name"
		log "creating firewalld policy $name (zone docker -> $egress)"
		run firewall-cmd -q --permanent --new-policy="$name"
		reload=1
		if [ "$DRY_RUN" = 1 ]; then
			run firewall-cmd -q --permanent --policy="$name" --set-priority=-10
			run firewall-cmd -q --permanent --policy="$name" --add-ingress-zone=docker
			run firewall-cmd -q --permanent --policy="$name" --add-egress-zone="$egress"
			policy_rules "$name" | while IFS= read -r rule; do
				run firewall-cmd -q --permanent --policy="$name" --add-rich-rule="$rule"
			done
			return 0
		fi
	elif ! recorded "policy $name"; then
		log "firewalld policy $name exists, not made by a setup with $STATE_DIR: completed if needed, not recorded (the teardown leaves it)"
	fi
	if [ "$(firewall-cmd --permanent --policy="$name" --get-priority)" != -10 ]; then
		run firewall-cmd -q --permanent --policy="$name" --set-priority=-10
		reload=1
	fi
	if ! firewall-cmd -q --permanent --policy="$name" --query-ingress-zone=docker; then
		run firewall-cmd -q --permanent --policy="$name" --add-ingress-zone=docker
		reload=1
	fi
	if ! firewall-cmd -q --permanent --policy="$name" --query-egress-zone="$egress"; then
		run firewall-cmd -q --permanent --policy="$name" --add-egress-zone="$egress"
		reload=1
	fi
	missing="$(policy_rules "$name" | while IFS= read -r rule; do
		firewall-cmd -q --permanent --policy="$name" --query-rich-rule="$rule" || printf '%s\n' "$rule"
	done)"
	if [ -n "$missing" ]; then
		log "completing firewalld policy $name"
		printf '%s\n' "$missing" | while IFS= read -r rule; do
			run firewall-cmd -q --permanent --policy="$name" --add-rich-rule="$rule"
		done
		reload=1
	fi
	stale="$(firewall-cmd --permanent --policy="$name" --list-rich-rules | while IFS= read -r rule; do
		[ -z "$rule" ] || policy_rules "$name" | grep -qxF "$rule" || printf '%s\n' "$rule"
	done)"
	if [ -n "$stale" ]; then
		log "removing firewalld policy $name's rules of earlier settings"
		printf '%s\n' "$stale" | while IFS= read -r rule; do
			run firewall-cmd -q --permanent --policy="$name" --remove-rich-rule="$rule"
		done
		reload=1
	fi
}
for p in $POLICIES; do
	policy "$p"
done
# The egress lock: made while wanted (recorded first, so later runs keep it without EGRESS_LOCK); EGRESS_LOCK=0
# takes ours away and forgets it. A lock another setup made (not recorded here) is left as it is.
if egress_locked; then
	# The address first: a run stopped in between leaves no lock recorded without one.
	record_egress_address "$SANDBOX_ADDRESS"
	[ "$EGRESS_LOCK" != 1 ] || record "egress-lock"
	log "egress lock: $SANDBOX_ADDRESS reaches nothing outside $SUBNET but Flow's proxy"
	policy "$POLICY_EGRESS"
elif [ "$EGRESS_LOCK" = 0 ]; then
	if recorded "policy $POLICY_EGRESS" && policy_exists "$POLICY_EGRESS"; then
		log "removing the egress lock (firewalld policy $POLICY_EGRESS)"
		run firewall-cmd -q --permanent --delete-policy="$POLICY_EGRESS"
		reload=1
	elif policy_exists "$POLICY_EGRESS"; then
		log "firewalld policy $POLICY_EGRESS exists, not made by a setup with $STATE_DIR: left as it is"
	fi
	unrecord "policy $POLICY_EGRESS"
	unrecord "egress-lock"
	record_egress_address
fi
if [ "$reload" = 1 ]; then
	log "reloading firewalld (Docker re-applies its rules)"
	reload_firewalld
fi

# 3. The DOCKER-USER rule and its unit.
# No ExecStop: stopping Docker must not take the rule away (Docker keeps DOCKER-USER, and starts containers before
# its unit is active); host-teardown.sh deletes it. Before incus.service: the sandbox autostarted at boot finds it.
unit_text="[Unit]
Description=Flow: the sandbox may not reach other containers' published ports (DOCKER-USER)
After=docker.service
PartOf=docker.service
Before=incus.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'iptables -C DOCKER-USER $RULE_SPEC 2>/dev/null || iptables -I DOCKER-USER $RULE_SPEC'

[Install]
WantedBy=docker.service"
if put_file "$RULE_UNIT_FILE" 0644 "$unit_text" "unit $RULE_UNIT"; then
	run systemctl daemon-reload
	run systemctl restart "$RULE_UNIT"
fi
if ! systemctl is-enabled --quiet "$RULE_UNIT" 2>/dev/null || ! systemctl is-active --quiet "$RULE_UNIT"; then
	log "enabling $RULE_UNIT"
	run systemctl enable --now --quiet "$RULE_UNIT"
fi
# On every run: the unit (active, RemainAfterExit) inserts the rule only when it starts, so a rule removed while
# Docker runs (iptables -F, a ruleset restore) would otherwise stay missing until Docker restarts.
# shellcheck disable=SC2086 # RULE_SPEC is a list of arguments
if ! iptables -C DOCKER-USER $RULE_SPEC 2>/dev/null; then
	log "inserting the DOCKER-USER rule"
	run iptables -I DOCKER-USER $RULE_SPEC
fi

# 5. Incus after Docker's bridge: wait up to 120 s for it, then start anyway (Flow reports the missing bridge).
# $$ is systemd's escape for a literal $ (it substitutes $NAME itself).
dropin_text="[Unit]
After=docker.service
Wants=docker.service

[Service]
ExecStartPre=-/bin/sh -c 'i=0; while [ \$\$i -lt 120 ]; do ip link show $BRIDGE >/dev/null 2>&1 && exit 0; i=\$\$((i+1)); sleep 1; done; echo \"$BRIDGE missing after 120s\" >&2; exit 1'"
if put_file "$DROPIN" 0644 "$dropin_text" "dropin $DROPIN"; then
	run systemctl daemon-reload
fi
run systemctl enable --now --quiet incus.socket

# 6. Storage pool, API listener, project, certificate.
if [ "$DRY_RUN" = 1 ] && ! command -v incus >/dev/null 2>&1; then
	log "dry run: Incus is not installed yet, its steps follow the install"
else
	# The settings this setup works with: the teardown refuses others.
	record "uses project $PROJECT"
	record "uses pool $POOL"
	if ! incus storage show "$POOL" </dev/null >/dev/null 2>&1; then
		record "pool $POOL"
		if [ -n "$POOL_PATH" ]; then
			# The owner's btrfs filesystem by path (checked above): recorded first, so a re-run after an interrupted
			# create takes what Incus started there as its own; every later run needs the same path.
			record "pool-path $POOL $POOL_PATH"
			run incus storage create "$POOL" btrfs source="$POOL_PATH" </dev/null
		else
			run incus storage create "$POOL" dir </dev/null
		fi
	fi
	have="$(incus config get core.https_address </dev/null)"
	if [ "$have" != "$INCUS_LISTEN" ]; then
		log "Incus API on $INCUS_LISTEN (was '${have}')"
		# Only the first value seen is kept: the one the teardown restores.
		grep -q '^https_address[= ]' "$MANIFEST" 2>/dev/null || record "https_address=$have"
		run incus config set core.https_address "$INCUS_LISTEN" </dev/null
	fi
	# 5b. The listener once the address exists (see the header). Only for a specific address: a wildcard always binds.
	# It leaves alone a listen address someone set since ("exit 0"). An empty one it sets: a run cut off between its
	# unset and its set left that (Docker restarting stops the unit). $$ is systemd's escape for a literal $.
	lip="$(listen_ip)"
	if [ -n "$lip" ]; then
		lport="${INCUS_LISTEN##*:}"
		listen_text="[Unit]
Description=Flow: Incus API on $INCUS_LISTEN once Docker has made $BRIDGE
After=docker.service incus.service
PartOf=docker.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'i=0; until ip -4 -o addr show to $lip/32 | grep -q .; do [ \$\$i -lt 120 ] || { echo \"$lip missing after 120s\" >&2; exit 1; }; i=\$\$((i+1)); sleep 1; done; have=\"\$\$(incus config get core.https_address </dev/null)\" || exit 1; [ -z \"\$\$have\" ] || [ \"\$\$have\" = $INCUS_LISTEN ] || exit 0; ss -Hltn \"src $lip and sport = :$lport\" | grep -q . && exit 0; echo \"Incus does not listen on $INCUS_LISTEN: setting it again\"; [ -z \"\$\$have\" ] || incus config unset core.https_address </dev/null || exit 1; i=0; until incus config set core.https_address $INCUS_LISTEN </dev/null; do [ \$\$i -lt 5 ] || exit 1; i=\$\$((i+1)); sleep 2; done'

[Install]
WantedBy=docker.service"
		if put_file "$LISTEN_UNIT_FILE" 0644 "$listen_text" "unit $LISTEN_UNIT"; then
			run systemctl daemon-reload
			run systemctl restart "$LISTEN_UNIT"
		fi
		if ! systemctl is-enabled --quiet "$LISTEN_UNIT" 2>/dev/null || ! systemctl is-active --quiet "$LISTEN_UNIT"; then
			log "enabling $LISTEN_UNIT"
			run systemctl enable --now --quiet "$LISTEN_UNIT"
		fi
	fi
	if ! incus project show "$PROJECT" </dev/null >/dev/null 2>&1; then
		log "creating project $PROJECT"
		record "project $PROJECT"
		run incus project create "$PROJECT" -c features.images=false -c features.profiles=true \
			-c features.storage.volumes=true -c features.networks=false -c restricted=true </dev/null
	fi
	run incus project set "$PROJECT" restricted.containers.nesting=allow restricted.devices.nic=allow </dev/null
	# Earlier setups allowed snapshots; nothing makes any.
	if [ -n "$(incus project get "$PROJECT" restricted.snapshots </dev/null 2>/dev/null || true)" ]; then
		log "unsetting restricted.snapshots on project $PROJECT"
		run incus project unset "$PROJECT" restricted.snapshots </dev/null
	fi
	# A root device on another pool was refused above. Recorded also in a project this setup did not make: the
	# teardown removes it, or the pool it made could not be deleted.
	if ! incus profile device get default root pool --project "$PROJECT" </dev/null >/dev/null 2>&1; then
		record "root-device $PROJECT $POOL"
		run incus profile device add default root disk path=/ pool="$POOL" --project "$PROJECT" </dev/null
	fi
	if [ ! -f "$CERT_DIR/client.crt" ]; then
		log "generating Flow's client certificate in $CERT_DIR"
		record "cert $CERT_DIR"
		run mkdir -p "$CERT_DIR"
		run chmod 0700 "$CERT_DIR"
		run openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:secp384r1 -nodes -days 3650 \
			-keyout "$CERT_DIR/client.key" -out "$CERT_DIR/client.crt" -subj /CN=flow-backend
	fi
	# The trust entry must be this certificate: after CERT_DIR changed, the old entry names another one.
	have_fp="$(trusted_fp)"
	want_fp=""
	[ -f "$CERT_DIR/client.crt" ] && want_fp="$(cert_fp "$CERT_DIR/client.crt")"
	if [ -z "$have_fp" ] || [ -z "$want_fp" ] || [ "${want_fp#"$have_fp"}" = "$want_fp" ]; then
		if [ -n "$have_fp" ]; then
			log "the trusted flow-backend certificate ($have_fp) is not $CERT_DIR/client.crt: replacing it"
			run incus config trust remove "$have_fp" </dev/null
		fi
		log "trusting $CERT_DIR/client.crt for project $PROJECT only"
		record "trust flow-backend"
		run incus config trust add-certificate "$CERT_DIR/client.crt" --restricted --projects "$PROJECT" \
			--name flow-backend </dev/null
	fi
	if [ "$DRY_RUN" = 0 ]; then
		[ -f "$INCUS_DIR/server.crt" ] || die "no $INCUS_DIR/server.crt: set INCUS_DIR to Incus' directory"
		cp "$INCUS_DIR/server.crt" "$CERT_DIR/server.crt"
		chmod 0600 "$CERT_DIR"/*
		# Flow's container reads them as CERT_OWNER (mounted read-only); root keeps access. Also on a re-run over
		# certificates an earlier setup left to root.
		chown "$CERT_OWNER" "$CERT_DIR" "$CERT_DIR/client.crt" "$CERT_DIR/client.key" "$CERT_DIR/server.crt"
	fi
fi

# 7. The sandbox base image: its build as a service the timer starts (docs/deploy.md, "Sandbox base image"). No
# [Install] on the service (the timer starts it) and no start or restart here: a build takes minutes and nothing
# waits for it. It runs root's copies, never the checkout's scripts: the build pulls the checkout first, and whoever
# can push to its branch (the sandbox's agents can) would have root on the host. Each run of this setup renews them.
# TimeoutStartSec: a build has no start timeout by default, one stalled download would hold sandbox-image.sh's
# build lock for ever; 2h ends it with SIGTERM, which runs the script's trap (it deletes the builder). The
# settings lines in it ($env_text) were built and refused with the preflight above, before anything changed.
for f in $IMAGE_LIB_FILES; do
	if ! cmp -s "$CHECKOUT/deploy/$f" "$IMAGE_LIB/$f"; then
		log "installing $IMAGE_LIB/$f"
		record "file $IMAGE_LIB/$f"
		run install -D -o root -g root -m 0644 "$CHECKOUT/deploy/$f" "$IMAGE_LIB/$f"
	fi
done
image_unit_text="[Unit]
Description=Flow: build and publish the sandbox base image (deploy/sandbox-image.sh)
Wants=network-online.target
After=network-online.target incus.service docker.service

[Service]
Type=oneshot
TimeoutStartSec=2h
Environment=PULL=1
Environment=FLOW_CHECKOUT=$CHECKOUT$env_text
ExecStart=/bin/sh $IMAGE_LIB/sandbox-image.sh"
# A setting the existing unit carried and this one no longer does (the owner's variable went away, or a carried
# name was dropped): said out loud, else the daily build falls back to its default unnoticed.
if [ -f "$IMAGE_UNIT_FILE" ]; then
	sed -n 's/^Environment=\([^=]*\)=.*/\1/p' "$IMAGE_UNIT_FILE" | while IFS= read -r old; do
		printf '%s\n' "$image_unit_text" | sed -n 's/^Environment=\([^=]*\)=.*/\1/p' | grep -qxF "$old" ||
			warn "$old is no longer set: the daily build falls back to its default; run host-setup.sh with it to keep it"
	done
fi
if put_file "$IMAGE_UNIT_FILE" 0644 "$image_unit_text" "unit $IMAGE_UNIT"; then
	run systemctl daemon-reload
fi
# The timer alone is enabled, and only on its own record (written after the enable succeeded, so a run that stops
# in between does not leave later runs believing the owner switched it off): the owner may disable it
# (docs/deploy.md) and every later run leaves it then. 04:00 narrows the window of a build, Persistent catches a
# downtime up.
image_timer_text="[Timer]
OnCalendar=*-*-* 04:00
RandomizedDelaySec=30min
Persistent=true

[Install]
WantedBy=timers.target"
if put_file "$IMAGE_TIMER_FILE" 0644 "$image_timer_text" "unit $IMAGE_TIMER"; then
	run systemctl daemon-reload
	if systemctl is-enabled --quiet "$IMAGE_TIMER" 2>/dev/null; then
		run systemctl restart "$IMAGE_TIMER"
	fi
fi
if ! recorded "enabled $IMAGE_TIMER"; then
	log "enabling $IMAGE_TIMER"
	run systemctl enable --now --quiet "$IMAGE_TIMER"
	record "enabled $IMAGE_TIMER"
fi
# The same test as sandbox-image.sh's preflight, warned here: a daily build in the journal fails until it is
# installed.
if ! command -v yq >/dev/null 2>&1 || ! yq --version 2>/dev/null | grep -q mikefarah; then
	warn "mikefarah's yq (v4) is missing on the host: the daily sandbox base image build fails until it is installed"
fi

[ "$DRY_RUN" = 1 ] && {
	log "dry run: nothing changed"
	exit 0
}

# Verify.
wait_ban_first || true
snapshot "$RUN_DIR/after"
compare "$RUN_DIR/before" "$RUN_DIR/after" setup
firewall-cmd -q --zone=docker --query-interface="$BRIDGE" || fail "$BRIDGE is not in firewalld zone docker"
active_policies="$POLICIES"
if egress_locked; then
	active_policies="$POLICIES $POLICY_EGRESS"
elif [ "$EGRESS_LOCK" = 0 ] && firewall-cmd --get-policies | tr ' ' '\n' | grep -qx "$POLICY_EGRESS" &&
	! policy_exists "$POLICY_EGRESS"; then
	fail "policy $POLICY_EGRESS is still active after its removal"
fi
for p in $active_policies; do
	firewall-cmd --get-policies | tr ' ' '\n' | grep -qx "$p" || fail "policy $p is not active"
	policy_rules "$p" | while IFS= read -r rule; do
		firewall-cmd -q --policy="$p" --query-rich-rule="$rule" || echo "$p: $rule"
	done | grep . && fail "policy $p lacks the rules above"
done
want_fp="$(cert_fp "$CERT_DIR/client.crt")"
have_fp="$(trusted_fp)"
[ -n "$have_fp" ] && [ "${want_fp#"$have_fp"}" != "$want_fp" ] ||
	fail "the trusted flow-backend certificate (${have_fp:-none}) is not $CERT_DIR/client.crt (${want_fp%"${want_fp#????????????}"})"
# shellcheck disable=SC2086 # RULE_SPEC is a list of arguments
iptables -C DOCKER-USER $RULE_SPEC 2>/dev/null || fail "the DOCKER-USER rule is missing"
[ "$(iptables -S DOCKER-USER 2>/dev/null | grep -cF -- "-s $RANGE -i $BRIDGE")" = 1 ] || fail "the DOCKER-USER rule is not there exactly once"
ipv6_table_ok || fail "nftables table bridge $IPV6_TABLE does not hold its rules for $BRIDGE exactly once"
! ipv6_kernel || [ "$(cat "$sysctl_file" 2>/dev/null)" = 1 ] || fail "IPv6 is not off on $BRIDGE ($sysctl_file)"
systemctl is-active --quiet "$IPV6_UNIT" || fail "$IPV6_UNIT is not active"
# The timer may be off (the owner's switch, docs/deploy.md): then the daily build is off and that is no failure.
if systemctl is-enabled --quiet "$IMAGE_TIMER" 2>/dev/null; then
	systemctl is-active --quiet "$IMAGE_TIMER" || fail "$IMAGE_TIMER is not active"
else
	log "$IMAGE_TIMER is disabled: the daily sandbox base image build is off"
fi
systemctl show -p After incus.service | grep -qw docker.service || fail "incus.service is not ordered after docker.service"
if [ -n "$(listen_ip)" ]; then
	systemctl is-active --quiet "$LISTEN_UNIT" || fail "$LISTEN_UNIT is not active"
	ss -Hltn "src $(listen_ip) and sport = :${INCUS_LISTEN##*:}" | grep -q . || fail "Incus does not listen on $INCUS_LISTEN"
fi
user_first || fail "FORWARD jumps to DOCKER-FORWARD before DOCKER-USER: the DOCKER-USER rule never fires (restart Docker)"
if [ "$FAILED" = 1 ]; then
	log "verification failed; snapshots in $RUN_DIR"
	exit 1
fi
log "done: Docker network $DOCKER_NETWORK ($BRIDGE), policies, DOCKER-USER rule, no IPv6 on $BRIDGE, project $PROJECT, API $INCUS_LISTEN (for $CONTAINER_ADDRESS only), certificates in $CERT_DIR; snapshots in $RUN_DIR"
