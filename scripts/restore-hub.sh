#!/usr/bin/env bash
# Restore fastconnect hub state and admin token file from a backup tar archive.
# Normal mode requires root on Linux with systemd. --no-restart is for temp-root tests only.
set -euo pipefail

HUB_USER=fastconnect
HUB_GROUP=fastconnect
SERVICE=fastconnect-hub.service
HEALTH=http://127.0.0.1:8787/healthz

usage() {
  cat <<'EOF'
Usage:
  sudo ./scripts/restore-hub.sh [--yes] BACKUP.tar
  ./scripts/restore-hub.sh --no-restart --yes BACKUP.tar   (temp-root tests only, needs FASTCONNECT_ROOT)

Validates that BACKUP.tar is a tar archive holding exactly two regular files named
hub.json and hub.env, with no other entries, links, or path traversal. It refuses to
replace an existing non-empty hub.json unless you confirm at a terminal or pass --yes.
In normal mode it requires root on Linux with systemd: it stops fastconnect-hub.service
before replacing files, installs hub.json (0600 fastconnect:fastconnect) and hub.env
(0640 root:fastconnect), then restarts the service and checks /healthz when curl exists.
It also sets /var/lib/fastconnect and the state dir to 0700 fastconnect:fastconnect, and
/etc/fastconnect to 0750 root:fastconnect.

Options:
  --yes         skip the confirmation prompt when non-empty hub state already exists
  --no-restart  test-only mode: requires FASTCONNECT_ROOT (an absolute temp dir, not /),
                writes and chmods files there without chown, systemd, or health checks
  -h, --help    show this help
EOF
}

die() {
  printf 'restore-hub.sh: %s\n' "$*" >&2
  exit 1
}

ASSUME_YES=0
NO_RESTART=0
ARCHIVE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --yes) ASSUME_YES=1; shift ;;
    --no-restart) NO_RESTART=1; shift ;;
    -h|--help) usage; exit 0 ;;
    --) shift; while [ $# -gt 0 ]; do
          [ -z "$ARCHIVE" ] || die "expected one backup archive argument"
          ARCHIVE=$1; shift
        done ;;
    -*) die "unknown option $1" ;;
    *) [ -z "$ARCHIVE" ] || die "expected one backup archive argument"
       ARCHIVE=$1; shift ;;
  esac
done
if [ -z "$ARCHIVE" ]; then
  usage >&2
  exit 2
fi

FASTCONNECT_ROOT="${FASTCONNECT_ROOT:-}"
if [ "$NO_RESTART" -eq 1 ]; then
  case "$FASTCONNECT_ROOT" in
    "") die "--no-restart is a test-only mode and requires FASTCONNECT_ROOT to point at a temp dir." ;;
    /*) [ "$FASTCONNECT_ROOT" != "/" ] || die "FASTCONNECT_ROOT must not be /." ;;
    *) die "FASTCONNECT_ROOT must be an absolute path." ;;
  esac
  [ -d "$FASTCONNECT_ROOT" ] || die "FASTCONNECT_ROOT directory does not exist: $FASTCONNECT_ROOT"
  FASTCONNECT_ROOT=$(cd "$FASTCONNECT_ROOT" && pwd -P) || die "could not resolve FASTCONNECT_ROOT"
  while [ "${FASTCONNECT_ROOT#//}" != "$FASTCONNECT_ROOT" ]; do FASTCONNECT_ROOT=${FASTCONNECT_ROOT#/}; done
  [ -n "$FASTCONNECT_ROOT" ] && [ "$FASTCONNECT_ROOT" != "/" ] || die "FASTCONNECT_ROOT must not resolve to /."
  STATE_FILE="$FASTCONNECT_ROOT/var/lib/fastconnect/hub/hub.json"
  ENV_FILE="$FASTCONNECT_ROOT/etc/fastconnect/hub.env"
else
  [ -z "$FASTCONNECT_ROOT" ] || die "FASTCONNECT_ROOT is only allowed with --no-restart. Unset it to restore a real hub."
  [ "$(id -u)" -eq 0 ] || die "restore needs root. Run it with sudo."
  [ "$(uname -s)" = Linux ] || die "restore needs Linux with systemd."
  command -v systemctl >/dev/null 2>&1 || die "systemctl was not found. Restore needs Linux with systemd."
  STATE_FILE=/var/lib/fastconnect/hub/hub.json
  ENV_FILE=/etc/fastconnect/hub.env
fi

STATE_DIR=$(dirname -- "$STATE_FILE")
ENV_DIR=$(dirname -- "$ENV_FILE")

umask 077
WORK=""
TMP_STATE=""
TMP_ENV=""
SERVICE_STOPPED=0
cleanup() {
  local rc=$?
  [ -z "$TMP_STATE" ] || rm -f -- "$TMP_STATE"
  [ -z "$TMP_ENV" ] || rm -f -- "$TMP_ENV"
  if [ -n "$WORK" ] && [ -d "$WORK" ]; then
    rm -rf -- "$WORK"
  fi
  if [ "$rc" -ne 0 ] && [ "$SERVICE_STOPPED" -eq 1 ]; then
    echo "restore-hub.sh: $SERVICE is stopped because restore did not finish. Check $STATE_FILE and $ENV_DIR, then restart it." >&2
  fi
}
trap cleanup EXIT

WORK=$(mktemp -d "${TMPDIR:-/tmp}/fastconnect-hub-restore.XXXXXX") || die "could not create a private temp dir"
STAGE="$WORK/stage"
mkdir -m 0700 "$STAGE" || die "could not create staging directory"

validate_archive() {
  local archive=$1 listing line seen_state=0 seen_env=0 count=0 found expected
  if [ ! -f "$archive" ] || [ ! -r "$archive" ] || [ ! -s "$archive" ]; then
    die "backup archive is missing, unreadable, empty, or not a regular file: $archive"
  fi
  listing=$(COPYFILE_DISABLE=1 tar -tf "$archive" 2>/dev/null) || die "backup is not a readable tar archive: $archive"
  while IFS= read -r line; do
    count=$((count + 1))
    case "$line" in
      hub.json)
        [ "$seen_state" -eq 0 ] || die "backup lists hub.json more than once."
        seen_state=1
        ;;
      hub.env)
        [ "$seen_env" -eq 0 ] || die "backup lists hub.env more than once."
        seen_env=1
        ;;
      *) die "backup has an unexpected entry; only hub.json and hub.env are allowed." ;;
    esac
  done <<< "$listing"
  if [ "$count" -ne 2 ] || [ "$seen_state" -ne 1 ] || [ "$seen_env" -ne 1 ]; then
    die "backup must contain exactly hub.json and hub.env."
  fi

  COPYFILE_DISABLE=1 tar --no-same-owner --no-same-permissions -xf "$archive" -C "$STAGE" \
    || die "could not extract backup into a private staging directory."

  found=$(find "$STAGE" -mindepth 1 | LC_ALL=C sort)
  expected=$(printf '%s\n%s\n' "$STAGE/hub.env" "$STAGE/hub.json" | LC_ALL=C sort)
  [ "$found" = "$expected" ] || die "extracted files do not match exactly hub.json and hub.env."
  [ -f "$STAGE/hub.json" ] && [ ! -L "$STAGE/hub.json" ] || die "hub.json in backup is not a regular file."
  [ -f "$STAGE/hub.env" ] && [ ! -L "$STAGE/hub.env" ] || die "hub.env in backup is not a regular file."
  [ -z "$(find "$STAGE" -mindepth 1 ! -links 1)" ] || die "backup entries must have no hard links."
}

# Validate and confirm before stopping the service or touching any live file.
validate_archive "$ARCHIVE"

if [ -s "$STATE_FILE" ] && [ "$ASSUME_YES" -eq 0 ]; then
  if [ -t 0 ]; then
    printf 'Existing hub state at %s is not empty. Replace it with the backup? Type yes to confirm: ' "$STATE_FILE"
    answer=""
    IFS= read -r answer || answer=""
    [ "$answer" = "yes" ] || die "restore cancelled; nothing was changed."
  else
    die "existing hub state at $STATE_FILE is not empty. Rerun with --yes to replace it (run backup-hub.sh first if unsure)."
  fi
fi

write_targets() {
  TMP_STATE=$(mktemp "$STATE_DIR/.hub.json.restore.XXXXXX") || die "could not create temp state file"
  TMP_ENV=$(mktemp "$ENV_DIR/.hub.env.restore.XXXXXX") || die "could not create temp env file"
  cp "$STAGE/hub.json" "$TMP_STATE" && chmod 0600 "$TMP_STATE" || die "could not stage hub.json"
  cp "$STAGE/hub.env" "$TMP_ENV" && chmod 0640 "$TMP_ENV" || die "could not stage hub.env"
  if [ "$NO_RESTART" -eq 0 ]; then
    chown "$HUB_USER:$HUB_GROUP" "$TMP_STATE" || die "could not set hub.json owner"
    chown "root:$HUB_GROUP" "$TMP_ENV" || die "could not set hub.env owner"
  fi
  mv -f "$TMP_STATE" "$STATE_FILE" || die "could not replace $STATE_FILE"
  TMP_STATE=""
  mv -f "$TMP_ENV" "$ENV_FILE" || die "could not replace $ENV_FILE"
  TMP_ENV=""
}

restore_failed() {
  if command -v journalctl >/dev/null 2>&1; then
    journalctl -u "$SERVICE" -n 20 --no-pager >&2 || true
  fi
  die "$1 Files were restored to $STATE_DIR and $ENV_DIR, but the service did not become healthy. A state version mismatch is likely because state versions are never migrated automatically. Copy a binary that matches the state version directly (sudo install -m 0755 -o root -g root /path/to/fastconnect /usr/local/bin/fastconnect) and run systemctl restart $SERVICE, or restore a matching backup."
}

prepare_system_dirs() {
  local state_parent
  state_parent=$(dirname -- "$STATE_DIR")
  mkdir -p "$state_parent" "$STATE_DIR" "$ENV_DIR" || die "could not create $state_parent, $STATE_DIR, or $ENV_DIR"
  chmod 0700 "$state_parent" && chown "$HUB_USER:$HUB_GROUP" "$state_parent" || die "could not set $state_parent permissions"
  chmod 0700 "$STATE_DIR" && chown "$HUB_USER:$HUB_GROUP" "$STATE_DIR" || die "could not set $STATE_DIR permissions"
  chmod 0750 "$ENV_DIR" && chown root:"$HUB_GROUP" "$ENV_DIR" || die "could not set $ENV_DIR permissions"
}

if [ "$NO_RESTART" -eq 1 ]; then
  mkdir -p "$STATE_DIR" "$ENV_DIR" || die "could not create target directories"
  chmod 0700 "$STATE_DIR" || die "could not set state directory mode"
  chmod 0750 "$ENV_DIR" || die "could not set env directory mode"
  write_targets
  echo "Restored hub.json (mode 0600) and hub.env (mode 0640) under $FASTCONNECT_ROOT without restarting any service (--no-restart test mode)."
  exit 0
fi

prepare_system_dirs

systemctl stop "$SERVICE" || die "could not stop $SERVICE. State files were not replaced."
SERVICE_STOPPED=1
write_targets
SERVICE_STOPPED=0

systemctl restart "$SERVICE" || restore_failed "$SERVICE failed to restart after restore."
active=0
for _ in 1 2 3 4 5 6 7 8 9 10; do
  sleep 0.5
  if systemctl is-active --quiet "$SERVICE"; then
    active=1
    break
  fi
done
[ "$active" -eq 1 ] || restore_failed "$SERVICE is not active after restore."

if command -v curl >/dev/null 2>&1; then
  healthy=0
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    if curl -fs --max-time 1 -o /dev/null "$HEALTH" 2>/dev/null; then
      healthy=1
      break
    fi
    sleep 0.5
  done
  [ "$healthy" -eq 1 ] || restore_failed "$SERVICE is active, but $HEALTH did not answer."
else
  echo "curl is not installed; checked systemctl active state only, not $HEALTH."
fi

echo "Restored hub.json (0600 $HUB_USER:$HUB_GROUP) and hub.env (0640 root:$HUB_GROUP), and $SERVICE is running."
