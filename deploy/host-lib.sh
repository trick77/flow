# shellcheck shell=sh disable=SC2034 # the settings are used by the scripts that source this file
# Shared by host-setup.sh and host-teardown.sh: settings, dry run, preflight checks, firewall snapshots and the
# check that a diff holds only what Flow's setup explains. Sourced, never run.

# Flow's own settings (backend/internal/config/network.go), same names and defaults: Flow and the host must agree.
BRIDGE="${BACKEND_SANDBOX_BRIDGE:-flowbr0}"
SUBNET="${BACKEND_SANDBOX_SUBNET:-172.30.0.0/16}"
RANGE="${BACKEND_SANDBOX_RANGE:-172.30.128.0/17}"
GATEWAY="${BACKEND_SANDBOX_GATEWAY:-$(printf '%s\n' "$SUBNET" | awk -F'[./]' '{print $1"."$2"."$3"."$4+1}')}"
PROJECT="${PROJECT:-${BACKEND_INCUS_PROJECT:-flow}}"
POOL="${BACKEND_INCUS_POOL:-default}"
# Host-side settings.
DOCKER_NETWORK="${DOCKER_NETWORK:-flow}"
DOCKER_RANGE="${DOCKER_RANGE:-172.30.0.0/24}" # Docker's own allocations (Flow's container); the rest is RANGE's
# A third party's iptables chain that keeps its jump first in FORWARD (a ban or intrusion-prevention tool puts its
# chain ahead of Docker's and restores it there when Docker or firewalld move it). Never guessed: BAN_CHAIN=<name>
# names it (it must exist and be first before and after every change), BAN_CHAIN= says none needs to be. Unset, the
# setup refuses while FORWARD jumps to any chain that is not Docker's and asks for one of the two; the answer is
# recorded, so later runs and the teardown need neither (resolve_ban, ban_from_manifest). "First" is the target of
# FORWARD's first rule, whatever its matches. BAN_REQUIRE=1: refused unless a name is given or recorded (adds
# little over naming the chain; kept for runs that must not proceed without one).
BAN_CHAIN_SET="${BAN_CHAIN+1}"
BAN_CHAIN="${BAN_CHAIN-}"
BAN_REQUIRE="${BAN_REQUIRE:-0}"
BAN_WAIT="${BAN_WAIT:-60}" # seconds its owner gets to put it first again
# An extended regular expression for snapshot lines that others change at any time (a ban tool's per-ban rules,
# containers starting): a difference it matches is shown, never counted. Never excuses a line of Flow's own. Empty
# (the default): every difference outside Flow's and the kept-first chain's counts. Example: 'ban-|blocklist'.
OTHER_CHURN="${OTHER_CHURN:-}"
# The Incus API on the sandbox network's gateway: Flow's container reaches it there (loopback is the container's
# own); sandboxes (policy flow-sb-host) and every other container (flow-sb-incus: only CONTAINER_ADDRESS passes) do
# not. An address missing when Incus starts is bound once more after 30 s, then never (measured, Incus 6.0.4: "Still
# unable to listen on https socket"; setting the same value again does not bind either, unset and set does): the
# unit flow-incus-listen.service does that once Docker has made the bridge.
INCUS_LISTEN="${INCUS_LISTEN:-$GATEWAY:8443}"
# Flow's container's static address on DOCKER_NETWORK (compose.yaml, the same name): the one container that reaches
# the Incus API. Outside DOCKER_RANGE (Docker could hand it to another container) and RANGE. Default: the second
# address after DOCKER_RANGE, 172.30.1.2.
CONTAINER_ADDRESS="${CONTAINER_ADDRESS:-$(awk -v r="$DOCKER_RANGE" '
	function ip(s,  a) { split(s, a, "."); return ((a[1]*256 + a[2])*256 + a[3])*256 + a[4] }
	BEGIN { split(r, p, "/"); n = int(ip(p[1]) / 2^(32 - p[2])) * 2^(32 - p[2]) + 2^(32 - p[2]) + 2
		printf "%d.%d.%d.%d\n", int(n / 16777216) % 256, int(n / 65536) % 256, int(n / 256) % 256, n % 256 }')}"
# The egress gate's static address on DOCKER_NETWORK (compose.yaml, the same name), the same rules. Default: the one
# after CONTAINER_ADDRESS, 172.30.1.3.
EGRESS_ADDRESS="${EGRESS_ADDRESS:-$(awk -v c="$CONTAINER_ADDRESS" '
	BEGIN { split(c, a, "."); n = ((a[1]*256 + a[2])*256 + a[3])*256 + a[4] + 1
		printf "%d.%d.%d.%d\n", int(n / 16777216) % 256, int(n / 65536) % 256, int(n / 256) % 256, n % 256 }')}"
# The port of Flow's egress proxy on CONTAINER_ADDRESS (Flow's BACKEND_EGRESS_LISTEN) and of the gate on EGRESS_ADDRESS
# (BACKEND_EGRESS_GATE): flow-sb-lan lets the sandbox range reach both, ahead of its 172.16/12 reject.
EGRESS_PORT="${EGRESS_PORT:-3128}"
INCUS_DIR="${INCUS_DIR:-/var/lib/incus}" # Incus' own variable: where its server.crt lies
CERT_DIR="${CERT_DIR:-/etc/flow-host/incus}"
# Owner of CERT_DIR and its files: the uid:gid Flow's container runs as (compose.yaml `user`), never 1000.
CERT_OWNER="${CERT_OWNER:-65532:65532}"
# The pool on a btrfs filesystem the owner made and mounted himself (docs/deploy.md, "Sizing a dedicated host"):
# its mount point or a directory on it, handed to Incus as `source=`. The scripts never format, wipe or mount
# anything. Empty (the default): the path an earlier setup recorded in the manifest (`pool-path`), else a dir pool
# under INCUS_DIR.
POOL_PATH="${POOL_PATH:-}"
STATE_DIR="${STATE_DIR:-/var/lib/flow-host/host-setup}"

# Destinations behind the host sandboxes may not reach: private networks, link-local (cloud metadata
# 169.254.169.254), shared address space. The host forwards them otherwise (measured: SYNs to each left the uplink).
LAN_DESTINATIONS="${LAN_DESTINATIONS:-10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 100.64.0.0/10}"

POLICY_HOST=flow-sb-host
POLICY_DOCKER=flow-sb-docker
POLICY_LAN=flow-sb-lan
POLICY_INCUS=flow-sb-incus
POLICIES="$POLICY_HOST $POLICY_DOCKER $POLICY_LAN $POLICY_INCUS"
# The egress lock (EGRESS_LOCK=1): the sandbox reaches nothing outside its subnet but through Flow's proxy. Not in
# POLICIES: made only while locked (egress_locked); the teardown and the foreign-rule check take it too.
POLICY_EGRESS=flow-sb-egress
# EGRESS_LOCK: 1 locks, 0 unlocks, unset keeps what the manifest recorded (`egress-lock`; none: unlocked).
EGRESS_LOCK="${EGRESS_LOCK-}"
# The one sandbox's address (Flow's BACKEND_SANDBOX_ADDRESS, same default): the lock's source. Unset, an existing
# lock keeps its address (egress_address). Never the image builder's: building an image fetches packages directly.
SANDBOX_ADDRESS="${BACKEND_SANDBOX_ADDRESS:-}"
RULE_UNIT=flow-sandbox-published.service
RULE_UNIT_FILE=/etc/systemd/system/$RULE_UNIT
IPV6_UNIT=flow-sandbox-ipv6.service
IPV6_UNIT_FILE=/etc/systemd/system/$IPV6_UNIT
IPV6_TABLE=flow_sandbox
LISTEN_UNIT=flow-incus-listen.service
LISTEN_UNIT_FILE=/etc/systemd/system/$LISTEN_UNIT
IMAGE_UNIT=flow-sandbox-image.service
IMAGE_UNIT_FILE=/etc/systemd/system/$IMAGE_UNIT
IMAGE_TIMER=flow-sandbox-image.timer
IMAGE_TIMER_FILE=/etc/systemd/system/$IMAGE_TIMER
# What the timer's build runs: root's copies of these scripts, which no pull changes.
IMAGE_LIB=/usr/local/lib/flow
IMAGE_LIB_FILES="sandbox-image.sh host-lib.sh"
DROPIN=/etc/systemd/system/incus.service.d/flow-order.conf
MANIFEST=$STATE_DIR/manifest
BASELINE=$STATE_DIR/baseline

DRY_RUN=0
FAILED=0

log() { printf '%s %s: %s\n' "$(date -u +%H:%M:%S)" "$SCRIPT" "$*"; }
warn() { printf '%s %s: WARNING: %s\n' "$(date -u +%H:%M:%S)" "$SCRIPT" "$*" >&2; }
die() {
	printf '%s: refusing: %s\n' "$SCRIPT" "$*" >&2
	exit 1
}
fail() {
	printf '%s: FAILED: %s\n' "$SCRIPT" "$*" >&2
	FAILED=1
}

# run executes a command that changes the host, or prints it in a dry run.
run() {
	if [ "$DRY_RUN" = 1 ]; then
		printf 'would run:'
		printf ' %s' "$@"
		printf '\n'
	else
		"$@"
	fi
}

# reload_firewalld reloads firewalld, then waits (at most 30 s) until every interface zone docker held before is in
# it again: Docker re-adds its bridges only after the reload (measured: 1 of 7 right after it, all 7 about 350 ms
# later), and a snapshot taken in between misses the zone's chains (once 460 "unexpected" lines in a teardown).
reload_firewalld() {
	held="$(firewall-cmd --zone=docker --list-interfaces)"
	run firewall-cmd -q --reload
	[ "$DRY_RUN" = 1 ] && return 0
	waited=0
	for i in $held; do
		until firewall-cmd -q --zone=docker --query-interface="$i"; do
			if [ "$waited" -ge 30 ]; then
				warn "$i is not back in firewalld zone docker 30 s after the reload"
				return 0
			fi
			sleep 1
			waited=$((waited + 1))
		done
	done
}

# put_file PATH MODE CONTENT RECORD writes a file unless it already holds CONTENT, recording RECORD before it writes;
# status 0 when it wrote (or would).
put_file() {
	if [ -f "$1" ] && [ "$(cat "$1")" = "$3" ]; then
		return 1
	fi
	record "$4"
	if [ "$DRY_RUN" = 1 ]; then
		printf 'would write %s (mode %s):\n%s\n' "$1" "$2" "$3"
		return 0
	fi
	mkdir -p "$(dirname "$1")"
	printf '%s\n' "$3" >"$1.flow-tmp"
	chmod "$2" "$1.flow-tmp"
	mv -f "$1.flow-tmp" "$1"
}

# record notes in the manifest that this setup created something, so the teardown removes exactly that.
record() {
	[ "$DRY_RUN" = 1 ] && return 0
	mkdir -p "$STATE_DIR"
	grep -qxF "$*" "$MANIFEST" 2>/dev/null || printf '%s\n' "$*" >>"$MANIFEST"
}
recorded() { grep -qxF "$*" "$MANIFEST" 2>/dev/null; }
# unrecord drops a line from the manifest once what it names is gone (the egress lock's switch-off).
unrecord() {
	[ "$DRY_RUN" = 1 ] && return 0
	recorded "$@" || return 0
	grep -vxF "$*" "$MANIFEST" >"$MANIFEST.flow-tmp" || true
	mv -f "$MANIFEST.flow-tmp" "$MANIFEST"
}

# The manifest line a setup writes before it creates a pool on POOL_PATH: `pool-path <pool> <path>`.
# pool_path_line POOL prints the path.
pool_path_line() { sed -n "s/^pool-path $1 //p" "$MANIFEST" 2>/dev/null | tail -n 1; }

# The rich rules of each policy, one per line, in firewalld's own spelling. IPv6 has none: it never gets past the
# bridge (IPV6_NFT). A zone-wide IPv6 reject here would hit every Docker network (firewalld matches no interface,
# all bridges are in zone docker): measured, it cut containers on an IPv6 network off from the host over IPv6.
policy_rules() {
	case "$1" in
	"$POLICY_HOST") printf 'rule family="ipv4" source address="%s" reject\n' "$RANGE" ;;
	"$POLICY_DOCKER") printf 'rule family="ipv4" source address="%s" reject\n' "$RANGE" ;;
	"$POLICY_LAN")
		# Flow's egress proxy and the gate: bridged traffic to a container meets this policy first (measured), and the
		# 172.16/12 reject below covers both addresses; the priority puts the accepts ahead of it.
		for a in "$CONTAINER_ADDRESS" "$EGRESS_ADDRESS"; do
			printf 'rule priority="-100" family="ipv4" source address="%s" destination address="%s" port port="%s" protocol="tcp" accept\n' \
				"$RANGE" "$a" "$EGRESS_PORT"
		done
		for d in $LAN_DESTINATIONS; do
			printf 'rule family="ipv4" source address="%s" destination address="%s" reject\n' "$RANGE" "$d"
		done
		;;
	# The lock: from the sandbox, everything outside its subnet, DNS included. Flow's proxy lies inside the subnet
	# (CONTAINER_ADDRESS, EGRESS_ADDRESS, or the gateway on a host-run Flow, which is input, not forwarded), so no priority against
	# flow-sb-lan's accept is needed; inside the subnet flow-sb-lan's 172.16/12 reject still holds.
	"$POLICY_EGRESS")
		printf 'rule family="ipv4" source address="%s" destination NOT address="%s" reject\n' \
			"$SANDBOX_ADDRESS" "$SUBNET"
		;;
	# Every container (all Docker bridges are in zone docker) but Flow's: the Incus API's port, on the listen
	# address (any host address for a wildcard listener). A wildcard listens on IPv6 too, whichever spelling
	# (measured, Incus 6.0.4: 0.0.0.0, [::] and :port all bind *:port), and Flow dials over IPv4: then IPv6 to the
	# port is refused for every container.
	"$POLICY_INCUS")
		lip="$(listen_ip)"
		printf 'rule family="ipv4" source NOT address="%s"%s port port="%s" protocol="tcp" reject\n' \
			"$CONTAINER_ADDRESS" "${lip:+ destination address=\"$lip\"}" "${INCUS_LISTEN##*:}"
		[ -n "$lip" ] || printf 'rule family="ipv6" port port="%s" protocol="tcp" reject\n' "${INCUS_LISTEN##*:}"
		;;
	esac
}

# own_stale POLICY RULE: a rule of Flow's that an earlier run made and these settings no longer want; policy()
# replaces or removes it instead of refusing it as someone else's. flow-sb-incus: rules for another
# CONTAINER_ADDRESS or INCUS_LISTEN. flow-sb-host: the zone-wide IPv6 reject of setups before IPV6_NFT. flow-sb-lan:
# an accept for another range, CONTAINER_ADDRESS, EGRESS_ADDRESS or EGRESS_PORT. flow-sb-egress: the lock for another sandbox address or subnet.
own_stale() {
	case "$1" in
	"$POLICY_EGRESS")
		printf '%s\n' "$2" | grep -Eqx \
			'rule family="ipv4" source address="[0-9.]+" destination NOT address="[0-9./]+" reject'
		;;
	"$POLICY_LAN")
		printf '%s\n' "$2" | grep -Eqx \
			'rule priority="-100" family="ipv4" source address="[0-9./]+" destination address="[0-9.]+" port port="[0-9]+" protocol="tcp" accept'
		;;
	"$POLICY_INCUS")
		printf '%s\n' "$2" | grep -Eqx \
			'rule family="ipv4" source NOT address="[0-9.]+"( destination address="[0-9.]+")? port port="[0-9]+" protocol="tcp" reject|rule family="ipv6" port port="[0-9]+" protocol="tcp" reject'
		;;
	"$POLICY_HOST") [ "$2" = 'rule family="ipv6" source address="::/0" reject' ] ;;
	*) return 1 ;;
	esac
}
policy_egress() {
	case "$1" in
	"$POLICY_HOST" | "$POLICY_INCUS") echo HOST ;;
	"$POLICY_DOCKER") echo docker ;;
	"$POLICY_LAN" | "$POLICY_EGRESS") echo ANY ;;
	esac
}

# egress_locked: whether this run wants the lock. EGRESS_LOCK=1 or 0 decides (host-setup.sh records it); unset, the
# manifest's `egress-lock` line keeps an earlier run's lock.
egress_locked() {
	case "$EGRESS_LOCK" in
	1) return 0 ;;
	0) return 1 ;;
	esac
	recorded "egress-lock"
}

# The manifest line next to `egress-lock`: `egress-lock-address <ip>`, the address the lock holds.
egress_address_line() { sed -n 's/^egress-lock-address //p' "$MANIFEST" 2>/dev/null | tail -n 1; }

# egress_address settles the address a locked run locks, before anything changes: BACKEND_SANDBOX_ADDRESS when given,
# else the recorded one, else (locks made before it was recorded) the one in the lock's rule. The default is for a
# first lock only: in place of an address of the owner's it would move the lock off the sandbox. check_settings and
# preflight come first (firewalld runs).
egress_address() {
	egress_locked || return 0
	locked="$(egress_address_line)"
	from="the manifest $MANIFEST"
	if [ -z "$locked" ]; then
		from="firewalld policy $POLICY_EGRESS"
		locked="$(firewall-cmd --permanent --policy="$POLICY_EGRESS" --list-rich-rules 2>/dev/null |
			sed -n 's/^rule family="ipv4" source address="\([0-9.]*\)" destination NOT address=.*/\1/p' | sort -u)"
	fi
	if [ -n "${BACKEND_SANDBOX_ADDRESS:-}" ]; then
		[ -z "$locked" ] || [ "$locked" = "$SANDBOX_ADDRESS" ] ||
			warn "the egress lock moves from $(printf '%s' "$locked" | tr '\n' ' ') to $SANDBOX_ADDRESS (BACKEND_SANDBOX_ADDRESS)"
		return 0
	fi
	if [ -z "$locked" ]; then
		! recorded "egress-lock" ||
			die "the egress lock is recorded (manifest $MANIFEST) without the address it holds: run with BACKEND_SANDBOX_ADDRESS as Flow has it in .env (Flow's default here: $SANDBOX_ADDRESS)"
		return 0
	fi
	[ "$(printf '%s\n' "$locked" | wc -l)" -eq 1 ] ||
		die "the egress lock names several addresses ($(printf '%s' "$locked" | tr '\n' ' ')): run with BACKEND_SANDBOX_ADDRESS as Flow has it in .env"
	if ! cidr_valid "$locked/32" || ! ip_in "$locked" "$RANGE"; then
		die "the egress lock holds $locked (from $from), not an address of the sandbox range $RANGE: run with the setup's BACKEND_SANDBOX_RANGE, or with BACKEND_SANDBOX_ADDRESS as Flow has it in .env"
	fi
	SANDBOX_ADDRESS="$locked"
	log "egress lock: address $SANDBOX_ADDRESS from $from"
}

# record_egress_address [ADDRESS] leaves ADDRESS as the one recorded, without it none.
record_egress_address() {
	[ -z "${1:-}" ] || record "egress-lock-address $1"
	# shellcheck disable=SC2013 # read whole first: unrecord rewrites the manifest; an address has no blank
	for old in $(sed -n 's/^egress-lock-address //p' "$MANIFEST" 2>/dev/null); do
		[ "$old" = "${1:-}" ] || unrecord "egress-lock-address $old"
	done
}

# listen_ip prints INCUS_LISTEN's IPv4 address, nothing for a wildcard (0.0.0.0, [::], empty).
listen_ip() {
	h="${INCUS_LISTEN%:*}"
	case "$h" in
	"" | 0.0.0.0 | "[::]") ;;
	*) printf '%s\n' "$h" ;;
	esac
}

# builder_address is what sandbox.Network.BuilderAddress computes: the highest address of RANGE that does not end
# in .0 or .255 and is neither the subnet's broadcast nor the gateway. Flow never assigns it.
builder_address() {
	awk -v r="$RANGE" -v s="$SUBNET" -v g="$GATEWAY" "$cidr_awk"'
		function str(n) { return sprintf("%d.%d.%d.%d", int(n / 16777216) % 256, int(n / 65536) % 256, int(n / 256) % 256, n % 256) }
		BEGIN {
			for (a = hi(r); a >= lo(r); a--) {
				o = a % 256
				if (o != 0 && o != 255 && a != hi(s) && a != ip(g)) { print str(a); exit 0 }
			}
			exit 1
		}'
}

# sandbox_address is what config's loadSandboxAddress computes without BACKEND_SANDBOX_ADDRESS: the lowest address
# of RANGE (inside SUBNET) that does not end in .0 or .255 and is neither the subnet's network or broadcast address,
# the gateway nor the builder's. Flow's resolvers (public, outside RANGE) are not checked.
sandbox_address() {
	b="$(builder_address)" || return 1
	awk -v r="$RANGE" -v s="$SUBNET" -v g="$GATEWAY" -v b="$b" "$cidr_awk"'
		function str(n) { return sprintf("%d.%d.%d.%d", int(n / 16777216) % 256, int(n / 65536) % 256, int(n / 256) % 256, n % 256) }
		BEGIN {
			for (a = lo(r); a <= hi(r); a++) {
				o = a % 256
				if (o != 0 && o != 255 && a >= lo(s) && a <= hi(s) && a != lo(s) && a != hi(s) && a != ip(g) && a != ip(b)) {
					print str(a); exit 0
				}
			}
			exit 1
		}'
}

# cert_fp prints the SHA-256 fingerprint of a PEM certificate, as Incus names trusted certificates.
cert_fp() { openssl x509 -in "$1" -outform der 2>/dev/null | sha256sum | cut -c1-64; }

# trusted_fp prints the (shortened) fingerprint of the trust entry flow-backend; csv columns of incus 6.0:
# name,type,description,fingerprint,expiry.
trusted_fp() {
	incus config trust list --format csv </dev/null | awk -F, '$1 == "flow-backend" && $2 == "client" { print $4; exit }'
}

# The DOCKER-USER rule: sandboxes may not open connections that Docker DNATs to a published port of another
# container (firewalld accepts `ct status dnat` before any policy, so only DOCKER-USER can say no).
RULE_SPEC="-i $BRIDGE -s $RANGE -m conntrack --ctstate DNAT -j REJECT --reject-with icmp-port-unreachable"

# Sandboxes have no IPv6: Flow's table drops every IPv6 frame that enters BRIDGE from any port, before the bridge
# forwards it to another port (Flow's container) or hands it to the host (its link-local address, multicast, routes
# to other Docker networks, published ports). The bridge family's hooks see bridged frames without br_netfilter;
# matched by the bridge's name, so a re-created bridge is covered too. One nft command is one transaction: loading
# it again replaces the table, never doubles the rule. Measured without it (lab, bridge-nf-call sysctls 0): a
# sandbox reached the host over link-local (ping, published ports through docker-proxy) once the zone-wide reject
# was gone, and Flow's container at L2 whenever its interface on BRIDGE has IPv6. Rejected: Incus'
# security.ipv6_filtering (refuses to start a NIC without br_netfilter: "security.ipv6_filtering requires bridge
# netfilter: sysctl net.bridge.bridge-nf-call-ip6tables not enabled", Incus 6.0.4), narrowing the firewalld reject
# (it can only match addresses; the open path used a link-local source, which every bridge's containers share).
# VLAN-tagged frames are dropped as well: nft sees a tagged frame's ether type as 8021q, not ip6 (measured: a
# sandbox's priority-tagged ICMPv6, VLAN id 0, which Linux takes as untagged, counted as 8021q), and nothing of
# Flow's uses VLANs on BRIDGE. Incus' filtering drops them from sandbox ports too (ether type != { ip, arp, ip6 });
# this holds without it.
IPV6_RULES="ether type ip6 drop
ether type { 8021q, 8021ad } drop"
IPV6_NFT="add table bridge $IPV6_TABLE; flush table bridge $IPV6_TABLE; add chain bridge $IPV6_TABLE ipv6 { type filter hook prerouting priority filter; policy accept; }; add rule bridge $IPV6_TABLE ipv6 meta ibrname \"$BRIDGE\" ether type ip6 drop; add rule bridge $IPV6_TABLE ipv6 meta ibrname \"$BRIDGE\" ether type { 8021q, 8021ad } drop"
# ipv6_table_ok: each of IPV6_RULES, for BRIDGE, exactly once.
ipv6_table_ok() {
	have="$(nft list chain bridge "$IPV6_TABLE" ipv6 2>/dev/null)" || return 1
	printf '%s\n' "$IPV6_RULES" | while IFS= read -r r; do
		[ "$(printf '%s\n' "$have" | grep -cF "meta ibrname \"$BRIDGE\" $r")" = 1 ] || exit 1
	done
}
# The second layer: no IPv6 on the host's side of BRIDGE (no link-local address; the kernel discards IPv6 received
# there before netfilter: measured, table gone and bridge-nf-call 0, nothing reached prerouting). Docker leaves it
# on for an IPv4-only network (measured: link-local present, disable_ipv6 0) and keeps it across its restarts
# (measured); a re-created bridge has it on again until Docker next restarts, the table holds.
IPV6_PROC=/proc/sys/net/ipv6
ipv6_sysctl() { printf '%s/conf/%s/disable_ipv6\n' "$IPV6_PROC" "$BRIDGE"; }
# ipv6_kernel: the kernel has IPv6 at all (booted with ipv6.disable=1 it has no IPV6_PROC, and nothing to switch off).
ipv6_kernel() { [ -d "$IPV6_PROC" ]; }

# --- address arithmetic (awk: POSIX sh has no 32-bit integers to rely on) ---

# cidr_inside A B: prefix A lies within prefix B. cidr_overlap A B: they share an address. ip_in ADDR P.
cidr_awk='
function ip(s,  a) { split(s, a, "."); return ((a[1]*256 + a[2])*256 + a[3])*256 + a[4] }
function lo(p,  a, n) { split(p, a, "/"); n = 2^(32 - a[2]); return int(ip(a[1]) / n) * n }
function hi(p,  a) { split(p, a, "/"); return lo(p) + 2^(32 - a[2]) - 1 }'
cidr_inside() { awk -v a="$1" -v b="$2" "$cidr_awk"' BEGIN { exit !(lo(a) >= lo(b) && hi(a) <= hi(b)) }'; }
cidr_overlap() { awk -v a="$1" -v b="$2" "$cidr_awk"' BEGIN { exit !(lo(a) <= hi(b) && lo(b) <= hi(a)) }'; }
ip_in() { cidr_inside "$1/32" "$2"; }
cidr_valid() {
	printf '%s\n' "$1" | grep -Eq '^([0-9]{1,3}\.){3}[0-9]{1,3}/([0-9]|[12][0-9]|3[0-2])$' &&
		awk -v a="$1" "$cidr_awk"' BEGIN { split(a, p, "/"); exit !(lo(a) == ip(p[1])) }'
}

# check_static NAME ADDRESS: a container's static address on DOCKER_NETWORK that nobody else may be given.
check_static() {
	cidr_valid "$2/32" || die "$1 $2 is not an IPv4 address"
	ip_in "$2" "$SUBNET" || die "$1 $2 is not in $SUBNET"
	! ip_in "$2" "$RANGE" || die "$1 $2 lies in the sandbox range $RANGE"
	! ip_in "$2" "$DOCKER_RANGE" ||
		die "$1 $2 lies in Docker's range $DOCKER_RANGE (Docker may give it to another container)"
	[ "$2" != "$GATEWAY" ] || die "$1 is the gateway $GATEWAY"
}

check_settings() {
	for p in "$SUBNET" "$RANGE" "$DOCKER_RANGE"; do
		cidr_valid "$p" || die "$p is not an IPv4 network address with prefix length"
	done
	cidr_inside "$RANGE" "$SUBNET" || die "sandbox range $RANGE is not inside $SUBNET"
	cidr_inside "$DOCKER_RANGE" "$SUBNET" || die "Docker's range $DOCKER_RANGE is not inside $SUBNET"
	! cidr_overlap "$RANGE" "$DOCKER_RANGE" || die "sandbox range $RANGE overlaps Docker's range $DOCKER_RANGE"
	ip_in "$GATEWAY" "$SUBNET" || die "gateway $GATEWAY is not in $SUBNET"
	! ip_in "$GATEWAY" "$RANGE" || die "gateway $GATEWAY lies in the sandbox range $RANGE"
	[ "${#BRIDGE}" -le 15 ] || die "bridge name $BRIDGE is longer than 15 characters"
	printf '%s\n' "$INCUS_LISTEN" | grep -Eq '^((([0-9]{1,3}\.){3}[0-9]{1,3})|\[::\])?:[0-9]{1,5}$' ||
		die "INCUS_LISTEN $INCUS_LISTEN is not <IPv4 address>:<port> (or a wildcard: 0.0.0.0:<port>, [::]:<port>, :<port>)"
	printf '%s\n' "$EGRESS_PORT" | grep -Eqx '[1-9][0-9]{0,4}' && [ "$EGRESS_PORT" -le 65535 ] ||
		die "EGRESS_PORT $EGRESS_PORT is not a port"
	case "$EGRESS_LOCK" in
	"" | 0 | 1) ;;
	*) die "EGRESS_LOCK $EGRESS_LOCK is not 1 (lock), 0 (unlock) or unset (as recorded)" ;;
	esac
	if [ -z "$SANDBOX_ADDRESS" ]; then
		SANDBOX_ADDRESS="$(sandbox_address)" || die "the sandbox range $RANGE holds no address for the sandbox"
	fi
	if ! cidr_valid "$SANDBOX_ADDRESS/32" || ! ip_in "$SANDBOX_ADDRESS" "$RANGE"; then
		die "BACKEND_SANDBOX_ADDRESS $SANDBOX_ADDRESS is not an address of the sandbox range $RANGE"
	fi
	check_static CONTAINER_ADDRESS "$CONTAINER_ADDRESS"
	check_static EGRESS_ADDRESS "$EGRESS_ADDRESS"
	[ "$EGRESS_ADDRESS" != "$CONTAINER_ADDRESS" ] || die "EGRESS_ADDRESS is CONTAINER_ADDRESS $CONTAINER_ADDRESS"
	if [ -n "$OTHER_CHURN" ]; then
		rc=0
		printf 'x\n' | grep -Eq -- "$OTHER_CHURN" || rc=$?
		[ "$rc" -ne 2 ] || die "OTHER_CHURN is not an extended regular expression: $OTHER_CHURN"
	fi
}

# --- state of the firewall managers ---

# forward_targets prints the target of each FORWARD rule, in order: what follows -j or -g, whatever the rule's
# matches (a conditional or commented jump counts like a bare one).
forward_targets() {
	iptables -S FORWARD 2>/dev/null | awk '$1 == "-A" { for (i = 3; i < NF; i++) if ($i == "-j" || $i == "-g") { print $(i + 1); break } }'
}

ban_first() {
	[ -z "$BAN_CHAIN" ] && return 0
	[ "$(forward_targets | head -n 1)" = "$BAN_CHAIN" ]
}

# wait_ban_first gives the kept-first chain's owner BAN_WAIT seconds to put it first in FORWARD again (Docker and
# firewalld reloads move it; its owner re-inserts it). It only looks: it never moves a rule it did not make.
wait_ban_first() {
	[ -z "$BAN_CHAIN" ] && return 0
	[ "$DRY_RUN" = 1 ] && return 0
	waited=0
	while ! ban_first; do
		if [ "$waited" -ge "$BAN_WAIT" ]; then
			fail "$BAN_CHAIN is not first in FORWARD after ${BAN_WAIT}s: $(iptables -S FORWARD 2>/dev/null | grep -- '^-A' | tr '\n' ';')"
			return 1
		fi
		sleep 2
		waited=$((waited + 2))
	done
	log "$BAN_CHAIN is first in FORWARD (waited ${waited}s)"
}

# user_first: FORWARD jumps to DOCKER-USER before DOCKER-FORWARD, else DOCKER-FORWARD accepts sandbox traffic
# before the DOCKER-USER rule sees it (seen in the lab after a firewalld reload plus `docker network rm`; a Docker
# restart puts it right). Sorted snapshots do not show order, so this is checked on its own.
user_first() {
	iptables -S FORWARD 2>/dev/null | awk '
		$1 == "-A" && $NF == "DOCKER-USER" && !fwd { user = 1 }
		$1 == "-A" && $NF == "DOCKER-FORWARD" { fwd = 1 }
		END { exit !user }'
}

# other_jumps prints, once each and in FORWARD's order, the chains FORWARD jumps to that are not Docker's: user
# chains only (`iptables -N`; built-in and extension targets such as REJECT or NFLOG are none), and every name
# starting with DOCKER counts as Docker's (Docker 29 has DOCKER, -BRIDGE, -CT, -FORWARD, -INTERNAL, -USER; older
# versions and swarm more). firewalld on nftables keeps no iptables chain.
other_jumps() {
	chains="$(iptables -S 2>/dev/null | awk '$1 == "-N" { print $2 }')"
	forward_targets | awk -v chains="$chains" '
		BEGIN { n = split(chains, c, "\n"); for (i = 1; i <= n; i++) user[c[i]] = 1 }
		($0 in user) && $0 !~ /^DOCKER/ && !seen[$0]++ { print }' | tr '\n' ' ' | sed 's/ $//'
}

# chain_name_ok NAME: a name the scripts can match and record safely (iptables allows more).
chain_name_ok() { printf '%s\n' "$1" | grep -Eqx '[A-Za-z0-9_.-]+'; }

# manifest_settings refuses a PROJECT or POOL other than the one an earlier setup worked with (manifest lines
# `project`, `uses project`, `root-device`; `uses pool`): a setup re-run would leave the old one behind, and the
# teardown would look for sandboxes in the wrong place. Lines a manifest lacks (older setups) are not compared.
manifest_settings() {
	[ -f "$MANIFEST" ] || return 0
	used_projects="$(sed -n -e 's/^project //p' -e 's/^uses project //p' -e 's/^root-device \([^ ]*\) .*/\1/p' "$MANIFEST" | sort -u)"
	for mp in $used_projects; do
		[ "$mp" = "$PROJECT" ] ||
			die "the setup worked with Incus project $mp (manifest $MANIFEST), the settings say $PROJECT: run with BACKEND_INCUS_PROJECT=$mp"
	done
	used_pools="$(sed -n 's/^uses pool //p' "$MANIFEST" | sort -u)"
	if [ -n "$used_pools" ] && ! printf '%s\n' "$used_pools" | grep -qxF "$POOL"; then
		die "the setup worked with pool $(printf '%s' "$used_pools" | tr '\n' ' ' | sed 's/ $//') (manifest $MANIFEST), the settings say $POOL: run with BACKEND_INCUS_POOL set as for the setup"
	fi
}

# ban_from_manifest applies the decision an earlier setup recorded; its last line counts. `ban-chain NAME`: NAME
# must stay first, for setup re-runs and the teardown alike; a BAN_CHAIN naming another (empty included) is refused.
# `ban-chain-none`: none needs to; only a setup with an explicit BAN_CHAIN=<name> overrides it (and records the
# name), the teardown refuses a name the setup never recorded.
ban_from_manifest() {
	last="$(grep -E '^ban-chain( |-none$)' "$MANIFEST" 2>/dev/null | tail -n 1)"
	case "$last" in
	"") ;;
	ban-chain-none)
		if [ -z "$BAN_CHAIN_SET" ]; then
			BAN_CHAIN_SET=1
		elif [ -n "$BAN_CHAIN" ] && [ "$SCRIPT" != host-setup ]; then
			die "the setup recorded that no chain must stay first in FORWARD (manifest $MANIFEST), BAN_CHAIN says '$BAN_CHAIN': run the setup with BAN_CHAIN=$BAN_CHAIN first, or leave BAN_CHAIN unset"
		fi
		;;
	*)
		seen="${last#ban-chain }"
		if [ -z "$BAN_CHAIN_SET" ]; then
			BAN_CHAIN="$seen"
			BAN_CHAIN_SET=1
		elif [ "$BAN_CHAIN" != "$seen" ]; then
			die "the setup recorded $seen as the chain that stays first in FORWARD (manifest $MANIFEST), BAN_CHAIN says '$BAN_CHAIN': run with BAN_CHAIN=$seen, or, if the host no longer has it, delete the line 'ban-chain $seen' from the manifest"
		fi
		;;
	esac
}

# resolve_ban decides once per run which chain, if any, must stay first in FORWARD. It never picks one itself:
# - a name (BAN_CHAIN=<name>, or recorded): a user chain that exists and is first now, else refused;
# - none (BAN_CHAIN= , or recorded ban-chain-none): nothing kept in place;
# - neither: FORWARD jumps to no chain that is not Docker's (other_jumps) → nothing to keep, nothing recorded;
#   it does → refused before any change, naming them: the owner decides once, and host-setup.sh records it. A chain
#   its owner is restoring (not first for a moment) is asked about as well, so a first run cannot miss it.
# BAN_SEEN=1: a name to keep first; BAN_NONE=1: none, decided (host-setup.sh records either).
BAN_SEEN=0
BAN_NONE=0
resolve_ban() {
	case "$BAN_REQUIRE" in
	0 | 1) ;;
	*) die "BAN_REQUIRE must be 0 or 1" ;;
	esac
	if [ -n "$BAN_CHAIN" ]; then
		chain_name_ok "$BAN_CHAIN" || die "BAN_CHAIN '$BAN_CHAIN' is not a chain name these scripts accept ([A-Za-z0-9_.-])"
		# iptables -S fails for built-in and extension targets (REJECT, NFLOG: measured), succeeds for a chain.
		iptables -S "$BAN_CHAIN" >/dev/null 2>&1 ||
			die "chain $BAN_CHAIN does not exist (named in BAN_CHAIN or recorded by an earlier setup): fix the name or wait for its owner to restore it; a host without one: BAN_CHAIN= (and, if the manifest $MANIFEST has a line 'ban-chain $BAN_CHAIN', delete that line)"
		ban_first || die "$BAN_CHAIN is not first in FORWARD now: wait for its owner to restore it"
		log "$BAN_CHAIN is first in FORWARD; it must be again after the changes"
		BAN_SEEN=1
		return 0
	fi
	[ "$BAN_REQUIRE" = 0 ] ||
		die "BAN_REQUIRE=1 needs the chain that stays first in FORWARD named: BAN_CHAIN=<name> (or recorded by an earlier setup)"
	if [ -n "$BAN_CHAIN_SET" ]; then
		log "no chain is kept first in FORWARD (BAN_CHAIN= , or recorded so)"
		BAN_NONE=1
		return 0
	fi
	jumps="$(other_jumps)"
	if [ -z "$jumps" ]; then
		log "FORWARD jumps to no chain but Docker's: no third party's chain to keep first"
		return 0
	fi
	die "FORWARD jumps to chains that are not Docker's: $jumps. If one of them is kept first by its owner (a ban or intrusion-prevention tool), run with BAN_CHAIN=<that chain> (it must be first then); if none needs to stay first, run with BAN_CHAIN= . The setup records the answer"
}

# preflight refuses unless the host has what the isolation design was measured with: firewalld on nftables, Docker
# on iptables-nft with its firewalld zone `docker` and DOCKER-USER chain, FORWARD dropping and jumping to DOCKER-USER
# before DOCKER-FORWARD, the units docker.service and (when Incus is installed) incus.service, and Incus without a
# managed network. A third party's chain kept first in FORWARD is checked when the host has one (resolve_ban).
preflight() {
	for c in docker firewall-cmd iptables nft ip ss systemctl awk comm sort; do
		command -v "$c" >/dev/null 2>&1 || die "$c not found"
	done
	[ "$(firewall-cmd --state 2>/dev/null)" = running ] || die "firewalld is not running"
	# Its nftables backend owns `table inet firewalld`; the iptables backend makes none.
	nft list table inet firewalld >/dev/null 2>&1 || die "firewalld does not run on nftables (no table inet firewalld): set FirewallBackend=nftables"
	iptables -V 2>/dev/null | grep -q nf_tables || die "iptables is not the nf_tables variant: $(iptables -V 2>&1)"
	docker info >/dev/null 2>&1 || die "Docker is not running"
	dfw="$(docker info --format '{{.FirewallBackend.Driver}}' 2>/dev/null || true)"
	case "$dfw" in
	*iptables*) ;;
	"") warn "Docker does not report its firewall backend; assuming iptables" ;;
	*) die "Docker's firewall backend is $dfw, not iptables" ;;
	esac
	# Docker's names, fixed in Docker: the zone its bridges join and the chain left to the admin.
	firewall-cmd --get-zones | tr ' ' '\n' | grep -qx docker || die "firewalld has no zone docker: Docker's firewalld integration is off"
	iptables -S DOCKER-USER >/dev/null 2>&1 || die "iptables has no DOCKER-USER chain"
	[ "$(iptables -S FORWARD 2>/dev/null | head -n 1)" = "-P FORWARD DROP" ] ||
		die "FORWARD's policy is not DROP (the isolation was measured with DROP; Docker leaves ACCEPT when IP forwarding was on before it)"
	user_first || die "FORWARD jumps to DOCKER-FORWARD before DOCKER-USER: restart Docker to restore its order"
	# The DOCKER-USER rule's unit is bound to docker.service, Incus' drop-in names incus.service.
	systemctl cat docker.service >/dev/null 2>&1 || die "Docker does not run as docker.service"
	if command -v incus >/dev/null 2>&1; then
		systemctl cat incus.service >/dev/null 2>&1 || die "Incus does not run as incus.service"
		managed="$(incus network list --format csv -c nm </dev/null | awk -F, '$2 == "YES" { print $1 }' | tr '\n' ' ')"
		[ -z "$managed" ] || die "Incus manages networks ($managed): Flow's sandboxes use Docker's bridge only"
	fi
	resolve_ban
	[ -z "$OTHER_CHURN" ] || log "differences matching OTHER_CHURN ($OTHER_CHURN) are shown, not counted"
	if [ "$(sysctl -n net.bridge.bridge-nf-call-iptables 2>/dev/null)" = 1 ]; then
		warn "br_netfilter is active: bridged traffic passes iptables, so same-bridge results differ from a host without it"
	fi
}

# --- snapshots ---

# snapshot DIR writes DIR/rules: the whole ruleset (iptables-nft, legacy tables, nft) and firewalld's runtime and
# permanent zones and policies, one fact per line with its context, counters dropped, sorted. Order is not
# compared: Docker and firewalld reorder on every reload; the kept-first chain's position is checked on its own.
snapshot() {
	mkdir -p "$1"
	{
		for t in iptables-nft-save ip6tables-nft-save iptables-legacy-save ip6tables-legacy-save; do
			command -v "$t" >/dev/null 2>&1 || continue
			"$t" 2>/dev/null | awk -v tool="${t%-save}" '
				/^#/ || /^COMMIT/ { next }
				/^\*/ { table = substr($0, 2); next }
				{ gsub(/ \[[0-9]+:[0-9]+\]/, ""); print tool " " table " " $0 }'
		done
		# Declarations get a line too: an empty table or chain is part of the state.
		nft -s list ruleset 2>/dev/null | awk '
			/^table / { tbl = $2 " " $3; print "nft " tbl " | table"; next }
			/^\t(chain|set|map|flowtable) / { obj = $1 " " $2; sub(/^\t/, "", obj); print "nft " tbl " | " obj; next }
			/^\t}$/ { obj = ""; next }
			/^}$/ { tbl = ""; next }
			{ line = $0; gsub(/^[ \t]+/, "", line); if (line != "") print "nft " tbl " | " obj " | " line }'
		for mode in "" --permanent; do
			for z in $(firewall-cmd ${mode:+"$mode"} --get-zones); do
				firewall-cmd ${mode:+"$mode"} --zone="$z" --list-all | fw_lines "firewalld${mode:+ permanent} zone $z"
			done
			for p in $(firewall-cmd ${mode:+"$mode"} --get-policies); do
				firewall-cmd ${mode:+"$mode"} --info-policy="$p" | fw_lines "firewalld${mode:+ permanent} policy $p"
			done
		done
	} | LC_ALL=C sort >"$1/rules"
}

# fw_lines splits firewall-cmd's listing into one value per line (interface lists come in any order).
fw_lines() {
	awk -v pfx="$1" '
		NR == 1 { next }
		/^[ \t]+[a-z0-9 -]+:/ {
			key = $0; sub(/:.*/, "", key); gsub(/^[ \t]+/, "", key)
			val = $0; sub(/^[^:]*:[ \t]*/, "", val)
			rich = (key == "rich rules")
			n = split(val, v, " ")
			if (n == 0) print pfx " " key
			for (i = 1; i <= n; i++) print pfx " " key " " v[i]
			next
		}
		rich { line = $0; gsub(/^[ \t]+/, "", line); if (line != "") print pfx " rich " line }'
}

# explained LINE: a difference Flow's setup accounts for (its bridge, subnet, range, policies, rule, table).
explained() {
	case "$1" in
	*"$BRIDGE"* | *flow-sb-* | *"$SUBNET"* | *"$RANGE"* | *"nft bridge $IPV6_TABLE "*) return 0 ;;
	esac
	return 1
}

# others LINE: churn of the kept-first chain, whose owner adds and removes rules (bans) at any time.
others() {
	[ -n "$BAN_CHAIN" ] || return 1
	case "$1" in
	*" -A $BAN_CHAIN "* | *"chain $BAN_CHAIN |"*) return 0 ;;
	esac
	return 1
}

# churn LINE: a change OTHER_CHURN names, never one of Flow's own lines.
churn() {
	[ -n "$OTHER_CHURN" ] || return 1
	explained "$1" && return 1
	printf '%s\n' "$1" | grep -Eq -- "$OTHER_CHURN"
}

# allowed MODE LINE: whether a difference is Flow's doing. setup: anything explained appears or disappears.
# teardown: only explained lines and Incus' per-NIC chains (`table bridge incus`) disappear; nothing appears.
allowed() {
	case "$1" in
	setup) explained "$2" ;;
	teardown)
		case "$2" in
		"- nft bridge incus "*) return 0 ;;
		"- "*) explained "$2" ;;
		*) return 1 ;;
		esac
		;;
	*) return 1 ;;
	esac
}

# compare FROM TO MODE prints the difference of two snapshots and fails on any line MODE does not allow (see
# allowed). The kept-first chain's churn and what OTHER_CHURN names are shown, never counted.
compare() {
	LC_ALL=C comm -13 "$1/rules" "$2/rules" | sed 's/^/+ /' >"$2/diff"
	LC_ALL=C comm -23 "$1/rules" "$2/rules" | sed 's/^/- /' >>"$2/diff"
	: >"$2/unexpected"
	: >"$2/expected"
	: >"$2/churn"
	while IFS= read -r line; do
		if allowed "$3" "$line" || others "$line"; then
			printf '%s\n' "$line" >>"$2/expected"
		elif churn "$line"; then
			printf '%s\n' "$line" >>"$2/churn"
		else
			printf '%s\n' "$line" >>"$2/unexpected"
		fi
	done <"$2/diff"
	printf '=== differences %s -> %s: %s expected, %s churn of others (OTHER_CHURN, not counted), %s unexpected\n' \
		"$1" "$2" "$(wc -l <"$2/expected" | tr -d ' ')" "$(wc -l <"$2/churn" | tr -d ' ')" \
		"$(wc -l <"$2/unexpected" | tr -d ' ')"
	sed 's/^/  ok  /' "$2/expected"
	sed 's/^/  churn  /' "$2/churn"
	if [ -s "$2/unexpected" ]; then
		sed 's/^/  UNEXPECTED  /' "$2/unexpected"
		fail "the ruleset changed in ways the $3 does not explain (above, also $2/unexpected)"
	fi
}

# residue DIR [BASELINE] fails on any line in DIR/rules that is Flow's (explained) and not in BASELINE: what the
# teardown should have removed and did not.
residue() {
	if [ -n "${2:-}" ] && [ -f "$2/rules" ]; then
		LC_ALL=C comm -23 "$1/rules" "$2/rules"
	else
		cat "$1/rules"
	fi | while IFS= read -r line; do
		if explained "$line"; then printf '%s\n' "$line"; fi
	done >"$1/residue"
	if [ -s "$1/residue" ]; then
		sed 's/^/  LEFT  /' "$1/residue"
		fail "Flow's changes are still there (above, also $1/residue)"
	else
		log "nothing of Flow's setup is left in the ruleset"
	fi
}
