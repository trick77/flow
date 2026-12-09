#!/bin/bash
# Pressure sampler: what the Flow sandbox and each of its units go through while agents work, for an admission
# rule by pressure (cpu.pressure avg10, memory headroom) instead of fixed check slots. Only reads cgroup files,
# never loads the sandbox. Run by the owner by hand, as root on the host:  bash pressure-sample.sh [days]
# It starts itself as the unit flow-pressure-sample (default 7 days, then stops) and returns at once.
# Stop: systemctl stop flow-pressure-sample. Data: /root/flow-pressure.tsv, appended; a restart keeps it. Session
# logs (tool calls with their times): /root/flow-pressure-logs/<session>/events.jsonl.
# Start notes (PSI check, host vs sandbox view): journalctl -u flow-pressure-sample. A unit that ends between two
# samples loses its last <=5 s.
# Every 5 s one "sandbox" line, plus one line per Flow unit that used CPU since the last sample:
#   time  name  cores  mem_mib  cpu_some10  cpu_full10  mem_some10  mem_full10  io_full10  procs
# cores: CPU used over the last interval. *10: the cgroup's PSI avg10 in % (what a check waits on CPU, memory,
# disk). procs: the unit's busiest program names with their process count (go:12,node:3), to tell checks from
# idle agents. Unit names (flow-session-<id>, flow-opencode, flow-job-<id>) map to sessions via Flow's API.
set -u

if [ -z "${INVOCATION_ID:-}" ]; then
  [ "$(id -u)" = 0 ] || { echo "run as root"; exit 1; }
  if systemctl is-active -q flow-pressure-sample; then echo "flow-pressure-sample is already running"; exit 1; fi
  days=${1:-7}
  systemd-run --unit flow-pressure-sample --collect --quiet -p Restart=no -p Nice=10 \
    -p RuntimeMaxSec=$((days * 86400)) bash "$(readlink -f "$0")" || exit 1
  echo "started for $days days. state: systemctl status flow-pressure-sample  data: /root/flow-pressure.tsv"
  exit 0
fi

P=flow
OUT=/root/flow-pressure.tsv
S=$(incus list --project "$P" -f csv -c n | head -1)
[ -n "$S" ] || { echo "no sandbox instance in project $P"; exit 1; }
CG=""
for d in /sys/fs/cgroup/lxc.payload.*"$S"; do [ -d "$d" ] && { CG=$d; break; }; done
[ -n "$CG" ] || { echo "no cgroup for $S"; exit 1; }
[ -f "$CG/cpu.pressure" ] || echo "no PSI in $CG (kernel without psi=1?): pressure columns stay -"
[ -s "$OUT" ] || printf 'time\tname\tcores\tmem_mib\tcpu_some10\tcpu_full10\tmem_some10\tmem_full10\tio_full10\tprocs\n' >"$OUT"
echo "sampling $CG every 5 s into $OUT"
# Does flowd, inside the sandbox, read the same pressure as the host? An admission rule in flowd depends on it.
echo "host sees:    $(head -1 "$CG/cpu.pressure" 2>/dev/null)"
echo "sandbox sees: $(incus exec "$S" --project "$P" -- head -1 /sys/fs/cgroup/cpu.pressure </dev/null 2>&1)"

avg10() { # avg10 <file> <some|full>: the line's avg10, - when absent
  local kind rest a
  while read -r kind rest; do
    [ "$kind" = "$2" ] || continue
    a=${rest#avg10=}; echo "${a%% *}"; return
  done <"$1" 2>/dev/null
  echo -
}
usage() { # usage <cgroup dir>: cpu usage_usec
  local k v
  while read -r k v; do [ "$k" = usage_usec ] && { echo "$v"; return; }; done <"$1/cpu.stat" 2>/dev/null
  echo 0
}
procs() { # procs <cgroup dir>: program names in the cgroup tree, by count, top 4
  local f p c
  for f in "$1"/cgroup.procs "$1"/*/cgroup.procs "$1"/*/*/cgroup.procs; do
    [ -f "$f" ] || continue
    while read -r p; do read -r c <"/proc/$p/comm" 2>/dev/null && echo "$c"; done <"$f"
  done | sort | uniq -c | sort -rn | head -4 | awk '{printf "%s%s:%d", (NR>1?",":""), $2, $1}'
}
line() { # line <name> <dir> <cores>
  local m; m=$(cat "$2/memory.current" 2>/dev/null || echo 0)
  printf '%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n' "$NOW" "$1" "$3" $((m / 1048576)) \
    "$(avg10 "$2/cpu.pressure" some)" "$(avg10 "$2/cpu.pressure" full)" \
    "$(avg10 "$2/memory.pressure" some)" "$(avg10 "$2/memory.pressure" full)" \
    "$(avg10 "$2/io.pressure" full)" "${4:-}" >>"$OUT"
}

# Session logs, to tell which tool call a sample belongs to: Flow drops an archived session's log soon after the
# archive (sessions.logDue), so every 10 min the sandbox's logs are copied out; a dropped one keeps its last copy.
LOGS=/root/flow-pressure-logs
copy_logs() {
  mkdir -p "$LOGS"
  incus exec "$S" --project "$P" -- sh -c 'cd /srv/flow-work/sessions && tar -cf - */events.jsonl 2>/dev/null' \
    </dev/null | tar -C "$LOGS" -xf - 2>/dev/null
}
copy_logs

declare -A last=()
T=5
i=0
prev=$(date +%s%N)
while :; do
  sleep "$T"
  i=$((i + 1)); [ $((i % 120)) = 0 ] && copy_logs
  now=$(date +%s%N); dt=$(( (now - prev) / 1000 )); prev=$now   # microseconds
  NOW=$(date -Is)
  for d in "$CG" "$CG"/system.slice/flow-*.service; do
    [ -d "$d" ] || continue
    u=$(usage "$d"); n=${d##*/}; [ "$d" = "$CG" ] && n=sandbox
    if [ -n "${last[$d]:-}" ] && [ "$u" -ge "${last[$d]}" ]; then
      c=$(( (u - last[$d]) * 100 / dt ))   # hundredths of a core
      cores=$((c / 100)).$(printf '%02d' $((c % 100)))
      if [ "$n" = sandbox ]; then line sandbox "$d" "$cores"
      elif [ "$c" -ge 10 ]; then line "${n%.service}" "$d" "$cores" "$(procs "$d")"
      fi
    fi
    last[$d]=$u
  done
  for d in "${!last[@]}"; do [ -d "$d" ] || unset 'last[$d]'; done
done
