#!/usr/bin/env bash
# Install the fastconnect hub or environment service on Linux with systemd.
set -euo pipefail

BIN=/usr/local/bin/fastconnect
UNIT_DIR=/etc/systemd/system

HUB_USER=fastconnect
HUB_GROUP=fastconnect
HUB_HOME=/var/lib/fastconnect
HUB_STATE=/var/lib/fastconnect/hub
HUB_ENV_DIR=/etc/fastconnect
HUB_ENV_FILE=/etc/fastconnect/hub.env
HUB_UNIT=/etc/systemd/system/fastconnect-hub.service
HUB_HEALTH=http://127.0.0.1:8787/healthz
HUB_BACKUP_DIR=/var/backups/fastconnect

PRE_UPDATE_BACKUP=""
HUB_UPDATE_IN_PROGRESS=0

ENV_UNIT=/etc/systemd/system/fastconnect-environment.service
GO_VERSION=1.26.2

usage() {
  cat <<'EOF'
Usage:
  sudo ./scripts/install.sh hub
  sudo ./scripts/install.sh environment [INVITE] [--allow-ports 22,3000]
  ./scripts/install.sh --dry-run hub
  ./scripts/install.sh --dry-run environment [INVITE] [--allow-ports 22,3000]

Modes:
  hub          install and start the fastconnect hub on Linux with systemd
  environment  install and start the fastconnect environment agent

Options:
  --dry-run                 print the plan and unit files without changing this machine
  --allow-ports LIST        environment only: allow only these loopback ports, such as 22,3000
  -h, --help                show this help

The environment mode uses FASTCONNECT_USER or SUDO_USER as the target user.
Set FASTCONNECT_TARGET_HOME to override that user's home directory.
Set FASTCONNECT_BIN to install a specific executable fastconnect binary, such as a
verified release build. Without FASTCONNECT_BIN, the installer builds the current
checkout and ignores dist/ so stale build outputs are never installed.

When hub state already exists, a hub install or update saves hub.json and hub.env to
/var/backups/fastconnect (mode 0600 in a 0700 directory) before replacing the binary.
If that backup fails, the installer stops before replacing the binary. Backups are
never deleted or overwritten, and old binary copies are not kept. If an update then
fails, the installer prints rollback steps that copy a known-good binary directly to
/usr/local/bin/fastconnect and then either restore the pre-update state with
scripts/restore-hub.sh or restart and health-check the kept state. A first install
with no prior state prints its failure error without rollback steps.
EOF
}

print_hub_rollback_help() {
  echo "How to roll back the hub (without rerunning the installer):" >&2
  echo "  1. Copy a known-good binary directly to $BIN:" >&2
  echo "     sudo install -m 0755 -o root -g root /path/to/known-good/fastconnect $BIN" >&2
  echo "  2. Restore the pre-update state (this also restarts the service and checks health):" >&2
  echo "     sudo bash $REPO/scripts/restore-hub.sh --yes $PRE_UPDATE_BACKUP" >&2
  echo "  Or, to keep current hub state after step 1, restart and check health instead of step 2:" >&2
  echo "     sudo systemctl restart fastconnect-hub.service" >&2
  echo "     curl -fsS $HUB_HEALTH" >&2
  echo "  State versions are not migrated automatically. Use a binary that accepts the restored state version." >&2
}

die() {
  printf 'install.sh: %s\n' "$*" >&2
  if [ "$HUB_UPDATE_IN_PROGRESS" -eq 1 ]; then
    print_hub_rollback_help >&2
  fi
  exit 1
}

# Parse arguments. Bad flags and extra arguments print usage and fail.
DRY_RUN=0
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    --) shift; break ;;
    -*) usage >&2; exit 2 ;;
    *) break ;;
  esac
done
if [ $# -lt 1 ]; then
  usage >&2
  exit 2
fi
MODE=$1
shift
INVITE=""
ALLOW_PORTS=""
ALLOW_PORTS_SET=0
case "$MODE" in
  hub)
    if [ $# -ne 0 ]; then
      echo "install.sh: hub takes no other arguments" >&2
      usage >&2
      exit 2
    fi
    ;;
  environment)
    while [ $# -gt 0 ]; do
      case "$1" in
        --allow-ports)
          if [ $# -lt 2 ]; then
            echo "install.sh: --allow-ports needs a list" >&2
            usage >&2
            exit 2
          fi
          ALLOW_PORTS=$2
          ALLOW_PORTS_SET=1
          shift 2
          ;;
        --allow-ports=*)
          ALLOW_PORTS=${1#*=}
          ALLOW_PORTS_SET=1
          shift
          ;;
        -*) echo "install.sh: unknown option $1" >&2; usage >&2; exit 2 ;;
        *)
          if [ -n "$INVITE" ]; then
            echo "install.sh: environment takes at most one invite" >&2
            usage >&2
            exit 2
          fi
          INVITE=$1
          shift
          ;;
      esac
    done
    if [ "$ALLOW_PORTS_SET" -eq 1 ]; then
      if [[ ! "$ALLOW_PORTS" =~ ^[0-9]+(,[0-9]+)*$ ]]; then
        die "--allow-ports needs comma-separated ports from 1 to 65535"
      fi
      IFS=, read -ra _allow_ports <<< "$ALLOW_PORTS"
      for _port in "${_allow_ports[@]}"; do
        if [[ ! "$_port" =~ ^0*([1-9][0-9]{0,4})$ ]] || [ "${BASH_REMATCH[1]}" -gt 65535 ]; then
          die "--allow-ports needs comma-separated ports from 1 to 65535"
        fi
      done
    fi
    ;;
  *)
    echo "install.sh: unknown mode $MODE" >&2
    usage >&2
    exit 2
    ;;
esac

if [ "$DRY_RUN" -eq 0 ]; then
  [ "$(id -u)" -eq 0 ] || die "a real install needs root. Run it with sudo, or use --dry-run to preview."
  [ "$(uname -s)" = Linux ] || die "a real install needs Linux with systemd. Use --dry-run to preview on this machine."
  command -v systemctl >/dev/null 2>&1 || die "systemctl was not found. A real install needs Linux with systemd."
fi

REPO="$(cd "$(dirname "$0")/.." && pwd)"
OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) ARCH="" ;;
esac

TMP=""
cleanup() {
  if [ -n "$TMP" ] && [ -d "$TMP" ]; then
    rm -rf -- "$TMP"
  fi
}
trap cleanup EXIT

SRC=""
BINARY_NOTE=""

# Pick the binary to install: explicit FASTCONNECT_BIN, or a fresh build from this checkout.
# dist/ is gitignored and can be stale after git pull, so it is never picked up automatically.
resolve_binary() {
  if [ -n "${FASTCONNECT_BIN:-}" ]; then
    if [ ! -f "$FASTCONNECT_BIN" ] || [ ! -x "$FASTCONNECT_BIN" ]; then
      die "FASTCONNECT_BIN is set to '$FASTCONNECT_BIN', which is not an executable file."
    fi
    SRC=$FASTCONNECT_BIN
    BINARY_NOTE="from FASTCONNECT_BIN"
    return 0
  fi
  if [ "$DRY_RUN" -eq 1 ]; then
    if command -v go >/dev/null 2>&1; then
      BINARY_NOTE="Would build current source from $REPO into a temp dir with: CGO_ENABLED=0 go build -trimpath -o <tmp>/fastconnect ./cmd/fastconnect (dist/ is ignored)"
    elif [ "$OS" = linux ] && { [ "$ARCH" = amd64 ] || [ "$ARCH" = arm64 ]; }; then
      BINARY_NOTE="no Go found; dist/ is ignored. Would download Go $GO_VERSION into a temp dir from https://go.dev/dl/go$GO_VERSION.linux-$ARCH.tar.gz, then build current source from $REPO with CGO_ENABLED=0 go build -trimpath -o <tmp>/fastconnect ./cmd/fastconnect"
    else
      BINARY_NOTE="no Go found; dist/ is ignored. Would need Go to build current source from $REPO (or set FASTCONNECT_BIN)"
    fi
    return 0
  fi
  build_binary
}

# Build from the checkout in a temp dir. Download Go into that dir only when needed.
build_binary() {
  local go_bin url archive hint
  hint="Install Go, or set FASTCONNECT_BIN to an executable fastconnect binary (dist/ is not used automatically)."
  if command -v go >/dev/null 2>&1; then
    go_bin="$(command -v go)"
  else
    [ "$OS" = linux ] || die "Go was not found. $hint"
    case "$ARCH" in
      amd64|arm64) ;;
      *) die "Go was not found, and there is no Go $GO_VERSION download for machine type $(uname -m). $hint" ;;
    esac
    command -v tar >/dev/null 2>&1 || die "Go was not found, and tar is needed to unpack Go $GO_VERSION. $hint"
    if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
      die "Go was not found, and curl or wget is needed to download Go $GO_VERSION. $hint"
    fi
    TMP="$(mktemp -d "${TMPDIR:-/tmp}/fastconnect-install.XXXXXX")" || die "could not create a temp dir."
    url="https://go.dev/dl/go$GO_VERSION.linux-$ARCH.tar.gz"
    archive="$TMP/go$GO_VERSION.linux-$ARCH.tar.gz"
    echo "Go was not found. Downloading Go $GO_VERSION into a temp dir."
    if command -v curl >/dev/null 2>&1; then
      curl -fsSL --retry 2 -o "$archive" "$url" || die "could not download $url. $hint"
    else
      wget -q -O "$archive" "$url" || die "could not download $url. $hint"
    fi
    tar -C "$TMP" -xzf "$archive" || die "could not unpack Go $GO_VERSION. $hint"
    go_bin="$TMP/go/bin/go"
    [ -x "$go_bin" ] || die "the Go $GO_VERSION archive did not contain go/bin/go. $hint"
  fi
  if [ -z "$TMP" ]; then
    TMP="$(mktemp -d "${TMPDIR:-/tmp}/fastconnect-install.XXXXXX")" || die "could not create a temp dir."
  fi
  echo "Building fastconnect from source."
  if ! ( cd "$REPO" && CGO_ENABLED=0 "$go_bin" build -trimpath -o "$TMP/fastconnect" ./cmd/fastconnect ); then
    die "go build failed."
  fi
  SRC="$TMP/fastconnect"
  BINARY_NOTE="built from source"
}

print_binary_plan() {
  if [ -n "$SRC" ]; then
    printf 'binary: %s (%s)\n' "$SRC" "$BINARY_NOTE"
    if [ -e "$BIN" ] && [ "$SRC" -ef "$BIN" ]; then
      printf 'binary destination: %s is already this file, so the copy is skipped\n' "$BIN"
    else
      printf 'binary destination: %s (owner root:root, mode 0755)\n' "$BIN"
    fi
  else
    printf 'binary: %s\n' "$BINARY_NOTE"
    printf 'binary destination: %s (owner root:root, mode 0755)\n' "$BIN"
  fi
}

install_binary() {
  if [ "$SRC" -ef "$BIN" ]; then
    echo "Binary is already at $BIN."
    return 0
  fi
  mkdir -p "$(dirname "$BIN")" || die "could not create $(dirname "$BIN")."
  install -m 0755 -o root -g root "$SRC" "$BIN" || die "could not install the binary to $BIN."
}

render_hub_unit() {
  cat <<'EOF'
[Unit]
Description=fastconnect hub
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
User=fastconnect
Group=fastconnect
EnvironmentFile=/etc/fastconnect/hub.env
ExecStart=/usr/local/bin/fastconnect hub --listen 127.0.0.1:8787 --state /var/lib/fastconnect/hub
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/fastconnect

[Install]
WantedBy=multi-user.target
EOF
}

render_environment_unit() {
  local exec_start="$BIN environment --state $ENV_STATE"
  if [ -n "$ALLOW_PORTS" ]; then
    exec_start="$exec_start --allow-ports $ALLOW_PORTS"
  fi
  cat <<EOF
[Unit]
Description=fastconnect environment
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
User=$TARGET_USER
Environment=HOME=$TARGET_HOME
ExecStart=$exec_start
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=full

[Install]
WantedBy=multi-user.target
EOF
}

wait_active() {
  local unit=$1 i
  for i in 1 2 3 4 5 6 7 8 9 10; do
    sleep 0.5
    if systemctl is-active --quiet "$unit"; then
      return 0
    fi
  done
  return 1
}

show_journal() {
  if command -v journalctl >/dev/null 2>&1; then
    journalctl -u "$1" -n 20 --no-pager >&2 || true
  else
    echo "journalctl is not available for $1." >&2
  fi
}

service_failed() {
  show_journal "$2"
  die "$3"
}

dry_run_hub() {
  echo "Dry run: no changes will be made."
  print_binary_plan
  echo "user: make sure system user $HUB_USER exists. If missing, run: useradd --system --home-dir $HUB_HOME --create-home --shell /usr/sbin/nologin $HUB_USER"
  echo "directory: $HUB_HOME (owner $HUB_USER:$HUB_GROUP, mode 0700)"
  echo "directory: $HUB_STATE (owner $HUB_USER:$HUB_GROUP, mode 0700)"
  echo "directory: $HUB_ENV_DIR (owner root:$HUB_GROUP, mode 0750)"
  if [ -f "$HUB_ENV_FILE" ]; then
    echo "token: $HUB_ENV_FILE already exists. Keep it and do not show the token again."
  else
    echo "token: generate 64 hex chars from /dev/urandom and write FASTCONNECT_HUB_ADMIN_TOKEN to $HUB_ENV_FILE (owner root:$HUB_GROUP, mode 0640). Show it once on this first install."
    echo "       A dry run does not generate or show a token."
  fi
  echo "unit: $HUB_UNIT (owner root:root, mode 0644)"
  echo "----- begin $HUB_UNIT -----"
  render_hub_unit
  echo "----- end $HUB_UNIT -----"
  echo "systemctl daemon-reload"
  echo "systemctl enable fastconnect-hub.service"
  echo "systemctl restart fastconnect-hub.service"
  echo "systemctl is-active --quiet fastconnect-hub.service, retried briefly until active"
  echo "if curl is installed: curl -fsS $HUB_HEALTH, retried briefly"
  echo "pre-update backup: if $HUB_STATE/hub.json exists, save hub.json and $HUB_ENV_FILE via scripts/backup-hub.sh to $HUB_BACKUP_DIR (dir mode 0700, archive mode 0600) before replacing $BIN; on backup failure stop before replacing $BIN"
  echo "on failure: journalctl -u fastconnect-hub -n 20 --no-pager; when a pre-update backup succeeded for existing state, print rollback steps to install a known-good binary directly ($BIN) plus scripts/restore-hub.sh or restart and health-check"
}

backup_before_hub_update() {
  [ -f "$HUB_STATE/hub.json" ] || return 0
  [ -f "$REPO/scripts/backup-hub.sh" ] || die "scripts/backup-hub.sh was not found in $REPO. Nothing was replaced."
  mkdir -p "$HUB_BACKUP_DIR" || die "could not create backup directory $HUB_BACKUP_DIR. Nothing was replaced."
  chmod 0700 "$HUB_BACKUP_DIR" && chown root:root "$HUB_BACKUP_DIR" || die "could not set root-private permissions on $HUB_BACKUP_DIR. Nothing was replaced."
  local dest
  dest="$HUB_BACKUP_DIR/hub-pre-update-$(date -u +%Y%m%dT%H%M%SZ)-$$.tar"
  env -u FASTCONNECT_ROOT bash "$REPO/scripts/backup-hub.sh" "$dest" || die "pre-update hub backup failed. The binary and live state were not replaced."
  PRE_UPDATE_BACKUP=$dest
  HUB_UPDATE_IN_PROGRESS=1
  echo "Saved pre-update hub backup to $PRE_UPDATE_BACKUP (mode 0600)."
}

run_hub() {
  local fresh_token="" token
  backup_before_hub_update
  install_binary

  if ! id -u "$HUB_USER" >/dev/null 2>&1; then
    useradd --system --home-dir "$HUB_HOME" --create-home --shell /usr/sbin/nologin "$HUB_USER" || die "could not create system user $HUB_USER."
  fi
  if ! getent group "$HUB_GROUP" >/dev/null 2>&1; then
    groupadd --system "$HUB_GROUP" || die "could not create group $HUB_GROUP."
  fi

  install -d -m 0700 -o "$HUB_USER" -g "$HUB_GROUP" "$HUB_HOME" || die "could not set up $HUB_HOME."
  install -d -m 0700 -o "$HUB_USER" -g "$HUB_GROUP" "$HUB_STATE" || die "could not set up $HUB_STATE."
  install -d -m 0750 -o root -g "$HUB_GROUP" "$HUB_ENV_DIR" || die "could not set up $HUB_ENV_DIR."

  if [ -f "$HUB_ENV_FILE" ]; then
    chown root:"$HUB_GROUP" "$HUB_ENV_FILE" || die "could not set the owner of $HUB_ENV_FILE."
    chmod 0640 "$HUB_ENV_FILE" || die "could not set the mode of $HUB_ENV_FILE."
  else
    token="$(od -v -An -N32 -tx1 /dev/urandom | tr -d ' \n')" || die "could not read /dev/urandom."
    if ! [[ "$token" =~ ^[0-9a-f]{64}$ ]]; then
      die "could not generate a 64 hex char admin token from /dev/urandom."
    fi
    ( umask 077; printf 'FASTCONNECT_HUB_ADMIN_TOKEN=%s\n' "$token" > "$HUB_ENV_FILE" ) || die "could not write $HUB_ENV_FILE."
    chown root:"$HUB_GROUP" "$HUB_ENV_FILE" || die "could not set the owner of $HUB_ENV_FILE."
    chmod 0640 "$HUB_ENV_FILE" || die "could not set the mode of $HUB_ENV_FILE."
    fresh_token=$token
  fi

  if [ -n "$fresh_token" ]; then
    echo "Admin token, shown once and stored in $HUB_ENV_FILE:"
    printf '%s\n' "$fresh_token"
  else
    echo "Admin token is kept in $HUB_ENV_FILE. It is not shown again."
  fi

  render_hub_unit > "$HUB_UNIT" || die "could not write $HUB_UNIT."
  chmod 0644 "$HUB_UNIT" || die "could not set the mode of $HUB_UNIT."

  systemctl daemon-reload || die "systemctl daemon-reload failed."
  systemctl enable fastconnect-hub.service >/dev/null || die "could not enable fastconnect-hub.service."
  systemctl restart fastconnect-hub.service || service_failed fastconnect-hub.service fastconnect-hub "fastconnect-hub.service failed to restart. Recent logs follow."
  if ! wait_active fastconnect-hub.service; then
    service_failed fastconnect-hub.service fastconnect-hub "fastconnect-hub.service is not active. Recent logs follow."
  fi

  if command -v curl >/dev/null 2>&1; then
    local healthy=0 i
    for i in 1 2 3 4 5 6 7 8 9 10; do
      if curl -fs --max-time 1 -o /dev/null "$HUB_HEALTH" 2>/dev/null; then
        healthy=1
        break
      fi
      sleep 0.5
    done
    if [ "$healthy" -ne 1 ]; then
      service_failed fastconnect-hub.service fastconnect-hub "fastconnect-hub.service is active, but $HUB_HEALTH did not answer. Recent logs follow."
    fi
  fi

  echo "fastconnect-hub.service is enabled and running on 127.0.0.1:8787."
  echo "Next: put a TLS proxy such as Caddy in front of it. See setup.md."
}

dry_run_environment() {
  echo "Dry run: no changes will be made."
  echo "target user: $TARGET_USER"
  echo "target home: $TARGET_HOME"
  print_binary_plan
  if [ "$NEED_ENROLL" -eq 0 ]; then
    echo "enrollment: already enrolled at $ENV_CONFIG. Keep the saved config and identity. No invite is needed or used."
  else
    echo "enrollment: no config at $ENV_CONFIG. Would enroll as $TARGET_USER, save config.json, and stop before the reconnect loop:"
    echo "  runuser -u $TARGET_USER -- env HOME=$TARGET_HOME $BIN environment <invite> --state $ENV_STATE --enroll-only"
    echo "  The invite is not printed. State lives in $ENV_STATE."
  fi
  echo "unit: $ENV_UNIT (owner root:root, mode 0644)"
  echo "----- begin $ENV_UNIT -----"
  render_environment_unit
  echo "----- end $ENV_UNIT -----"
  echo "systemctl daemon-reload"
  echo "systemctl enable fastconnect-environment.service"
  echo "systemctl restart fastconnect-environment.service"
  echo "systemctl is-active --quiet fastconnect-environment.service, retried briefly until active"
  echo "on failure: journalctl -u fastconnect-environment -n 20 --no-pager"
}

run_environment() {
  install_binary

  if [ "$NEED_ENROLL" -eq 0 ]; then
    echo "Already enrolled in $ENV_STATE. The saved config and identity are kept."
    if [ -n "$INVITE" ]; then
      echo "The supplied invite was not used."
    fi
  else
    if ! runuser -u "$TARGET_USER" -- env HOME="$TARGET_HOME" "$BIN" environment "$INVITE" --state "$ENV_STATE" --enroll-only; then
      echo "Enrollment failed. $ENV_UNIT was not written or started." >&2
      exit 1
    fi
    if [ ! -f "$ENV_CONFIG" ]; then
      die "enrollment did not save $ENV_CONFIG. $ENV_UNIT was not written or started."
    fi
  fi

  render_environment_unit > "$ENV_UNIT" || die "could not write $ENV_UNIT."
  chmod 0644 "$ENV_UNIT" || die "could not set the mode of $ENV_UNIT."

  systemctl daemon-reload || die "systemctl daemon-reload failed."
  systemctl enable fastconnect-environment.service >/dev/null || die "could not enable fastconnect-environment.service."
  systemctl restart fastconnect-environment.service || service_failed fastconnect-environment.service fastconnect-environment "fastconnect-environment.service failed to restart. Recent logs follow."
  if ! wait_active fastconnect-environment.service; then
    service_failed fastconnect-environment.service fastconnect-environment "fastconnect-environment.service is not active. Recent logs follow."
  fi

  echo "fastconnect-environment.service is enabled and running as $TARGET_USER."
  echo "It dials out to the hub and needs no inbound ports."
  echo "Logs: journalctl -u fastconnect-environment -f"
}

# Resolve the target user and home for environment mode before any system change.
resolve_environment_target() {
  TARGET_USER=""
  if [ -n "${FASTCONNECT_USER:-}" ]; then
    TARGET_USER=$FASTCONNECT_USER
  elif [ -n "${SUDO_USER:-}" ] && [ "$SUDO_USER" != root ]; then
    TARGET_USER=$SUDO_USER
  elif [ "$(id -u)" -ne 0 ]; then
    TARGET_USER="$(id -un)"
  fi
  if [ -z "$TARGET_USER" ] || [ "$TARGET_USER" = root ]; then
    die "refusing to install the environment service as root. Run with sudo from your normal user, or set FASTCONNECT_USER to that user."
  fi

  TARGET_HOME="${FASTCONNECT_TARGET_HOME:-}"
  if [ -z "$TARGET_HOME" ]; then
    if command -v getent >/dev/null 2>&1; then
      TARGET_HOME="$(getent passwd "$TARGET_USER" | cut -d: -f6 || true)"
    elif [ "$(id -u)" -ne 0 ] && [ "$TARGET_USER" = "$(id -un)" ]; then
      TARGET_HOME="${HOME:-}"
    fi
  fi
  if [ -z "$TARGET_HOME" ]; then
    die "cannot find the home directory for user $TARGET_USER. Set FASTCONNECT_TARGET_HOME."
  fi
  if [ "$DRY_RUN" -eq 0 ] && [ ! -d "$TARGET_HOME" ]; then
    die "home directory $TARGET_HOME for user $TARGET_USER does not exist."
  fi

  ENV_STATE="$TARGET_HOME/.config/fastconnect/environment"
  ENV_CONFIG="$ENV_STATE/config.json"
  NEED_ENROLL=0
  if [ ! -f "$ENV_CONFIG" ]; then
    if [ -z "$INVITE" ]; then
      die "no saved enrollment at $ENV_CONFIG. Pass your environment invite: sudo ./scripts/install.sh environment '<invite>'"
    fi
    NEED_ENROLL=1
    if [ "$DRY_RUN" -eq 0 ] && ! command -v runuser >/dev/null 2>&1; then
      die "runuser was not found. It is needed to enroll as $TARGET_USER."
    fi
  fi
}

if [ "$MODE" = hub ]; then
  resolve_binary
  if [ "$DRY_RUN" -eq 1 ]; then
    dry_run_hub
  else
    run_hub
  fi
else
  resolve_environment_target
  resolve_binary
  if [ "$DRY_RUN" -eq 1 ]; then
    dry_run_environment
  else
    run_environment
  fi
fi
