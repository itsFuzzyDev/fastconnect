#!/usr/bin/env bash
# Back up the fastconnect hub state and admin token file into a new private tar archive.
# Requires root on Linux unless FASTCONNECT_ROOT points at a temp root for tests.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage:
  sudo ./scripts/backup-hub.sh OUTPUT.tar

Writes an uncompressed tar archive containing exactly two regular files, hub.json
(from /var/lib/fastconnect/hub/hub.json) and hub.env (from /etc/fastconnect/hub.env).
The archive is created with mode 0600 and never overwrites an existing file or link.
Backups are never deleted automatically, and secret values are never printed.

For tests in a temporary directory only: set FASTCONNECT_ROOT to an absolute temp
directory holding var/lib/fastconnect/hub/hub.json and etc/fastconnect/hub.env.
FASTCONNECT_ROOT is never meant for real backups on a live hub.
EOF
}

die() {
  printf 'backup-hub.sh: %s\n' "$*" >&2
  exit 1
}

if [ $# -eq 1 ]; then
  case "$1" in
    -h|--help) usage; exit 0 ;;
  esac
fi
if [ $# -ne 1 ] || [[ "$1" == -* ]]; then
  usage >&2
  exit 2
fi
OUT=$1

if [ -n "${FASTCONNECT_ROOT:-}" ]; then
  case "$FASTCONNECT_ROOT" in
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
  [ "$(id -u)" -eq 0 ] || die "backup needs root. Run it with sudo, or set FASTCONNECT_ROOT for a temp-root test."
  [ "$(uname -s)" = Linux ] || die "backup needs Linux. Set FASTCONNECT_ROOT only to test in a temp dir."
  STATE_FILE=/var/lib/fastconnect/hub/hub.json
  ENV_FILE=/etc/fastconnect/hub.env
fi

for f in "$STATE_FILE" "$ENV_FILE"; do
  if [ ! -f "$f" ] || [ -L "$f" ] || [ ! -r "$f" ]; then
    die "source $f is missing, unreadable, or not a regular file (symlinks are refused)."
  fi
done

if [ -e "$OUT" ] || [ -L "$OUT" ]; then
  die "output already exists: $OUT. Backups are never overwritten."
fi

out_parent=$(dirname -- "$OUT")
[ -d "$out_parent" ] || die "output directory does not exist: $out_parent"
out_dir=$(cd "$out_parent" && pwd -P) || die "cannot resolve output directory $out_parent"
OUT="$out_dir/$(basename -- "$OUT")"
if [ -e "$OUT" ] || [ -L "$OUT" ]; then
  die "output already exists: $OUT. Backups are never overwritten."
fi

umask 077
WORK=""
cleanup() {
  if [ -n "$WORK" ] && [ -d "$WORK" ]; then
    rm -rf -- "$WORK"
  fi
}
trap cleanup EXIT

WORK=$(mktemp -d "$out_dir/.fastconnect-backup.XXXXXX") || die "could not create a private temp dir in $out_dir"
archive="$WORK/hub-backup.tar"

# Both sources sit in different directories, so place them at the archive root under fixed names.
COPYFILE_DISABLE=1 tar -cf "$archive" -C "$(dirname -- "$STATE_FILE")" hub.json -C "$(dirname -- "$ENV_FILE")" hub.env \
  || die "could not build the backup archive."
chmod 0600 "$archive" || die "could not set mode 0600 on the archive."

# Hard-link into place in the same directory: atomic and fails rather than overwrite.
ln "$archive" "$OUT" 2>/dev/null || die "could not create $OUT. It may already exist."

echo "Wrote hub backup to $OUT (mode 0600). It holds hub.json and hub.env, including the admin token; keep it private."
