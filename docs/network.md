# Sandbox network

How the sandbox is reached, what it reaches, and the limits it runs under.

The host is a shared server running Docker containers behind a layered firewall that must stay intact: Docker on
iptables-nft and firewalld on nftables (both required), possibly a third party's chain kept first in FORWARD (a
ban or intrusion-prevention tool's), tables of its own. Measured in the lab `flow-net` (report
`flow-net-findings.md`, owner's plans), with and without such a chain, then end to end with Flow itself.

- **Decision.** One Docker bridge network dedicated to Flow, `flow` on bridge `flowbr0` (`172.30.0.0/16`; Docker
  allocates only from `172.30.0.0/24`, the rest is the sandboxes' range `172.30.128.0/17`). Docker provides
  forwarding, masquerading, the firewalld zone `docker` and the separation from other Docker networks; neither
  Incus nor a bridged NIC adds a firewall rule. The sandbox has one `bridged` NIC on it with
  `security.port_isolation` (no L2 traffic between sandboxes; moot with one sandbox, kept), `security.mac_filtering` and
  `security.ipv4_filtering` with a static `ipv4.address` (no spoofing; Incus adds its `table bridge incus`
  chains, which do not depend on `br_netfilter`). No IPv6 in the sandbox: host-setup's nftables table
  `bridge flow_sandbox` drops every IPv6 frame entering `flowbr0`, and every VLAN-tagged one (nft sees a tag's
  ether type as `8021q`, also for a priority tag that Linux takes as untagged; measured) (`meta ibrname`, so a re-created bridge is
  covered; bridge-family hooks need no `br_netfilter`), and the bridge's host side has `disable_ipv6=1`. Other
  Docker networks keep their IPv6 (the owner's Traefik network has it). Measured before (lab, firewalld's
  `IPv6_rpfilter=strict`; the L2 results with the bridge-nf-call sysctls at 0, standing in for a host without
  `br_netfilter`): the earlier zone-wide firewalld IPv6 reject cut every IPv6 Docker network's containers off
  from the host over IPv6 (ping to the gateway refused; inbound to published ports and egress kept working,
  neighbour discovery only because firewalld's stock policy `allow-host-ipv6` accepts it first); without that
  reject a sandbox reached the host over link-local (published ports through docker-proxy), and Flow's container at
  L2 whenever its leg on `flow` had IPv6 (Docker leaves it off: `disable_ipv6=1` on an IPv4-only network's
  endpoint). With `IPv6_rpfilter=no` a sandbox's SYN from a spoofed global source to a published IPv6 port was
  DNAT'd onto the container's bridge (blind: the answer goes to the spoofed address); with strict none was seen
  arriving, by firewalld's `fib saddr` check (inferred from its rule, not traced). Rejected: Incus'
  `security.ipv6_filtering` with `ipv6.address=none` (refuses to start the NIC without `br_netfilter`:
  "security.ipv6_filtering requires bridge netfilter", Incus 6.0.4, measured), a narrower firewalld rule (addresses
  only; the open path used a link-local source, which every bridge's containers share). Settings: `BACKEND_SANDBOX_BRIDGE`,
  `_SUBNET`, `_RANGE`, `_GATEWAY`, `_RESOLVERS` (`config/network.go`); `deploy/host-setup.sh` reads the same names.
  Rejected: an Incus-managed bridge with an Incus ACL (a second firewall manager on a host whose firewall must stay
  as it is); `enable_icc=false` (loads `br_netfilter` host-wide, changing bridged traffic for every container); a
  firewalld zone of its own for `flowbr0` (conflicts with Docker's runtime zone membership).
- **Host additions**, by the owner's hand with `deploy/host-setup.sh` (preconditions in its header; baseline, dry
  run, verified diff, `OTHER_CHURN` names others' churn to show but not count; a third party's chain kept
  first in FORWARD is never guessed: while FORWARD jumps to a chain that is not Docker's and nothing is recorded,
  the setup refuses and asks for `BAN_CHAIN=<name>` (kept first before and after) or `BAN_CHAIN=` (none), and
  records the answer; a recorded name must exist and be first, `BAN_REQUIRE=1` refuses without a name) and reversed by `deploy/host-teardown.sh`: firewalld policies `flow-sb-host` (range → host rejected),
  `flow-sb-docker` (range → other Docker bridges, also the routed hairpin back
  onto `flowbr0`: other containers on the bridge, the image builder) and `flow-sb-lan` (range → 10/8, 172.16/12, 192.168/16, 169.254/16 with cloud metadata,
  100.64/10 behind the host, which it forwards otherwise: measured; so resolvers must be public or on the sandbox
  subnet, the config refuses others); one `DOCKER-USER` rule against published ports of other containers (firewalld accepts
  DNAT'd traffic before any policy), kept by the unit `flow-sandbox-published.service` (inserts it after Docker,
  before Incus; no ExecStop, so a Docker stop leaves it: measured without a gap across restarts and a simulated
  boot), effective only while FORWARD jumps to `DOCKER-USER` before `DOCKER-FORWARD` (the scripts check; once seen
  reversed in the lab until Docker restarted); the IPv6 table and sysctl above, kept by
  `flow-sandbox-ipv6.service` (bound to Docker like the rule's unit, before Incus; measured across a Docker
  restart, a firewalld reload and `docker network rm`/`create`, after which the sysctl is back at 0 until the unit
  runs again and the table holds alone); Incus ordered after Docker; Incus' API on the sandbox network's
  gateway (`INCUS_LISTEN`, `172.30.0.1:8443`): Flow's container cannot reach the host's loopback, the sandbox is
  refused there by `flow-sb-host`, and every other container (all Docker bridges are in zone `docker`) by
  `flow-sb-incus`, which lets only Flow's static address (`CONTAINER_ADDRESS`, `172.30.1.2`, outside Docker's and
  the sandboxes' ranges) through, and for a wildcard `INCUS_LISTEN` refuses IPv6 to the port from every container
  (every wildcard spelling binds `*:port`, measured; Flow dials over IPv4); matched by source address, so a container on `flow` with raw sockets could forge
  it or take the address over on the bridge (not measured); Incus' client certificate stays the other bar. `flow-incus-listen.service`
  sets the listener again once Docker made the bridge (Incus binds a missing address once more after 30 s, then
  never; measured);
  the restricted project, which needs `restricted.devices.nic=allow` (a restricted project refuses NICs on an
  unmanaged bridge; measured). Owner's risk, measured on Incus 6.0.4: `allow` also lets the certificate's holder
  attach a NIC to any host bridge (other Docker networks, filtering off) and use macvlan, ipvlan, routed, p2p and
  physical (a host interface moved in); host disks and privileged containers stay refused. Nothing narrower
  exists: the values are `block|managed|allow`, a restricted project must have its own profiles, and under
  `managed` even the admin cannot put the bridged NIC into its profile.
- **Guest configuration** from outside, no exec: before every start Flow writes eth0's systemd-networkd unit
  (`layout.NetworkConfig`: address, gateway, resolvers, `LinkLocalAddressing=no`) with the file API, which works on
  stopped containers. The base image has no DHCP unit and no address of its own.
- **Address.** The sandbox has one fixed address, `BACKEND_SANDBOX_ADDRESS` (default the range's first usable), in
  the range (never `.0`/`.255`, the gateway, a resolver or the image builder's, `sandbox.Network.BuilderAddress`),
  set on the NIC before every start. The address pool is gone: with one sandbox there is nothing to assign.
- **What the sandbox reaches** (measured from Flow's own sandboxes): internet and public DNS; nothing on the host (any
  address, loopback-bound services, IPv6); no container of another Docker network, published ports included; no
  private, link-local or shared network behind the host; nothing on `flowbr0` through the gateway (other containers on the
  bridge, the image builder); with a
  foreign source address or MAC nothing at all. Flow (and a
  container on `flow`) reach flowd in the sandbox. In production the sandbox also reaches every container on
  `flow` at L2: the host has no `br_netfilter`, so bridged frames meet no firewall (the lab blocks them only
  because its kernel has it). Hence: Flow's browser API is never served there
  (`sandboxes.OffSandboxNetwork`, which also refuses IPv6 link-local addresses, and the config refuses a
  `BACKEND_ADDR` on the subnet; it judges addresses, not the interface a request came in on, so global IPv6 on
  Flow's `flow` leg would pass: the bridge's IPv6 drop and Docker's `disable_ipv6` on that leg are the bar), and
  everything listening
  on `flow` authenticates; flowd's own API takes only Flow's token. The guard judges the local address
  as well, so Flow's container must also be on the reverse proxy's network and the proxy must reach it there
  (Traefik: label `traefik.docker.network` naming the proxy's network, else Traefik may pick the `flow` address):
  a container whose only network is `flow` refuses every request but loopback ones, and logs that as an error at
  start.
- **Ports.** One network namespace for every project's sessions, no isolation between sessions: two that bind the
  same port get a plain "address in use". A port opened by a session's processes is attributed to the session by
  its cgroup; a Flow unit counts only directly in `/system.slice/`. Docker runs rootless as the agent: its own dockerd in a systemd user unit
  (`/etc/systemd/user/docker.service`, `user@65532.service` through linger, sub ids 100000-165535), socket
  `/run/user/65532/docker.sock`; the rootful `docker.service`, `docker.socket` and `containerd.service` are masked,
  `/var/run/docker.sock` does not exist. flowd (root) tells a rootless image by that unit file and uses the agent's
  socket; an older image keeps rootful Docker until its sandbox is rebuilt. Container root is the agent's uid on
  bind mounts, other container uids are sub ids (100000+); native overlayfs with the containerd snapshotter, no
  penalty against rootful (pull 5.98 s vs 5.85 s, measured). Ports below 1024 stay publishable (the image sets
  `net.ipv4.ip_unprivileged_port_start=0`). `--network host` and host-gateway work (measured). `--network host`
  is Docker's detached network namespace mode: the container's listener answers on the sandbox's 127.0.0.1 and
  shows in its socket list. host-gateway goes through rootlesskit's host loopback
  (`DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false`, `host-gateway-ip` 10.0.2.2), so a container reaches
  sandbox servers, also ones bound to 127.0.0.1; without both it is docker0 inside rootlesskit's namespace and
  reaches none. The price: every container, and every `docker build` RUN step, reaches every listener on the
  sandbox's 127.0.0.1 through 10.0.2.2, which rootful containers on the bridge could not. The two that matter ask
  for a credential (flowd's 7433 its bearer token, `opencode serve`'s 4096 its password); a session's dev servers
  bound to loopback are reachable from its own and other sessions' containers. `--privileged` containers run inside the agent's user namespace. A
  published port's listener is `rootlesskit` in the agent's user manager
  (`…/user@65532.service/app.slice/docker.service`), containers sit in
  `…/user@65532.service/user.slice/docker-<id>.scope`. A port Docker publishes is attributed
  through the container's compose label `com.docker.compose.project.working_dir`, matched to the session's
  worktree; a container without that label (plain `docker run`) is attributed to no session. Compose names a project after its directory's basename (`<repo>`), so two checkouts of a repository with the same
  name (two sessions on one repository, as today within a project, or two projects) share a compose project in the
  one Docker daemon. Flow sets no `COMPOSE_PROJECT_NAME`; accepted, as on a laptop. So an archive removes a
  session's containers by ID and leaves the project's volumes and networks (see lifecycles.md, What an archive ends).
  flowd's `GET /v1/ports` lists them (`flowdproto.Listener`, sorted by port): it reads `/proc/net/tcp{,6}` and the
  socket owners' cgroup, comm and cwd on request only, cached 1 s, no poller. Only processes in a session, terminal,
  job, `flow-opencode` or Docker unit count; flowd's port 7433 and opencode serve's 4096 never. Attribution: the
  session unit's id; a terminal's session; a cwd inside a claimed session directory; for Docker's listener the container
  publishing the port (Engine API on the agent's socket, compose working_dir inside a session directory). Docker
  unreachable → no session, never a failed scan. An unattributed listener of `flow-opencode` is a stray
  (`Listener.stray`): the one unit runs every OpenCode session and only the cwd tells them apart, so a server started
  outside the session directories (`/tmp/opencode`) belongs to an unknown session. No archive ends it: processes are
  found by cwd. One more socket on the port from a Docker, job or terminal unit keeps it shared.
  `/v1/ports/<port>/…` (any method, WebSocket upgrades included) proxies to that port on the sandbox's loopback
  (127.0.0.1, ::1 when that refuses), behind the same bearer token, only for a port the cached scan lists; any other
  is 404, refused and not listening alike, a dead upstream 502. The path below the prefix reaches the app with
  `Host: localhost:<port>` (Vite refuses unknown hosts); `Authorization` and `Flow-Protocol` never do. No timeout,
  streams flush at once (SSE, HMR). The client's `Port(port)` is the matching reverse proxy, flowd's answers as
  they are.
- **Sandbox egress** (`BACKEND_EGRESS_PROXY`, default off). On, the sandbox reaches the internet through Flow
  (`internal/egress`), no TLS interception. The proxy listens whenever `BACKEND_EGRESS_LISTEN` is set, switch on or
  off: hosts started while it was on keep the proxy in their environment until they end, so switching off must not
  cut them; the switch only tells flowd what to do (below). One decision per target
  (`egress.Decide`: host, port; who asked changes nothing): denying rules, the built-in list (agents' APIs, GitHub, the registries),
  allowing rules, the hour's allowances, then the mode: `off` (allow, log as `unlisted`), `ask`, `strict` (refuse);
  one mode for the whole sandbox, `owner_profile.egress_mode`, default `off`. A rule without a port is 443 and 80; an
  answer for another port stores that port, or the retry would ask again.
  Rules (`egress_rules`, kind `host`: a host, `*.domain` or a label glob, allow or deny; kind `net`: an IPv4 address or CIDR
  network, deny only, refused after resolution in every mode like the built-in refused classes, even for an allowed
  host) hold for the whole sandbox; the project that asked first
  is only noted, and its delete takes its rules in the same transaction (foreign key, cascade): another project's
  next connection asks again. A deny put by hand belongs to no project, also where it replaces a project's rule, and
  stays: the delete would open the host again, in mode `off` without asking. Mode `ask`: the connection is held while the owner is asked, about 25 s on Way 1 (gh,
  Go, Chromium, apt wait 30-60 s on a CONNECT) and 8 s on Way 2 (Node and docker pull give up their TLS handshake
  after 10 s, measured), told apart by flowd's `Flow-Intercepted` header on its CONNECT (a client faking it only
  waits shorter); then refused. The question stays open 10 min, one per host and port however many connections ask
  (`egress.asked` / `egress.settled` on `/api/events`, a needs-you push note); the answer counts for the next try.
  Always and Block store a rule, Allow for 1 h an allowance (`egress_allowances`, one per host and port, a restart
  keeps it). It is given without a question too (`POST /api/egress/allowances`, a single host no deny rule covers; a
  running one begins anew), listed while it runs (`GET`) and ended early (`DELETE …/{allowanceId}`). A deny
  rule ends the running ones it covers in the same write: its removal revives none. Label glob (`build*.example.com`, `*` any text inside the first label, at least 3 other characters
  there): numbered sibling hosts (Azure's `productionresultssaN.blob.core.windows.net`) would otherwise take a rule
  and a question each. Flow suggests one (the first label's single digit run as `*`) on a question while an allowing
  rule for the port or another open question shares it (answer `pattern`), and in the overview's `merge` for two
  or more rules. A stored glob removes the single-host rules of its verdict and port it matches. A generated name
  (first label 16 characters or more and three or more letter/digit switches beside the hyphens: a hash or a CDN's
  shard, `rr4---sn-ajaig5-52.gvt1.com`) gets `*.` plus its registered domain (public suffix list) when that is the
  host's parent or grandparent, offered on its first question without a sibling (lens resolved 180, then 265 hash
  names under `ipverse.net`, a question each). A deeper name never gets one (no `*.windows.net`), nor a name under
  a shared-hosting domain the public suffix list misses (`amazonaws.com` and friends, named in `decide.go`); the
  pattern also covers named hosts below the domain, while `hour` and `block` stay per host. A stored `*.domain`
  removes the single-host rules of its verdict and port it matches, like a glob. One push note per pattern and port
  while questions are open; the next oldest gets one when the answer stored no pattern. Two or more stored single
  allow rules of one pattern and port are grouped once at the first start (`owner_profile.egress_grouped_at`, set
  before the attempt: exactly one, so a later deliberate single-host rule is never widened by itself; a failure is
  left to the overview's `merge`). The Unapproved entries carry the pattern. Every change (answer, rule by hand,
  removal, mode) settles the open questions it now decides. Questions
  block no turn and do not count as busy. Rules and mode are read from memory per connection, written through to
  the database first.
  Descriptions: each host or pattern gets a few words on what runs over it, from the helper model (task
  `egress_hosts`, 20 hosts a call) in the background, never on the hold; wanted on a question, a host rule put and
  every read of the lists (rules, recent log, built-ins, questions: the backfill). Kept in `egress_hosts` and
  memory; an empty (or null) answer (the model does not know it) is kept and never asked again, a host left out is
  asked again after 10 min. A failed call stops the drain: its batch and every host still queued wait 10 min. At most
  30 calls a rolling hour (the sandbox names the hosts, it must not buy unlimited helper calls); beyond that the
  queue waits for the oldest call to age out. Hosts over 100 characters are not asked. At start, rows older than the
  log's 30 days whose host is no rule, no log host and not built-in are pruned. `egress.described` (no payload)
  tells clients to re-read the lists; a client re-reads on every stream reopen too (no replay). `egress.unseen`
  carries the count of unapproved host:ports (unlisted, refused, waiting; a preview host the proxy lets through as
  Flow's own is none) first seen after the owner last opened the Unapproved tab (`owner_profile.egress_seen_at`, same
  on every device), counted again at each change and once a minute (entries age out of the 7 days, an hour's allowance
  ends), sent when it changes; a client re-reads `GET /api/egress/unseen` on stream reopen. First seen is the start of
  the host:port's current run over the 30-day log (a silence of over 7 days starts a new one), so a host knocking daily
  stays seen while the window moves. After its allowance ended a host is no unapproved one until the sandbox tries it
  again (the recent log keeps it); back, it is first seen no earlier than that end, so new unless the tab was opened
  since. The ended row carries this and stays 7 days. Each unapproved entry says whether it is new (`new`), the count
  is exactly those. The tab posts back the time of its read, and a row is stamped when handed to the
  recorder (after the lookup; a held connection from its arrival), so nothing recorded after the read is marked seen.
  Hostnames go
  to the helper's provider; without `BACKEND_HELPER_MODEL` nothing is asked, stored texts are still served. Whatever the decision, the target check holds: Flow resolves the name itself (IPv4 only) and
  dials exactly the address it checked, over IPv4 only; IP literals are refused (the interception pool
  `198.18.0.0/15` with them), and so is a name with any address that is private, shared, loopback, link-local
  (metadata), multicast, reserved, on the sandbox subnet, Flow's own public address (the A records of
  `BACKEND_PUBLIC_FQDN`, and of `BACKEND_PREVIEW_DOMAIN`'s apex when it differs, read at start and every 10 min) or
  in a `net` rule, so rebinding onto the bridge or the host fails.
  Preview hosts (`preview-<short>-<port>.<BACKEND_PREVIEW_DOMAIN>`, exactly that shape) on 443 and 80 are Flow's
  own: allowed in every mode without a rule or a question (owner rules are not consulted), and exempt from the
  own-address refusal only, so an agent can open its own preview; other ports and other names on that address stay
  refused. The proxy sees no further than the CONNECT target: inside the tunnel a client can name Flow's public host
  (SNI, `Host`), so the front door is reached like from the internet, guarded by Flow's sign-in alone.
  The proxy listens on `BACKEND_EGRESS_LISTEN` (production `CONTAINER_ADDRESS:3128`; flow-dev, Flow on the host,
  the bridge's gateway), the address the sandbox dials too, and serves only the sandbox's address; anything else is
  closed unanswered. CONNECT and plain http; a refusal is a 403 with a short reason (clients show "Forbidden" or
  "tunnel failed", measured). A CONNECT is dialed before the 200: a client that leaves cancels the dial. Origin:
  `Proxy-Authorization` Basic user `s-<session id>` with an empty password (git, wget and pip need the empty
  password; git also `GIT_HTTP_PROXY_AUTHMETHOD=basic`), looked up to its project; none or an unknown one is an
  unknown origin, never a 407. The session id is no secret, only a label. Every decision goes to `egress_log`,
  aggregated in memory per UTC day, host, port, verdict and project and written in one transaction every 30 s
  (at most 10'000 distinct rows between writes), 30 days kept; a deleted project's rows keep their counts without
  it.
  The gate (`BACKEND_EGRESS_GATE`, `flow egress-gate`, a container of its own): the same proxy without the decision.
  Why: each stop of Flow closed all tunnels (39 starts in 3 days, one cost a reviewer 9.5 min of a model's answer);
  the client reconnects in under a second but its answer begins again. Set, `Env.Egress` names the gate; Flow's own
  listener stays for units started before. Per connection the gate asks Flow over a unix socket in a shared directory
  (`decide.sock`; host, port, session, intercepted), gets the checked addresses or a refusal's code, and refuses the
  fixed ranges and the sandbox subnet itself before it dials. It has no rules, no database, no secret: it is what the
  sandbox talks to. Flow away: open tunnels go on, a new connection (one held for the owner's answer too) is asked again for up to
  20 s (8 s on Way 2), then refused with a 503; never let through undecided. flowd's probe gets its 204 from the
  gate only once Flow answered it, so a gate without its socket never takes the sandbox over. Flow serves the socket
  without the setting too, for units still on the gate after a switch back. The calls carry a version in their path
  and keep their meaning, since a gate runs on over many releases. The gate reports every 10 s whether it listens; 30 s
  without a report is `proxy_down`. Way 2's connections still end with a flowd restart: flowd carries them.
  Two ways in, one decision. Way 1, the explicit proxy: with the switch on, Flow's push carries `Env.Egress` (proxy,
  sandbox address); session, terminal and job units get `HTTP(S)_PROXY`/`http(s)_proxy` (`s-<session>:@` for a
  session's or terminal's, none for a job), `GIT_HTTP_PROXY_AUTHMETHOD=basic`, `NODE_USE_ENV_PROXY=1`,
  `NO_PROXY` with loopback, the private ranges, `.local`/`.internal`/`.localhost` and the sandbox address (the proxy
  would refuse them; Node honours no CIDR there); `flow-opencode.service` the same without userinfo (in its
  `opencode.env`; the restart a change owes waits for every running OpenCode turn, unbounded, since either way
  works meanwhile), flowd's own git calls too. Docker gets none: Way 2 carries it. Way 2, everything else
  (`internal/egressd`, flowd as root in the sandbox's netns): flowd's DNS on `<sandbox address>:53` answers A for a
  name under an ICANN TLD with a fake address from `198.18.0.0/15`, stable per name (map on `/run/flow`, so a flowd
  restart keeps it; an address is held 24 h after the last connection through it and in any case 5 min after it was
  last handed out, one never used only those 5 min), AAAA and every other type empty, anything else NXDOMAIN (compose service names leak to it:
  measured); an nftables table `flow_egress` (google/nftables, replaced whole, so restarts are idempotent) redirects
  TCP to the pool to flowd's listener on 7435 (nat output and prerouting) and rejects UDP to it (QUIC falls back);
  the listener reads `SO_ORIGINAL_DST`, maps the address back to its name and opens `CONNECT name:port` at Flow
  (unknown origin), a refusal is a TCP reset. flowd engages only after a probe through the proxy got its 204
  (`egress.ProbeHost`): DNS and listener, then the rules, then eth0's resolvers through a networkd drop-in on `/run`
  (`networkctl reload`, running downloads survive: measured); off in reverse. A failed probe leaves the sandbox as
  it was and retries every 30 s, so a wrong address or a missing firewall hole never cuts running work off. Listeners
  that fail to start on a change of an engaged setting fail closed: rules and resolvers stay, no DNS until a retry
  engages, never direct past the deny rules. The
  base network file keeps the real resolvers; the setting is kept on `/run`, so a restarted flowd re-engages before Flow
  pushes; it first takes the earlier flowd's rules and drop-in away (nobody listens behind them) and engages again
  only after its probe passed. Units read the proxy at their start: those
  started while on keep it after the switch goes off, which is why the proxy listens as long as the address is set.
  `GET /v1/egress?direct=<ip:port>` reports engaged, DNS, listener and what a direct connection to that address
  did: reached, refused (a reject, unreachable or reset came back) or unknown (a timeout: a dropping firewall and a
  dead uplink look alike). Flow names an address of github.com (built-in, so every network reaches it; `1.1.1.1:443`,
  flowd's fallback when github.com does not resolve, is often filtered and reads as unknown); Flow asks 20 s after
  each bring-up and every 10 min. The lock's state for the settings page:
  `locked` (refused), `not_locked` (reached: host-setup's `flow-sb-egress` missing), `proxy_down` (Flow's listener,
  the gate, or flowd's DNS and interception not running, or the sandbox still on an earlier proxy because the wanted one
  fails its probe, or Flow's own public address not resolved yet: looked up before the
  proxy listens, retried every 30 s), `unknown` (sandbox not warm, no answer, timeout, Flow just started), `off` (switch off).
  Turning `proxy_down` or `not_locked` sends a system push note, once per bad state: a sandbox stop and start in
  between (unknown) is no change, only a good state is. Flow's own stop (a deploy) is neither: the listener's end
  with the server is not reported. The lock itself is the host's
  (`EGRESS_LOCK=1`, docs/deploy.md): the sandbox's address reaches nothing outside its subnet, DNS included.
- **Missing bridge.** `docker network rm` deletes `flowbr0` even with the sandbox attached; it runs on, cut off,
  and Incus never re-attaches it. Flow checks the bridge's ports before every bring-up: bridge missing → the
  sandbox is `failed` (`sandbox_network_missing`), nothing is created, started or delivered and nothing retries by
  itself; bridge back but the sandbox cut off (or on another address than the configured one, which is
  `sandbox_unavailable`) → the next bring-up restarts it onto the bridge (`Warm` only reports it). A cached flowd
  connection is handed out only while the instance runs, carries its address and is a port of the bridge.
- **Limits.** Sandbox memory = host RAM less `BACKEND_SANDBOX_MEMORY_RESERVE_MIB` (default 4096), host RAM read
  from Incus `GET /1.0/resources` at every create and start (the restricted certificate may read it, measured).
  Host RAM less the reserve below 2048 MiB, or host RAM unreadable: the bring-up fails (`sandbox_unavailable`), never
  a limit of 0, which would mean none. (One project's full check peaks at about 4 GiB, page cache included, so a
  sandbox limit below 4 GiB fits no full check.) `BACKEND_SANDBOX_CPUS` 0 (no cap; a 4-CPU cap held a race-enabled
  gate at its quota for about 10 min). With CPUS 0 the sandbox is pinned (an Incus CPU set, cpuset) to
  all host threads but the lowest `BACKEND_SANDBOX_RESERVED_CPUS` (default 1), so the host keeps a thread however
  much builds; an explicit count is a plain number, which Incus load-balances over every thread as before. Reading
  the host's threads needs /1.0/resources; without it, no reserve (no limit). Both limits are set at create and
  again before every start, so a changed setting reaches a stopped sandbox (a CPU count of 0 moves it to the
  reserve's set); the CPU and process limits (below) also live at every bring-up of a running instance, memory not (a lower
  memory limit live would OOM-kill running work). Per session unit (the host and, for Claude, everything its agent
  runs; an OpenCode agent's work runs in the one `flow-opencode.service` all OpenCode sessions share, which
  Flow gives no limit of its own: the sandbox's alone cap it):
  `BACKEND_SESSION_MEMORY_MIB` (default the sandbox's host-derived limit less 1 GiB, `config/limits.go`, resolved
  at each bring-up from the host RAM it reads, so a host with other RAM counts from the next bring-up without a
  restart of Flow; sessions start only after a bring-up; owner decision: one session may use nearly all of the
  sandbox), `BACKEND_SESSION_CPU_PERCENT` (default none; all but one of the
  sandbox's CPUs × 100 when the sandbox has a limit), `BACKEND_SESSION_TASKS_MAX` 4096, `MemorySwapMax=0`; never
  above the sandbox's. Session units already running keep the quota they started with until their host restarts.
  Processes: sessions, terminals and setup jobs are capped per unit by `TasksMax`, but a `docker run` from a session
  lands in the agent's user slice (`user-65532.slice`), outside every session unit's `TasksMax` (the image lifts
  the slice's default `TasksMax`, systemd's 33 %, measured 10'813 of 32'768; its user manager is delegated all of
  the sandbox's controllers, cpu, cpuset, io, memory, pids, so container limits apply as under rootful Docker), and
  the agent can
  start units of its own in its user manager (`systemd-run --user`), outside its session unit's limits; the
  instance as a whole, inner Docker and those units included, is capped by
  Incus `limits.processes` (`BACKEND_SANDBOX_PROCESSES`, default 32768: eight sessions at 4096; 0: none; a value
  below `BACKEND_SESSION_TASKS_MAX` plus 1024, or any value with sessions unbounded, refuses Flow's start), set at
  create and before every start. It also reaches a running sandbox at Flow's next bring-up of it (a Flow restart
  does one), without a sandbox restart; a value not above the sandbox's current process count waits for the next
  start (a `pids.max` kills nothing, but one below the count fails every fork). Measured on
  Incus 6.0.4: without it the instance's `pids.max` is `max` and a loop in an inner container reached 10'678
  processes in 12 s, still growing; set through Flow's restricted certificate it took effect at once.
  The per-session cap does not protect the sandbox: with sessions of every project in one sandbox, several together
  can reach the sandbox limit, and what OpenCode sessions run in their shared unit can on its own. So `flowd.service`
  gets `OOMScoreAdjust=-900` (session and terminal units keep the
  default; sessions run as their own units, so nothing inherits it): the kernel's OOM killer takes a session's
  processes, not the supervisor, and a hit kills one session's work, not all of them. `flow-opencode.service` keeps
  the default: the OpenCode agent's shell commands (builds, tests) are its children and would inherit a lower score,
  so the kernel would kill Claude sessions' processes first.
- **No memory admission.** With one sandbox sized from host RAM there is nothing to admit:
  the `sandbox_memory_full` error code is gone. Kept from
  their measurements: a limit is a cap, not a reservation (owner decision: no fixed allocation; measured idle: empty
  96 MiB, one idle session 240 MiB, three 763 MiB); the instance state's `memory.usage` is `memory.current` with the
  page cache in it (measured, Incus 6.0.4: an idle sandbox just booted 270 MiB, 210 MiB of it inactive file cache),
  so a working set needs Incus' metrics (`/1.0/metrics`: `MemTotal − MemFree` less `Inactive_file`); Incus'
  project `limits.memory` counts stopped instances too (measured); host-setup sets none.
