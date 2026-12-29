#!/bin/sh
# Hooks for the host's file backup (duply/duplicity; docs/deploy.md, "Backup"). Run as root on the host:
#
#   sh deploy/backup-hook.sh pre        read-only btrfs snapshots of the home and work volumes, for the backup to read
#   sh deploy/backup-hook.sh post       deletes them
#   sh deploy/backup-hook.sh excludes   prints the backup's file selection lines (duply's exclude file)
#
# duply runs it as `duply <profile> pre+bkp_post`, never `backup`: that is pre_bkp_post, which backs up even when pre
# failed, and a backup without the snapshots records every volume file as deleted.
#
# Why snapshots: sessions write the volumes at any time (worktrees, git objects, logs); a backup reading the live
# trees for an hour gets each file at another moment. Why btrfs and not Incus: the restricted project blocks Incus
# snapshots (restricted.snapshots unset, its default is block) so that Flow's certificate cannot make any; root's
# btrfs snapshot leaves that alone. A dir pool has no snapshots: refused, its volumes can only be read live.
# Flow's database is copied by Flow itself (BACKEND_BACKUP_HOURS, ./data/backup/flow.db); the live file is excluded.
#
# Snapshots go to .flow-backup at the pool's root (same filesystem, which a btrfs snapshot needs), always under the
# same names, so an incremental backup sees the same paths each run. pre deletes what a run that never got to post
# left, so a failed backup costs one run's extra space at most. post removes the directory too.
#
# Settings (environment), the same as Flow's and host-setup.sh's: BACKEND_INCUS_POOL, BACKEND_INCUS_PROJECT,
# BACKEND_HOME_VOLUME, BACKEND_WORK_VOLUME; INCUS_DIR (/var/lib/incus); COMPOSE_DIR (Flow's compose directory, by
# default this checkout).
set -eu

SCRIPT=backup-hook
# shellcheck source=deploy/host-lib.sh
. "$(dirname "$0")/host-lib.sh"

HOME_VOLUME="${BACKEND_HOME_VOLUME:-flow-home}"
WORK_VOLUME="${BACKEND_WORK_VOLUME:-flow-work}"
COMPOSE_DIR="${COMPOSE_DIR:-$(cd "$(dirname "$0")/.." && pwd)}"
POOL_DIR="$INCUS_DIR/storage-pools/$POOL"
SNAP_DIR="$POOL_DIR/.flow-backup"
# The database copy older than this (minutes) is reported: Flow down, or BACKEND_BACKUP_HOURS off.
COPY_STALE_MIN="${COPY_STALE_MIN:-1500}"

# Incus keeps a project's custom volume at custom/<project>_<volume> (the project has features.storage.volumes).
volume_path() { printf '%s/custom/%s_%s\n' "$POOL_DIR" "$PROJECT" "$1"; }

is_subvolume() { btrfs subvolume show "$1" >/dev/null 2>&1; }

remove_snapshots() {
	for v in "$HOME_VOLUME" "$WORK_VOLUME"; do
		s="$SNAP_DIR/$v"
		[ -e "$s" ] || continue
		is_subvolume "$s" || die "$s is no btrfs subvolume: not one of this script's snapshots, left alone"
		log "deleting snapshot $s"
		btrfs subvolume delete "$s" >/dev/null
	done
	[ ! -d "$SNAP_DIR" ] || rmdir "$SNAP_DIR"
}

preconditions() {
	[ "$(id -u)" = 0 ] || die "run as root"
	command -v btrfs >/dev/null 2>&1 || die "btrfs not found (btrfs-progs)"
	[ -d "$POOL_DIR" ] || die "$POOL_DIR does not exist: BACKEND_INCUS_POOL ($POOL) or INCUS_DIR differ from Flow's"
}

pre() {
	preconditions
	for v in "$HOME_VOLUME" "$WORK_VOLUME"; do
		p="$(volume_path "$v")"
		is_subvolume "$p" || die "$p is no btrfs subvolume: the pool is not btrfs (no snapshots on a dir pool), or" \
			"BACKEND_INCUS_POOL, _PROJECT, _HOME_VOLUME, _WORK_VOLUME differ from Flow's"
	done
	# Another run's backup may be reading the snapshots this one is about to replace. Bracketed: the pattern must not
	# match this script's own command line.
	if pgrep -f '[b]in/duplicity' >/dev/null 2>&1; then
		die "a duplicity run is under way: it may be reading $SNAP_DIR"
	fi
	db="$COMPOSE_DIR/data/backup/flow.db"
	if [ ! -f "$db" ]; then
		warn "no database copy at $db: Flow has not made one (BACKEND_BACKUP_HOURS=0, or COMPOSE_DIR is wrong)"
	elif [ -n "$(find "$db" -mmin +"$COPY_STALE_MIN")" ]; then
		warn "database copy $db is older than $COPY_STALE_MIN minutes: Flow down, or BACKEND_BACKUP_HOURS too long"
	fi
	remove_snapshots
	install -d -m 0700 "$SNAP_DIR"
	for v in "$HOME_VOLUME" "$WORK_VOLUME"; do
		log "snapshot of $v at $SNAP_DIR/$v"
		btrfs subvolume snapshot -r "$(volume_path "$v")" "$SNAP_DIR/$v" >/dev/null
	done
}

post() {
	preconditions
	remove_snapshots
}

# excludes prints duplicity's selection lines; the first matching line decides, so they go first in the file. Live
# volumes and the live database out, the snapshots (without what is rebuilt anyway: build caches, dependencies,
# gate output) and the database copy in. The pool's own path when it is a filesystem of the owner's (POOL_PATH)
# is the same data a second time.
excludes() {
	preconditions
	# Without the pool's source a btrfs pool's own mount (POOL_PATH) would stay in: the live volumes and the sandbox's
	# root filesystem, read a second time.
	src="$(incus storage get "$POOL" source </dev/null)" || die "incus storage get $POOL source failed"
	printf -- '- %s\n' "$SNAP_DIR/$HOME_VOLUME/cache"
	# What a reinstall or the next build makes again, and almost all of the volumes' size (measured 2026-12-19: work
	# volume 9.4 GB, of it 5.2 GB node_modules and 3.6 GB ship's gate output, go.out of 139 MB per worktree; uv's
	# Pythons). Git objects stay: unpushed branches exist only there.
	printf -- '- %s\n' "$SNAP_DIR/$HOME_VOLUME/data/uv/python"
	for d in node_modules .venv __pycache__ .git/ship '.git/worktrees/*/ship'; do
		printf -- '- %s\n' "$SNAP_DIR/**/$d"
	done
	printf -- '+ %s\n' "$SNAP_DIR"
	printf -- '- %s\n' "$POOL_DIR"
	[ -z "$src" ] || [ "$src" = "$POOL_DIR" ] || printf -- '- %s\n' "${src%/}"
	for f in flow.db flow.db-wal flow.db-shm; do
		printf -- '- %s\n' "$COMPOSE_DIR/data/$f"
	done
	# The copy Flow is writing right now: half a database.
	printf -- '- %s\n' "$COMPOSE_DIR/data/backup/flow.db.tmp"
	# The copies from before a migration: for going back on this host, each a whole database.
	printf -- '- %s\n' "$COMPOSE_DIR/data/backup/flow.pre-*"
	printf -- '+ %s\n' "$COMPOSE_DIR/data/backup"
	printf -- '+ %s\n' "$COMPOSE_DIR/.env"
}

case "${1:-}" in
pre) pre ;;
post) post ;;
excludes) excludes ;;
*)
	printf 'usage: %s pre|post|excludes\n' "$0" >&2
	exit 2
	;;
esac
