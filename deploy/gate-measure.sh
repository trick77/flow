#!/bin/bash
# Gate slots: how many full checks (make check) fit side by side in the Flow sandbox, for the gate queue's
# concurrency. Run by the owner by hand, never by Flow; copied to the host, as root:  bash gate-measure.sh [n2]
# It starts itself as the unit flow-gate-measure and returns at once. Progress: systemctl status flow-gate-measure.
# Result: /root/flow-gate-measure.txt. Stop: systemctl stop flow-gate-measure (stops the runs' units in the sandbox too). Full run 70-90 min, n2 ~20 min; loads the sandbox fully, running sessions get
# slow meanwhile.
# As Flow runs an agent's check: each make check is its own unit in the sandbox (flow-gate-<scenario>-<n>), started
# as the agent user with the settings of a Flow unit (supervisor/units.go: MemorySwapMax=0, OOMPolicy=continue) and a
# running session unit's limits (MemoryMax, TasksMax, CPUQuota). incus exec only starts units and asks, it never
# holds a run; the host watches each unit's cgroup.
set -u

if [ -z "${INVOCATION_ID:-}" ]; then
  [ "$(id -u)" = 0 ] || { echo "run as root"; exit 1; }
  if systemctl is-active -q flow-gate-measure; then echo "flow-gate-measure is already running"; exit 1; fi
  systemd-run --unit flow-gate-measure --collect --quiet -p Restart=no bash "$(readlink -f "$0")" "$@" || exit 1
  echo "started. progress: systemctl status flow-gate-measure  result: /root/flow-gate-measure.txt"
  exit 0
fi
exec >/root/flow-gate-measure.txt 2>&1

P=flow
S=$(incus list --project "$P" -f csv -c n | head -1)
[ -n "$S" ] || { echo "no sandbox instance in project $P"; exit 1; }
CG=""
for d in /sys/fs/cgroup/lxc.payload.*"$S"; do [ -d "$d" ] && { CG=$d; break; }; done
[ -n "$CG" ] || { echo "no cgroup for $S"; exit 1; }
SCR=/srv/flow-work/gate-measure
RES=/root/flow-gate-measure.d
rm -rf "$RES"; mkdir -p "$RES"

sx() { incus exec "$S" --project "$P" -- "$@" </dev/null; }
# The agents' environment (host/claude/env.go, supervisor/docker.go).
ENV=(--setenv=HOME=/home/flow --setenv=PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
  --setenv=GOMODCACHE=/srv/flow-home/cache/go-mod --setenv=GOCACHE=/srv/flow-home/cache/go-build
  --setenv=GOLANGCI_LINT_CACHE=/srv/flow-home/cache/golangci-lint --setenv=npm_config_cache=/srv/flow-home/cache/npm
  --setenv=PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright --setenv=GH_CONFIG_DIR=/run/flow/credentials/gh
  --setenv=XDG_RUNTIME_DIR=/run/user/65532 --setenv=DOCKER_HOST=unix:///run/user/65532/docker.sock --setenv=LANG=C.UTF-8)
agent() { # agent <cwd> <cmd…>: a short command as the agent user (git setup only, never a check)
  local d=$1; shift
  incus exec "$S" --project "$P" --cwd "$d" -- runuser -u flow -- env -i HOME=/home/flow \
    PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin GH_CONFIG_DIR=/run/flow/credentials/gh "$@" </dev/null
}
cleanup() { sx sh -c "systemctl stop 'flow-gate-*' 2>/dev/null; rm -rf $SCR"; }
trap cleanup EXIT
trap 'exit 143' TERM INT # systemctl stop flow-gate-measure: the EXIT trap stops the runs' units too

echo "== host"
uname -srm; nproc; free -g | sed -n 2p
echo "sandbox $S: limits.cpu=$(incus config get "$S" limits.cpu --project "$P") limits.memory=$(incus config get "$S" limits.memory --project "$P")"
echo "cgroup $CG: memory.max=$(cat "$CG/memory.max") cpu.max=$(cat "$CG/cpu.max")"
echo "sandbox nproc: $(sx nproc)  mem: $(sx free -m | sed -n 2p)"

# A session unit's limits: what an agent's check runs under (supervisor.go: limitProps(sp.Limits)).
LIM=()
SU=$(sx sh -c "systemctl list-units --plain --no-legend 'flow-session-*' | awk '{print \$1}' | head -1")
if [ -n "$SU" ]; then
  for kv in $(sx systemctl show "$SU" -p MemoryMax -p TasksMax -p CPUQuotaPerSecUSec); do
    k=${kv%%=*}; v=${kv#*=}
    [ -z "$v" ] || [ "$v" = infinity ] && continue
    case "$k" in
      MemoryMax|TasksMax) LIM+=(-p "$k=$v") ;;
      CPUQuotaPerSecUSec) LIM+=(-p "CPUQuota=$(awk -v q="$v" 'BEGIN { if (q ~ /ms$/) printf "%d%%", q/10; else printf "%d%%", q*100 }')") ;;
    esac
  done
  echo "limits of $SU: ${LIM[*]:-none set}"
else
  echo "no session unit running: the runs get no session limits"
fi

# Sources: flow, loom, and a third repo with Postgres in its ship.yaml (else the first other Go repo).
src() { sx sh -c "ls -d /srv/flow-work/work/$1-*/$1 2>/dev/null | head -1"; }
FLOW=$(src flow); LOOM=$(src loom); THIRD=""
for d in $(sx sh -c 'ls -d /srv/flow-work/work/*/*/ship.yaml 2>/dev/null'); do
  r=${d%/ship.yaml}
  case "$r" in "$FLOW"|"$LOOM") continue ;; esac
  if sx grep -qi postgres "$d"; then THIRD=$r; break; fi
  [ -z "$THIRD" ] && THIRD=$r
done
echo "repos: flow=$FLOW loom=$LOOM third=$THIRD"
[ -n "$FLOW" ] && [ -n "$LOOM" ] && [ -n "$THIRD" ] || { echo "missing a source checkout"; exit 1; }
sx install -d -o 65532 -g 65532 "$SCR"

clone() { # clone <src> <dst>: shared clone at the source's origin/master, fetched first
  agent "$1" git fetch -q origin master || echo "  fetch in $1 failed: measuring its last fetched master"
  local sha; sha=$(agent "$1" git rev-parse origin/master)
  agent "$SCR" git clone -q --shared --no-checkout "$1" "$2" && agent "$2" git checkout -q --detach "$sha"
  # ship's conform needs origin on GitHub (visibility, image names): the clone's origin is the local checkout
  agent "$2" git remote set-url origin "$(agent "$1" git remote get-url origin)"
  echo "  $(basename "$1") @ ${sha:0:12}"
}

start_run() { # start_run <unit> <dir> <res>: make check as a unit; its exit status and seconds land in <res>
  # shellcheck disable=SC2016 # the unit's sh expands these, not this shell
  sx systemd-run --unit="$1" --uid=65532 --gid=65532 --collect --service-type=exec --quiet \
    -p Restart=no -p MemorySwapMax=0 -p OOMPolicy=continue -p WorkingDirectory="$2" "${LIM[@]}" "${ENV[@]}" \
    -- sh -c 'a=$(date +%s); make check >"$1.log" 2>&1; rc=$?; echo "$rc $(( $(date +%s) - a ))" >"$1.tmp" && mv "$1.tmp" "$1"; exit $rc' sh "$3"
}

watch_units() { # watch_units <name> <unit…>: until every unit's cgroup is gone; per unit peak memory and oom kills
  local name=$1; shift
  local -A peak=() oom=()
  local t=0 left u d m o stopped=0 j=0
  while :; do
    left=0
    for u in "$@"; do
      d="$CG/system.slice/$u.service"
      [ -d "$d" ] || continue
      left=1
      m=$(cat "$d/memory.current" 2>/dev/null || echo 0); [ "$m" -gt "${peak[$u]:-0}" ] && peak[$u]=$m
      o=$(awk '/^oom_kill /{print $2}' "$d/memory.events" 2>/dev/null); [ -n "$o" ] && oom[$u]=$o
    done
    [ "$left" = 0 ] && break
    t=$((t+1))
    if [ "$t" -gt 3600 ] && [ "$stopped" = 0 ]; then
      echo "  hang guard: a run is still going after 60 min, stopping it"; stopped=1
      for u in "$@"; do sx systemctl stop "$u"; done
    fi
    sleep 1
  done
  for u in "$@"; do
    echo "peak=$(( ${peak[$u]:-0} / 1048576 ))MiB oom_kills=${oom[$u]:-0}" >"$RES/$name-$j.unit"; j=$((j+1))
  done
}

psi() { awk -F'total=' '/^some/{print $2}' "$CG/$1.pressure" 2>/dev/null || echo 0; } # 0 when PSI is off
num() { awk "/^$2 /{print \$2}" "$CG/$1"; }

sample() { # sample <file>: the whole sandbox over the run: peak memory, oom kills, cpu use, PSI stall share
  local f=$1 top=0 m oom0 cpu0 cps0 mps0 st0 t0 t base
  base=$(cat "$CG/memory.current")
  oom0=$(num memory.events oom_kill); cpu0=$(num cpu.stat usage_usec)
  cps0=$(psi cpu); mps0=$(psi memory); st0=$(awk '/^cpu /{print $9}' /proc/stat); t0=$(date +%s)
  while [ -f "$RES/running" ]; do
    m=$(cat "$CG/memory.current"); [ "$m" -gt "$top" ] && top=$m
    sleep 1
  done
  t=$(( $(date +%s) - t0 )); [ "$t" -gt 0 ] || t=1
  awk -v pk="$top" -v base="$base" -v oom=$(( $(num memory.events oom_kill) - oom0 )) -v cpu=$(( $(num cpu.stat usage_usec) - cpu0 )) \
    -v cps=$(( $(psi cpu) - cps0 )) -v mps=$(( $(psi memory) - mps0 )) \
    -v st=$(( $(awk '/^cpu /{print $9}' /proc/stat) - st0 )) -v t="$t" 'BEGIN {
      printf "sandbox: peak_mem=%dMiB (+%dMiB over start) oom_kills=%d avg_cores=%.1f cpu_stall=%d%% mem_stall=%d%% host_steal_ticks=%d\n",
        pk/1048576, (pk-base)/1048576, oom, cpu/(t*1e6), cps/(t*1e4), mps/(t*1e4), st }' >"$f"
}

scenario() { # scenario <name> <src…>: clone each, start all make checks at once as units, wait, report
  local name=$1; shift
  echo; echo "== $name"
  local j=0 dirs=() labels=() units=() res=() sp start rc secs
  for s in "$@"; do
    dirs+=("$SCR/$name-$j"); labels+=("$(basename "$s")"); units+=("flow-gate-$name-$j"); res+=("$SCR/$name-$j.res")
    clone "$s" "$SCR/$name-$j"; j=$((j+1))
  done
  touch "$RES/running"
  sample "$RES/$name.sample" & sp=$!
  start=$(date +%s)
  for j in "${!units[@]}"; do
    start_run "${units[$j]}" "${dirs[$j]}" "${res[$j]}" || echo "  ${units[$j]} did not start"
  done
  watch_units "$name" "${units[@]}"
  rm -f "$RES/running"; wait "$sp"
  echo "  wall=$(( $(date +%s) - start ))s"
  for j in "${!units[@]}"; do
    read -r rc secs <<<"$(sx cat "${res[$j]}" 2>/dev/null || echo "? ?")"
    echo "  run $j ${labels[$j]} rc=$rc ${secs}s $(cat "$RES/$name-$j.unit")"
    sx cat "${res[$j]}.log" >"$RES/$name-$j.log" 2>/dev/null
    if [ "$rc" != 0 ]; then
      echo "  --- run $j, lines other than ok/allowed/skip"
      grep -vE '^(ok|allowed|skip) ' "$RES/$name-$j.log" | grep -E 'FAIL|ship:|make:' | tail -8 | sed 's/^/  /'
      # under a minute: setup broke (conform, clone), not a test; a failing test still ran the check's bulk
      case "$secs" in [0-9]|[0-5][0-9]|\?) FAILED=1 ;; esac
    fi
  done
  echo "  $(cat "$RES/$name.sample")"
  sx rm -rf "${dirs[@]}" "${res[@]}"
  for j in "${!res[@]}"; do sx rm -f "${res[$j]}.log"; done
}

FAILED=0
if [ "${1:-}" = n2 ]; then # pairs only, with fresh single-run baselines on the same ship (~20 min)
  echo; echo "== warm-up (new ship build; durations not counted)"
  scenario warm-flow "$FLOW"
  [ "$FAILED" = 0 ] || { echo; echo "the warm-up check broke within a minute: stopping"; exit 1; }
  scenario n1-flow "$FLOW"
  scenario n1-loom "$LOOM"
  scenario n2-flow-loom "$FLOW" "$LOOM"
  scenario n2-flow-flow "$FLOW" "$FLOW"
  echo; echo "== finished $(date -Is)"
  exit 0
fi

echo; echo "== warm-up (caches, node_modules; durations not counted)"
scenario warm-flow "$FLOW"; scenario warm-loom "$LOOM"; scenario warm-third "$THIRD"
[ "$FAILED" = 0 ] || { echo; echo "a warm-up check broke within a minute: no point measuring, stopping"; exit 1; }

scenario n1-flow  "$FLOW"
scenario n1-loom  "$LOOM"
scenario n1-third "$THIRD"
scenario n2-flow-loom  "$FLOW" "$LOOM"
scenario n2-flow-flow  "$FLOW" "$FLOW"
scenario n3-mixed      "$FLOW" "$LOOM" "$THIRD"
scenario n3-flow-flow-flow "$FLOW" "$FLOW" "$FLOW"

echo; echo "== finished $(date -Is)"
