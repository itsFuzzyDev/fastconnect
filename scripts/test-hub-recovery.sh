#!/usr/bin/env bash
# Exercise hub backup/restore and installer binary selection in temp dirs.
# Needs no root and never touches real /etc, /var, or systemd.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
BACKUP="$ROOT/scripts/backup-hub.sh"
RESTORE="$ROOT/scripts/restore-hub.sh"
INSTALL="$ROOT/scripts/install.sh"

command -v python3 >/dev/null 2>&1 || { echo "FAIL: python3 is needed to build malformed test archives" >&2; exit 1; }

TMP=$(mktemp -d "${TMPDIR:-/tmp}/fastconnect-recovery-test.XXXXXX")
cleanup() {
  if [ -n "${TMP:-}" ] && [ -d "$TMP" ]; then
    rm -rf -- "$TMP"
  fi
}
trap cleanup EXIT

count=0
ok() {
  count=$((count + 1))
  printf 'ok %d - %s\n' "$count" "$1"
}
die() {
  echo "FAIL: $*" >&2
  exit 1
}

mode_of() {
  local m
  m=$(stat -f '%Lp' "$1" 2>/dev/null) || m=""
  if [[ "$m" =~ ^[0-7]{3}$ ]]; then
    printf '%s\n' "$m"
  else
    stat -c '%a' "$1"
  fi
}

expect_fail() {
  local desc=$1
  shift
  if "$@" >"$TMP/fail.out" 2>"$TMP/fail.err"; then
    die "expected failure, got success: $desc"
  fi
}

no_secret_leaked() {
  local secret=$1
  shift
  if grep -qF -- "$secret" "$@"; then
    die "secret value appeared in script output: $*"
  fi
}

# 1. Syntax check every shell script in the repo.
for s in "$ROOT"/scripts/*.sh; do
  bash -n "$s" || die "bash -n failed on $s"
done
ok "bash -n passes for all scripts"

# 2. Backup happy path: exact contents, mode 0600, no secret printed.
SECRET="test-only-admin-secret-9b31e04c72a84d2f"
SRC="$TMP/src-root"
mkdir -p "$SRC/var/lib/fastconnect/hub" "$SRC/etc/fastconnect"
printf '{"version":1,"admin_token_sha256":"abc123","clients":{"laptop":{"name":"laptop"}}}\n' > "$SRC/var/lib/fastconnect/hub/hub.json"
printf 'FASTCONNECT_HUB_ADMIN_TOKEN=%s\n' "$SECRET" > "$SRC/etc/fastconnect/hub.env"
chmod 0600 "$SRC/var/lib/fastconnect/hub/hub.json"
chmod 0640 "$SRC/etc/fastconnect/hub.env"

ARCHIVE="$TMP/hub-backup.tar"
if ! env FASTCONNECT_ROOT="$SRC" "$BACKUP" "$ARCHIVE" >"$TMP/backup.out" 2>"$TMP/backup.err"; then
  cat "$TMP/backup.out" "$TMP/backup.err" >&2
  die "valid backup failed"
fi
[ -f "$ARCHIVE" ] || die "backup archive was not created"
[ "$(mode_of "$ARCHIVE")" = "600" ] || die "backup archive mode is $(mode_of "$ARCHIVE"), want 600"

members=$(tar -tf "$ARCHIVE" | LC_ALL=C sort)
[ "$members" = "$(printf 'hub.env\nhub.json')" ] || die "archive members were: $members"

mkdir -p "$TMP/inspect"
tar -xf "$ARCHIVE" -C "$TMP/inspect"
cmp -s "$TMP/inspect/hub.json" "$SRC/var/lib/fastconnect/hub/hub.json" || die "archived hub.json differs"
cmp -s "$TMP/inspect/hub.env" "$SRC/etc/fastconnect/hub.env" || die "archived hub.env differs"
no_secret_leaked "$SECRET" "$TMP/backup.out" "$TMP/backup.err"
ok "backup captures exactly hub.json and hub.env at mode 0600 without printing secrets"

# 3. Backup refuses overwrites, symlinks, missing sources, and leaves no partial outputs.
cp "$ARCHIVE" "$TMP/archive-before.tar"
expect_fail "overwrite existing backup" env FASTCONNECT_ROOT="$SRC" "$BACKUP" "$ARCHIVE"
cmp -s "$ARCHIVE" "$TMP/archive-before.tar" || die "refused backup modified existing archive"

ln -s "$TMP/dangling-target" "$TMP/dangling.tar"
expect_fail "dangling symlink output" env FASTCONNECT_ROOT="$SRC" "$BACKUP" "$TMP/dangling.tar"
[ -L "$TMP/dangling.tar" ] && [ ! -e "$TMP/dangling-target" ] || die "dangling symlink was followed or replaced"

mkdir "$TMP/existing-dir.tar"
expect_fail "directory output" env FASTCONNECT_ROOT="$SRC" "$BACKUP" "$TMP/existing-dir.tar"

mkdir -p "$TMP/no-env-root/var/lib/fastconnect/hub"
cp "$SRC/var/lib/fastconnect/hub/hub.json" "$TMP/no-env-root/var/lib/fastconnect/hub/hub.json"
expect_fail "missing hub.env" env FASTCONNECT_ROOT="$TMP/no-env-root" "$BACKUP" "$TMP/partial.tar"
[ ! -e "$TMP/partial.tar" ] || die "failed backup left an output file behind"
no_secret_leaked "$SECRET" "$TMP/fail.out" "$TMP/fail.err"
ok "backup refuses overwrite, symlinks, and missing sources without partial output"

if [ "$(id -u)" -ne 0 ]; then
  expect_fail "non-root without FASTCONNECT_ROOT" env -u FASTCONNECT_ROOT "$BACKUP" "$TMP/real-mode.tar"
  [ ! -e "$TMP/real-mode.tar" ] || die "non-root backup without FASTCONNECT_ROOT created output"
  ok "backup without overrides refuses non-root run"
fi

# 4. Restore good archive into a fresh root without --yes: content and modes.
DST="$TMP/dst-root"
mkdir -p "$DST"
if ! env FASTCONNECT_ROOT="$DST" "$RESTORE" --no-restart "$ARCHIVE" >"$TMP/restore.out" 2>"$TMP/restore.err"; then
  cat "$TMP/restore.out" "$TMP/restore.err" >&2
  die "fresh restore failed"
fi
cmp -s "$DST/var/lib/fastconnect/hub/hub.json" "$SRC/var/lib/fastconnect/hub/hub.json" || die "restored hub.json content differs"
cmp -s "$DST/etc/fastconnect/hub.env" "$SRC/etc/fastconnect/hub.env" || die "restored hub.env content differs"
[ "$(mode_of "$DST/var/lib/fastconnect/hub/hub.json")" = "600" ] || die "restored hub.json mode is not 600"
[ "$(mode_of "$DST/etc/fastconnect/hub.env")" = "640" ] || die "restored hub.env mode is not 640"
[ "$(mode_of "$DST/var/lib/fastconnect/hub")" = "700" ] || die "restored hub state dir mode is not 700"
[ "$(mode_of "$DST/etc/fastconnect")" = "750" ] || die "restored env dir mode is not 750"
leftovers=$(find "$DST" -name '.*.restore.*')
[ -z "$leftovers" ] || die "restore left temp files behind: $leftovers"
no_secret_leaked "$SECRET" "$TMP/restore.out" "$TMP/restore.err"
ok "restore into fresh root writes exact content with modes 0600 and 0640"

# 5. Existing non-empty state needs confirmation; empty state does not.
printf '{"version":1,"note":"CURRENT-NEWER"}\n' > "$DST/var/lib/fastconnect/hub/hub.json"
printf 'FASTCONNECT_HUB_ADMIN_TOKEN=current-token\n' > "$DST/etc/fastconnect/hub.env"
cp "$DST/var/lib/fastconnect/hub/hub.json" "$TMP/current-state-before.json"
cp "$DST/etc/fastconnect/hub.env" "$TMP/current-env-before"

expect_fail "overwrite non-empty state without --yes on non-tty" \
  env FASTCONNECT_ROOT="$DST" "$RESTORE" --no-restart "$ARCHIVE" </dev/null
cmp -s "$DST/var/lib/fastconnect/hub/hub.json" "$TMP/current-state-before.json" || die "non-tty refusal still changed hub.json"
cmp -s "$DST/etc/fastconnect/hub.env" "$TMP/current-env-before" || die "non-tty refusal still changed hub.env"

env FASTCONNECT_ROOT="$DST" "$RESTORE" --no-restart --yes "$ARCHIVE" >"$TMP/yes.out" 2>"$TMP/yes.err" \
  || die "restore with --yes failed"
cmp -s "$DST/var/lib/fastconnect/hub/hub.json" "$SRC/var/lib/fastconnect/hub/hub.json" || die "--yes restore did not replace hub.json"
no_secret_leaked "$SECRET" "$TMP/yes.out" "$TMP/yes.err"

: > "$DST/var/lib/fastconnect/hub/hub.json"
env FASTCONNECT_ROOT="$DST" "$RESTORE" --no-restart "$ARCHIVE" >/dev/null 2>&1 \
  || die "empty hub.json should restore without --yes"
cmp -s "$DST/var/lib/fastconnect/hub/hub.json" "$SRC/var/lib/fastconnect/hub/hub.json" || die "empty state restore content differs"
ok "non-empty state needs --yes (or prompt), empty state restores directly"

# Interactive confirmation over a pty: 'no' aborts untouched, 'yes' replaces.
printf '{"version":1,"note":"KEEP-ME"}\n' > "$DST/var/lib/fastconnect/hub/hub.json"
pty_run() {
  python3 - "$RESTORE" "$ARCHIVE" "$DST" "$1" <<'PY'
import os, pty, select, sys

script, archive, root, answer = sys.argv[1:5]
pid, fd = pty.fork()
if pid == 0:
    env = dict(os.environ, FASTCONNECT_ROOT=root)
    os.execvpe(script, [script, "--no-restart", archive], env)
out = b""
sent = False
while True:
    r, _, _ = select.select([fd], [], [], 15)
    if not r:
        os.kill(pid, 9)
        os.waitpid(pid, 0)
        sys.exit(124)
    try:
        chunk = os.read(fd, 4096)
    except OSError:
        break
    if not chunk:
        break
    out += chunk
    if not sent and b"Type yes" in out:
        os.write(fd, answer.encode() + b"\n")
        sent = True
_, status = os.waitpid(pid, 0)
sys.exit(os.waitstatus_to_exitcode(status))
PY
}
if pty_run no; then die "typing no at confirmation prompt should fail"; fi
grep -q 'KEEP-ME' "$DST/var/lib/fastconnect/hub/hub.json" || die "'no' prompt answer changed state"
pty_run yes || die "typing yes at confirmation prompt should succeed"
cmp -s "$DST/var/lib/fastconnect/hub/hub.json" "$SRC/var/lib/fastconnect/hub/hub.json" || die "'yes' prompt did not restore state"
ok "interactive prompt rejects no and accepts yes before touching files"

# 6. Restore archive validation: malformed archives must fail and leave targets untouched.
BAD="$TMP/bad-archives"
mkdir -p "$BAD"
python3 - "$BAD" <<'PY'
import io, os, sys, tarfile

bad = sys.argv[1]
def make(name, entries):
    with tarfile.open(os.path.join(bad, name), "w", format=tarfile.USTAR_FORMAT) as tf:
        for entry in entries:
            kind = entry.get("type", "file")
            info = tarfile.TarInfo(entry["name"])
            info.mode = 0o644
            if kind == "file":
                data = entry.get("data", '{"version":1}').encode()
                info.size = len(data)
                tf.addfile(info, io.BytesIO(data))
            elif kind == "symlink":
                info.type = tarfile.SYMTYPE
                info.linkname = entry["target"]
                tf.addfile(info)
            elif kind == "dir":
                info.type = tarfile.DIRTYPE
                tf.addfile(info)
            elif kind == "hardlink":
                info.type = tarfile.LNKTYPE
                info.linkname = entry["target"]
                tf.addfile(info)

both = [{"name": "hub.json", "data": '{"version":1,"new":true}\n'}, {"name": "hub.env", "data": "FASTCONNECT_HUB_ADMIN_TOKEN=evil\n"}]
make("missing-env.tar", [both[0]])
make("missing-state.tar", [both[1]])
make("empty-archive.tar", [])
make("extra-entry.tar", both + [{"name": "extra.txt", "data": "x\n"}])
make("subdir-entry.tar", both + [{"name": "nested/", "type": "dir"}])
make("parent-traversal.tar", both + [{"name": "../escape-marker", "data": "bad\n"}])
make("deep-traversal.tar", [{"name": "../../escape-deep-marker", "data": "bad\n"}])
make("absolute-entry.tar", [{"name": "/escape-abs-marker", "data": "bad\n"}])
make("dot-prefix.tar", [{"name": "./hub.json"}, {"name": "hub.env"}])
make("duplicate-name.tar", [both[0], both[0], both[1]])
make("symlink-state.tar", [{"name": "hub.json", "type": "symlink", "target": "/etc/passwd"}, both[1]])
make("dir-as-state.tar", [{"name": "hub.json", "type": "dir"}, both[1]])
make("hardlink-state.tar", [both[1], {"name": "hub.json", "type": "hardlink", "target": "hub.env"}])
with open(os.path.join(bad, "not-a-tar.tar"), "wb") as f:
    f.write(b"this is not a tar file at all\n")
with open(os.path.join(bad, "zero-byte.tar"), "wb") as f:
    pass
PY

GUARD="$TMP/guard-root"
mkdir -p "$GUARD/var/lib/fastconnect/hub" "$GUARD/etc/fastconnect"
printf '{"version":1,"sentinel":"untouched"}\n' > "$GUARD/var/lib/fastconnect/hub/hub.json"
printf 'FASTCONNECT_HUB_ADMIN_TOKEN=sentinel-token\n' > "$GUARD/etc/fastconnect/hub.env"
chmod 0600 "$GUARD/var/lib/fastconnect/hub/hub.json"
chmod 0640 "$GUARD/etc/fastconnect/hub.env"
cp "$GUARD/var/lib/fastconnect/hub/hub.json" "$TMP/sentinel-state"
cp "$GUARD/etc/fastconnect/hub.env" "$TMP/sentinel-env"

for bad in "$BAD"/*.tar; do
  expect_fail "reject $(basename "$bad")" \
    env FASTCONNECT_ROOT="$GUARD" "$RESTORE" --no-restart --yes "$bad" </dev/null
  cmp -s "$GUARD/var/lib/fastconnect/hub/hub.json" "$TMP/sentinel-state" || die "bad archive $(basename "$bad") changed live hub.json"
  no_secret_leaked "sentinel-token" "$TMP/fail.out" "$TMP/fail.err"
  cmp -s "$GUARD/etc/fastconnect/hub.env" "$TMP/sentinel-env" || die "bad archive $(basename "$bad") changed live hub.env"
done
[ "$(mode_of "$GUARD/var/lib/fastconnect/hub/hub.json")" = "600" ] || die "rejected restore changed hub.json mode"
[ "$(mode_of "$GUARD/etc/fastconnect/hub.env")" = "640" ] || die "rejected restore changed hub.env mode"
[ ! -e "$TMP/escape-marker" ] && [ ! -e "$DST/escape-marker" ] || die "traversal file escaped staging"
ok "restore rejects missing, extra, traversal, duplicate, link, dir, and non-tar archives without changes"

# Test-only gate safety.
expect_fail "--no-restart without FASTCONNECT_ROOT" env -u FASTCONNECT_ROOT "$RESTORE" --no-restart --yes "$ARCHIVE"
expect_fail "--no-restart with FASTCONNECT_ROOT=/" env FASTCONNECT_ROOT=/ "$RESTORE" --no-restart --yes "$ARCHIVE"
expect_fail "FASTCONNECT_ROOT without --no-restart" env FASTCONNECT_ROOT="$GUARD" "$RESTORE" --yes "$ARCHIVE"
if [ "$(id -u)" -ne 0 ] || [ "$(uname -s)" != Linux ]; then
  expect_fail "real restore outside root/Linux" env -u FASTCONNECT_ROOT "$RESTORE" --yes "$ARCHIVE"
fi
ok "restore test-only and root/Linux guards refuse unsafe combinations"

# Canonicalized root paths (//, /tmp/.., symlink to /) must also be refused.
if [ ! -e /var/lib/fastconnect ] && [ ! -e /etc/fastconnect ]; then
  ln -s / "$TMP/symlink-to-root"
  for bad_root in "//" "///" "/tmp/.." "$TMP/symlink-to-root"; do
    [ -d "$bad_root" ] || die "test setup expected directory $bad_root"
    expect_fail "backup root alias $bad_root" env FASTCONNECT_ROOT="$bad_root" "$BACKUP" "$TMP/alias-backup.tar"
    grep -q 'must not resolve to /' "$TMP/fail.err" || die "backup refused $bad_root for the wrong reason: $(cat "$TMP/fail.err")"
    [ ! -e "$TMP/alias-backup.tar" ] || die "backup with root alias $bad_root created an output"

    expect_fail "restore root alias $bad_root" env FASTCONNECT_ROOT="$bad_root" "$RESTORE" --no-restart --yes "$ARCHIVE"
    grep -q 'must not resolve to /' "$TMP/fail.err" || die "restore refused $bad_root for the wrong reason: $(cat "$TMP/fail.err")"
    [ ! -e /var/lib/fastconnect ] && [ ! -e /etc/fastconnect ] || die "root alias test touched real /var or /etc"
  done
  ok "backup and restore refuse FASTCONNECT_ROOT aliases resolving to /"
else
  ok "skipped root-alias test because real fastconnect dirs exist on this machine"
fi

# Pre-update backup decoy guard and rollback-help gating (runs real functions from install.sh).
{
  sed -n '/^print_hub_rollback_help() {/,/^}/p' "$INSTALL"
  sed -n '/^die() {/,/^}/p' "$INSTALL"
  sed -n '/^backup_before_hub_update() {/,/^}/p' "$INSTALL"
} > "$TMP/install-funcs.sh"
grep -q 'print_hub_rollback_help()' "$TMP/install-funcs.sh" || die "could not extract print_hub_rollback_help"
grep -q 'die()' "$TMP/install-funcs.sh" || die "could not extract die"
grep -q 'backup_before_hub_update()' "$TMP/install-funcs.sh" || die "could not extract backup_before_hub_update"

SIM_REPO="$TMP/sim-repo"
mkdir -p "$SIM_REPO/scripts"
cat > "$SIM_REPO/scripts/backup-hub.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [ "${SIM_FAIL_BACKUP:-0}" = "1" ]; then
  echo "simulated backup failure" >&2
  exit 1
fi
out=$1
if [ -n "${FASTCONNECT_ROOT:-}" ]; then
  printf 'DECOY\n' > "$SIM_LOG_MODE"
  cat "$FASTCONNECT_ROOT/var/lib/fastconnect/hub/hub.json" > "$out"
else
  printf 'REAL\n' > "$SIM_LOG_MODE"
  cp "$SIM_REAL_HUB_JSON" "$out"
fi
chmod 0600 "$out"
EOF
chmod 0755 "$SIM_REPO/scripts/backup-hub.sh"

DECOY_ROOT="$TMP/decoy-root"
mkdir -p "$DECOY_ROOT/var/lib/fastconnect/hub" "$DECOY_ROOT/etc/fastconnect"
printf 'DECOY-STATE-MARKER\n' > "$DECOY_ROOT/var/lib/fastconnect/hub/hub.json"
printf 'DECOY-TOKEN\n' > "$DECOY_ROOT/etc/fastconnect/hub.env"

SIM_REAL_STATE="$TMP/sim-real-state"
mkdir -p "$SIM_REAL_STATE"
printf 'REAL-STATE-MARKER\n' > "$SIM_REAL_STATE/hub.json"
export SIM_LOG_MODE="$TMP/sim-mode.log" SIM_REAL_HUB_JSON="$SIM_REAL_STATE/hub.json"

run_preupdate_sim() {
  local state_dir=$1 backup_dir=$2 action=$3
  bash -c '
    set -euo pipefail
    . "$1"
    HUB_STATE=$2
    HUB_BACKUP_DIR=$3
    REPO=$4
    BIN=/usr/local/bin/fastconnect
    HUB_HEALTH=http://127.0.0.1:8787/healthz
    PRE_UPDATE_BACKUP=""
    HUB_UPDATE_IN_PROGRESS=0
    chown() { :; }
    case "$5" in
      post_backup_die)
        backup_before_hub_update
        die "simulated health failure"
        ;;
      backup_then_touch)
        backup_before_hub_update
        touch "$SIM_MARKER"
        ;;
      fresh_die)
        backup_before_hub_update
        die "first install service failed"
        ;;
      *) echo "unknown action $5" >&2; exit 99 ;;
    esac
  ' _ "$TMP/install-funcs.sh" "$state_dir" "$backup_dir" "$SIM_REPO" "$action"
}

# Existing state + inherited decoy FASTCONNECT_ROOT: child backup must not see FASTCONNECT_ROOT.
SIM_BACKUP_A="$TMP/sim-backup-a"
if ( export FASTCONNECT_ROOT="$DECOY_ROOT"; run_preupdate_sim "$SIM_REAL_STATE" "$SIM_BACKUP_A" post_backup_die ) \
  >"$TMP/sim-a.out" 2>"$TMP/sim-a.err"; then
  die "simulated failure after pre-update backup should exit nonzero"
fi
[ "$(cat "$SIM_LOG_MODE")" = "REAL" ] || die "pre-update backup passed inherited FASTCONNECT_ROOT to backup script"
a_count=$(find "$SIM_BACKUP_A" -maxdepth 1 -name '*.tar' 2>/dev/null | wc -l | tr -d ' ')
[ "$a_count" = "1" ] || die "expected exactly one pre-update archive in $SIM_BACKUP_A"
A_ARCHIVE=$(find "$SIM_BACKUP_A" -maxdepth 1 -name '*.tar' | head -n 1)
grep -q 'REAL-STATE-MARKER' "$A_ARCHIVE" || die "pre-update archive did not come from real state"
! grep -q 'DECOY' "$A_ARCHIVE" || die "pre-update archive came from decoy FASTCONNECT_ROOT"
! grep -qF 'DECOY-STATE-MARKER' "$TMP/sim-a.out" "$TMP/sim-a.err" || die "decoy content leaked in output"
grep -q 'How to roll back' "$TMP/sim-a.err" || die "post-backup failure lacked rollback help"
grep -qF -- "sudo bash $SIM_REPO/scripts/restore-hub.sh --yes $A_ARCHIVE" "$TMP/sim-a.err" || die "rollback help lacks exact restore command"
grep -qF -- "$A_ARCHIVE" "$TMP/sim-a.err" || die "rollback help did not reference the pre-update archive path"
grep -q 'sudo install -m 0755 -o root -g root /path/to/known-good/fastconnect /usr/local/bin/fastconnect' "$TMP/sim-a.err" \
  || die "rollback help lacks direct binary install command"
grep -q 'sudo systemctl restart fastconnect-hub.service' "$TMP/sim-a.err" || die "rollback help lacks restart option for kept state"
grep -q 'curl -fsS http://127.0.0.1:8787/healthz' "$TMP/sim-a.err" || die "rollback help lacks health check for kept state"
! grep -q 'install\.sh hub\|scripts/install\.sh' "$TMP/sim-a.err" || die "rollback help still suggests rerunning install.sh"
! grep -q 'FASTCONNECT_BIN' "$TMP/sim-a.err" || die "rollback help step 1 still uses FASTCONNECT_BIN installer rerun"

# Existing state + failing pre-update backup: stop before binary replacement and do not print rollback.
SIM_BACKUP_B="$TMP/sim-backup-b"
SIM_MARKER="$TMP/sim-b-binary-replaced"
if ( export SIM_FAIL_BACKUP=1 SIM_MARKER="$SIM_MARKER"; run_preupdate_sim "$SIM_REAL_STATE" "$SIM_BACKUP_B" backup_then_touch ) \
  >"$TMP/sim-b.out" 2>"$TMP/sim-b.err"; then
  die "failing pre-update backup should abort update"
fi
[ ! -e "$SIM_MARKER" ] || die "binary replacement step ran even though pre-update backup failed"
! grep -q 'How to roll back' "$TMP/sim-b.err" || die "failed pre-update backup printed rollback help when nothing was replaced"
grep -q 'pre-update hub backup failed' "$TMP/sim-b.err" || die "failed pre-update backup message missing"
b_archives=$(find "$SIM_BACKUP_B" -name '*.tar' 2>/dev/null || true)
[ -z "$b_archives" ] || die "failed pre-update backup left archive files behind"

# Fresh install without state: never prints rollback help.
SIM_EMPTY_STATE="$TMP/sim-empty-state"
mkdir -p "$SIM_EMPTY_STATE"
if ( run_preupdate_sim "$SIM_EMPTY_STATE" "$TMP/sim-backup-c" fresh_die ) \
  >"$TMP/sim-c.out" 2>"$TMP/sim-c.err"; then
  die "first install simulated failure should exit nonzero"
fi
grep -q 'first install service failed' "$TMP/sim-c.err" || die "first install error message missing"
! grep -q 'How to roll back' "$TMP/sim-c.err" || die "first install failure printed rollback help"
c_archives=$(find "$TMP/sim-backup-c" -name '*.tar' 2>/dev/null || true)
[ -z "$c_archives" ] || die "fresh install created an unexpected pre-update archive"
ok "pre-update backup drops inherited FASTCONNECT_ROOT and only existing-state updates print rollback help"

# Normal restore directory setup sets state parent dir to 0700 fastconnect:fastconnect even under umask 077.
{
  sed -n '/^die() {/,/^}/p' "$RESTORE"
  sed -n '/^prepare_system_dirs() {/,/^}/p' "$RESTORE"
} > "$TMP/restore-dir-funcs.sh"
grep -q 'prepare_system_dirs()' "$TMP/restore-dir-funcs.sh" || die "could not extract prepare_system_dirs"

NORMAL_DIRS_ROOT="$TMP/normal-dirs"
CHOWN_LOG="$TMP/chown.log"
: > "$CHOWN_LOG"
bash -c '
  set -euo pipefail
  umask 077
  . "$1"
  STATE_DIR="$2/var/lib/fastconnect/hub"
  ENV_DIR="$2/etc/fastconnect"
  HUB_USER=fastconnect
  HUB_GROUP=fastconnect
  CHOWN_LOG=$3
  chown() { printf "%s\n" "$*" >> "$CHOWN_LOG"; }
  prepare_system_dirs
' _ "$TMP/restore-dir-funcs.sh" "$NORMAL_DIRS_ROOT" "$CHOWN_LOG"

STATE_PARENT="$NORMAL_DIRS_ROOT/var/lib/fastconnect"
[ "$(mode_of "$STATE_PARENT")" = "700" ] || die "restore left state parent dir mode as $(mode_of "$STATE_PARENT"), want 700"
[ "$(mode_of "$NORMAL_DIRS_ROOT/var/lib/fastconnect/hub")" = "700" ] || die "restore state dir mode is not 700"
[ "$(mode_of "$NORMAL_DIRS_ROOT/etc/fastconnect")" = "750" ] || die "restore env dir mode is not 750"
expected_chowns=$(printf '%s\n' \
  "fastconnect:fastconnect $STATE_PARENT" \
  "fastconnect:fastconnect $NORMAL_DIRS_ROOT/var/lib/fastconnect/hub" \
  "root:fastconnect $NORMAL_DIRS_ROOT/etc/fastconnect")
[ "$(cat "$CHOWN_LOG")" = "$expected_chowns" ] || die "prepare_system_dirs chown calls were: $(cat "$CHOWN_LOG")"
prep_line=$(grep -n '^prepare_system_dirs$' "$RESTORE" | cut -d: -f1)
stop_line=$(grep -n 'systemctl stop "\$SERVICE"' "$RESTORE" | cut -d: -f1)
[ -n "$prep_line" ] && [ -n "$stop_line" ] && [ "$prep_line" -lt "$stop_line" ] || die "prepare_system_dirs must run before systemctl stop"
ok "normal restore directory setup fixes state parent ownership and mode before stopping service"

# 7. Installer dry-run: stale dist is ignored, explicit FASTCONNECT_BIN wins.
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) ARCH="" ;;
esac
FAKE_REPO="$TMP/fake-repo"
mkdir -p "$FAKE_REPO/scripts" "$FAKE_REPO/dist"
cp "$INSTALL" "$FAKE_REPO/scripts/install.sh"
printf '#!/bin/sh\necho STALE-DIST-BINARY\n' > "$FAKE_REPO/dist/fastconnect-$OS-$ARCH"
chmod 0755 "$FAKE_REPO/dist/fastconnect-$OS-$ARCH"

# PATH with go (real environment).
if command -v go >/dev/null 2>&1; then
  env -u FASTCONNECT_BIN "$FAKE_REPO/scripts/install.sh" --dry-run hub >"$TMP/dry-hub.out" 2>"$TMP/dry-hub.err" \
    || die "hub dry-run failed with go present"
  grep -q 'Would build current source' "$TMP/dry-hub.out" || die "hub dry-run does not plan a source build when go exists"
  grep -q 'dist/ is ignored' "$TMP/dry-hub.out" || die "hub dry-run does not state that dist is ignored"
  ! grep -q '^binary: .*dist/fastconnect-' "$TMP/dry-hub.out" || die "hub dry-run selected a dist binary"
  grep -q 'pre-update backup:' "$TMP/dry-hub.out" || die "hub dry-run lacks pre-update backup plan"
  grep -q 'scripts/restore-hub.sh' "$TMP/dry-hub.out" || die "hub dry-run lacks restore hint"
  grep -q 'known-good binary directly' "$TMP/dry-hub.out" || die "hub dry-run lacks direct binary rollback hint"
  grep -q 'on backup failure stop before replacing' "$TMP/dry-hub.out" || die "hub dry-run lacks backup-failure stop rule"

  env -u FASTCONNECT_BIN FASTCONNECT_USER=ubuntu FASTCONNECT_TARGET_HOME=/home/ubuntu \
    "$FAKE_REPO/scripts/install.sh" --dry-run environment 'https://hub.example.com/join#example' \
    >"$TMP/dry-env.out" 2>"$TMP/dry-env.err" || die "environment dry-run failed"
  ! grep -q '^binary: .*dist/fastconnect-' "$TMP/dry-env.out" || die "environment dry-run selected a stale dist binary"
  ok "dry-run ignores stale dist binary and plans source build and recovery steps"
else
  ok "go not on default PATH; skipping go-present dry-run branch (no-go branch covered below)"
fi

# PATH without go (minimal tools only, fake Linux uname to cover the Go download plan branch too).
NO_GO_BIN="$TMP/no-go-bin"
mkdir -p "$NO_GO_BIN"
for tool in env bash tr cat dirname id mktemp rm sleep; do
  for candidate in "/usr/bin/$tool" "/bin/$tool"; do
    if [ -x "$candidate" ]; then ln -s "$candidate" "$NO_GO_BIN/$tool"; break; fi
  done
done
cat > "$NO_GO_BIN/uname" <<'EOF'
#!/bin/sh
case "${1:-}" in
  -m) echo x86_64 ;;
  *) echo Linux ;;
esac
EOF
chmod 0755 "$NO_GO_BIN/uname"

env -u FASTCONNECT_BIN PATH="$NO_GO_BIN" "$FAKE_REPO/scripts/install.sh" --dry-run hub >"$TMP/dry-nogo.out" 2>"$TMP/dry-nogo.err" \
  || { cat "$TMP/dry-nogo.err" >&2; die "no-go dry-run failed"; }
grep -q 'dist/ is ignored' "$TMP/dry-nogo.out" || die "no-go dry-run does not ignore dist/"
grep -q 'Would download Go' "$TMP/dry-nogo.out" || die "no-go Linux dry-run does not plan temp Go download + source build"
! grep -q '^binary: .*dist/fastconnect-' "$TMP/dry-nogo.out" || die "no-go dry-run selected stale dist binary"
ok "no-Go dry-run still ignores stale dist and plans a source build"

# Explicit FASTCONNECT_BIN wins, even without Go in PATH and even when pointing into dist explicitly.
EXPLICIT="$TMP/release-fastconnect"
printf '#!/bin/sh\necho EXPLICIT-BINARY\n' > "$EXPLICIT"
chmod 0755 "$EXPLICIT"
env FASTCONNECT_BIN="$EXPLICIT" PATH="$NO_GO_BIN" "$FAKE_REPO/scripts/install.sh" --dry-run hub \
  >"$TMP/dry-explicit.out" 2>"$TMP/dry-explicit.err" || die "explicit FASTCONNECT_BIN dry-run failed"
grep -q "^binary: $EXPLICIT (from FASTCONNECT_BIN)" "$TMP/dry-explicit.out" || die "explicit FASTCONNECT_BIN was not honored"
! grep -q '^binary: .*dist/fastconnect-' "$TMP/dry-explicit.out" || die "explicit run fell back to dist"

env FASTCONNECT_BIN="$FAKE_REPO/dist/fastconnect-$OS-$ARCH" PATH="$NO_GO_BIN" \
  "$FAKE_REPO/scripts/install.sh" --dry-run hub >"$TMP/dry-expdist.out" 2>&1 \
  || die "explicit FASTCONNECT_BIN pointing at dist failed"
grep -q "^binary: $FAKE_REPO/dist/fastconnect-$OS-$ARCH (from FASTCONNECT_BIN)" "$TMP/dry-expdist.out" \
  || die "explicit FASTCONNECT_BIN into dist not labeled as explicit"

printf 'not executable\n' > "$TMP/not-exec-bin"
chmod 0644 "$TMP/not-exec-bin"
expect_fail "missing FASTCONNECT_BIN" env FASTCONNECT_BIN="$TMP/missing-bin" "$INSTALL" --dry-run hub
expect_fail "non-executable FASTCONNECT_BIN" env FASTCONNECT_BIN="$TMP/not-exec-bin" "$INSTALL" --dry-run hub
ok "explicit FASTCONNECT_BIN is honored and bad paths are rejected"

echo "All $count hub recovery test groups passed."
