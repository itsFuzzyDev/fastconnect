#!/usr/bin/env bash
# End-to-end check of the real fastconnect binary. Everything runs on 127.0.0.1
# with scratch state; set FASTCONNECT_E2E_DIR to choose where run dirs are created.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BASE="${FASTCONNECT_E2E_DIR:-${TMPDIR:-/tmp}/fastconnect-e2e}"
mkdir -p "$BASE"
WORK="$(mktemp -d "$BASE/run.XXXXXX")"
BIN="$WORK/fastconnect"
ADMIN="e2e-admin-token-0123456789abcdef"
PIDS=()
PASS_COUNT=0

cleanup() {
  status=$?
  trap - EXIT INT TERM
  exec 2>/dev/null
  local pid
  if [ "${#PIDS[@]}" -gt 0 ]; then
    for pid in "${PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
    sleep 0.1
    for pid in "${PIDS[@]}"; do kill -9 "$pid" 2>/dev/null || true; done
  fi
  wait 2>/dev/null || true
  exit "$status"
}
trap cleanup EXIT INT TERM

pass() { PASS_COUNT=$((PASS_COUNT + 1)); echo "PASS: $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}
perm() { stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1"; }
fragment_of() { local u="$1"; printf '%s' "${u#*#}"; }
decode_code() {
  python3 - "$1" <<'PY'
import base64, json, sys
s = sys.argv[1]
s += "=" * (-len(s) % 4)
print(json.loads(base64.urlsafe_b64decode(s.encode()))["code"])
PY
}

echo "work dir: $WORK"

# GNU stat prints filesystem data for -f before it fails. The probe must not mix that into its result.
mkdir -p "$WORK/fakebin"
cat > "$WORK/fakebin/stat" <<'SH'
#!/usr/bin/env bash
if [ "$1" = "-c" ]; then printf '640\n'; exit 0; fi
printf '  File: "overlay"\n'
exit 1
SH
chmod +x "$WORK/fakebin/stat"
FAKE_PERM="$(export PATH="$WORK/fakebin:$PATH"; perm "$BIN")"
[ "$FAKE_PERM" = "640" ] || fail "permissions probe returned mixed output: $FAKE_PERM"
pass "permissions probe uses the GNU stat form first and ignores filesystem data it would print for -f"

# Build the real binary into scratch.
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$BIN" ./cmd/fastconnect) || fail "go build"
[ -x "$BIN" ] || fail "binary was not built"
pass "built cmd/fastconnect into scratch"

# Fresh target file on the environment side, served by a real loopback HTTP server.
mkdir -p "$WORK/www" "$WORK/hub"
MARKER="fastconnect-e2e-$(python3 -c 'import secrets; print(secrets.token_hex(16))')"
printf 'unique payload marker: %s\n' "$MARKER" > "$WORK/www/index.txt"
python3 - "$WORK/www/big.bin" <<'PY'
import sys
block = bytes(range(256)) * 256
with open(sys.argv[1], "wb") as f:
    for _ in range(128):
        f.write(block)
PY

HUB_PORT="$(free_port)"
HUB="http://127.0.0.1:$HUB_PORT"
wait_health() {
  local i=0
  while [ "$i" -lt 100 ]; do
    if [ "$(curl -fsS --max-time 1 "$HUB/healthz" 2>/dev/null || true)" = "ok" ]; then return 0; fi
    i=$((i + 1))
    sleep 0.1
  done
  return 1
}

FASTCONNECT_HUB_ADMIN_TOKEN="$ADMIN" "$BIN" hub --listen "127.0.0.1:$HUB_PORT" --state "$WORK/hub" >"$WORK/hub1.out" 2>"$WORK/hub1.log" &
HUB_PID=$!
PIDS+=("$HUB_PID")
wait_health || { cat "$WORK/hub1.log" >&2; fail "hub did not become healthy"; }
[ ! -s "$WORK/hub1.out" ] || fail "hub printed a generated admin token when the environment supplied one"
pass "hub started on loopback plain HTTP, read its admin token from the environment, and /healthz answered ok"

# Admin: add-environment, invite shape, one-time code lives in the fragment.
if ! ADD_ENVIRONMENT_OUT="$("$BIN" add-environment dev --hub "$HUB" --admin "$ADMIN" 2>"$WORK/addenvironment.err")"; then
  cat "$WORK/addenvironment.err" >&2
  fail "add-environment dev failed"
fi
ENVIRONMENT_INVITE="$(printf '%s\n' "$ADD_ENVIRONMENT_OUT" | awk '/^invite: /{print $2; exit}')"
[ -n "$ENVIRONMENT_INVITE" ] || fail "add-environment printed no invite URL"
[ "${ENVIRONMENT_INVITE%%#*}" = "$HUB/join" ] || fail "invite prefix is not the hub origin plus /join"
ENVIRONMENT_CODE="$(decode_code "$(fragment_of "$ENVIRONMENT_INVITE")")"
printf '%s\n' "$ADD_ENVIRONMENT_OUT" | grep -Fq "fastconnect environment '$ENVIRONMENT_INVITE'" || fail "add-environment did not print the paste command"
if printf '%s\n' "$ADD_ENVIRONMENT_OUT" | grep -Fq "$ADMIN"; then fail "add-environment printed the admin token"; fi
if [ -e "$WORK/hub/hub.json" ] && grep -Fq "$ENVIRONMENT_CODE" "$WORK/hub/hub.json"; then fail "raw invite code reached hub.json"; fi
pass "add-environment printed a one-time invite URL with the code only in the fragment and the exact environment command"

if "$BIN" add-environment remote --hub http://hub.example.com --admin "$ADMIN" >"$WORK/plainhttp.out" 2>"$WORK/plainhttp.err"; then fail "add-environment accepted a plain http hub URL outside loopback"; fi
grep -Fq 'plain http hub URL is allowed only for a loopback host' "$WORK/plainhttp.err" || { cat "$WORK/plainhttp.err" >&2; fail "plain http refusal did not explain the loopback limit"; }
pass "add-environment refused a plain http hub URL outside loopback"

# Environment enrolls and runs in the foreground.
"$BIN" environment "$ENVIRONMENT_INVITE" --state "$WORK/environment" >"$WORK/environment1.out" 2>"$WORK/environment1.log" &
ENVIRONMENT_PID=$!
PIDS+=("$ENVIRONMENT_PID")
wait_file() {
  local f="$1" i=0
  while [ "$i" -lt 100 ]; do
    [ -f "$f" ] && return 0
    i=$((i + 1))
    sleep 0.1
  done
  return 1
}
wait_file "$WORK/environment/config.json" || { cat "$WORK/environment1.log" >&2; fail "environment did not enroll"; }
wait_listen() {
  local f="$1" port="$2" i=0
  while [ "$i" -lt 100 ]; do
    if grep -Fq "listen: 127.0.0.1:$port" "$f" 2>/dev/null; then return 0; fi
    i=$((i + 1))
    sleep 0.1
  done
  return 1
}

# Admin: add-client using FASTCONNECT_ADMIN_TOKEN from the environment, then login.
if ! ADD_CLIENT_OUT="$(FASTCONNECT_ADMIN_TOKEN="$ADMIN" "$BIN" add-client me --hub "$HUB" 2>"$WORK/addclient.err")"; then
  cat "$WORK/addclient.err" >&2
  fail "add-client me failed"
fi
CLIENT_INVITE="$(printf '%s\n' "$ADD_CLIENT_OUT" | awk '/^invite: /{print $2; exit}')"
[ -n "$CLIENT_INVITE" ] || fail "add-client printed no invite URL"
CLIENT_CODE="$(decode_code "$(fragment_of "$CLIENT_INVITE")")"
printf '%s\n' "$ADD_CLIENT_OUT" | grep -Fq "fastconnect login '$CLIENT_INVITE'" || fail "add-client did not print the paste command"
if ! "$BIN" login "$CLIENT_INVITE" --state "$WORK/client" >"$WORK/login.out" 2>"$WORK/login.err"; then
  cat "$WORK/login.err" >&2
  fail "login failed"
fi
pass "environment enrolled and client logged in with one-time invites"
DEVICE_FP="$(sed -n 's/^device fingerprint: //p' "$WORK/login.out")"
[[ "$DEVICE_FP" =~ ^[0-9a-f]{64}$ ]] || { cat "$WORK/login.out" >&2; fail "login did not print the full device fingerprint"; }
FINGERPRINT_AGAIN="$("$BIN" fingerprint --state "$WORK/client")" || fail "fingerprint command failed on a logged-in client"
[ "$FINGERPRINT_AGAIN" = "$DEVICE_FP" ] || fail "fingerprint command did not print the same full fingerprint as login"
pass "login printed the full device fingerprint and the fingerprint command printed it again"

# A saved config with a remote plain http hub is refused before any request.
cp -R "$WORK/client" "$WORK/plainclient"
python3 - "$WORK/plainclient/config.json" <<'PY'
import json, sys
p = sys.argv[1]
d = json.load(open(p))
d["hub"] = "http://hub.example.com:8787"
json.dump(d, open(p, "w"))
PY
if "$BIN" environments --state "$WORK/plainclient" >"$WORK/plainclient.out" 2>"$WORK/plainclient.err"; then fail "saved plain http remote hub URL was accepted"; fi
grep -Fq 'plain http hub URL is allowed only for a loopback host' "$WORK/plainclient.err" || { cat "$WORK/plainclient.err" >&2; fail "saved plain http refusal did not explain the loopback limit"; }
if grep -Fq "$CLIENT_INVITE" "$WORK/plainclient.err"; then fail "saved config error printed the invite URL"; fi
if grep -Fq "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["token"])' "$WORK/client/config.json")" "$WORK/plainclient.err"; then fail "saved config error printed the device token"; fi
pass "a saved config with a plain http hub outside loopback was refused on load"

for f in "$WORK/hub/hub.json" "$WORK/environment/config.json" "$WORK/environment/identity.pem" "$WORK/client/config.json" "$WORK/client/identity.pem"; do
  [ "$(perm "$f")" = "600" ] || fail "$f is mode $(perm "$f"), want 600"
done
pass "hub state, environment config, client config and both private identities are stored 0600"

wait_environments() {
  local want="$1" i=0
  while [ "$i" -lt 150 ]; do
    ENVIRONMENTS_NOW="$("$BIN" environments --state "$WORK/client" 2>/dev/null || true)"
    if printf '%s\n' "$ENVIRONMENTS_NOW" | awk -v want="$want" '$1=="dev" && $2==want && $3 ~ /^[0-9a-f]{16}$/ {ok=1} END{exit !ok}'; then return 0; fi
    i=$((i + 1))
    sleep 0.1
  done
  return 1
}
wait_environments online || { echo "$ENVIRONMENTS_NOW" >&2; cat "$WORK/environment1.log" "$WORK/hub1.log" >&2; fail "environments never showed dev online"; }
ENVIRONMENTS_OUT="$ENVIRONMENTS_NOW"
pass "environments shows dev online with a 16-character lowercase hex fingerprint prefix"

# Real loopback HTTP target on the environment side.
REMOTE_PORT="$(free_port)"
python3 -m http.server "$REMOTE_PORT" --bind 127.0.0.1 --directory "$WORK/www" >"$WORK/http.log" 2>&1 &
HTTP_PID=$!
PIDS+=("$HTTP_PID")
TARGET_OK=0
for _ in $(seq 1 50); do
  if curl -fsS --max-time 1 "http://127.0.0.1:$REMOTE_PORT/index.txt" -o "$WORK/target-check.txt" 2>/dev/null && cmp -s "$WORK/www/index.txt" "$WORK/target-check.txt"; then
    TARGET_OK=1
    break
  fi
  sleep 0.1
done
[ "$TARGET_OK" = 1 ] || { cat "$WORK/http.log" >&2; fail "target HTTP server did not start"; }

# An environment allows no clients until a fingerprint is added locally.
if "$BIN" environment clients --state "$WORK/environment" | grep -Fq "$DEVICE_FP"; then fail "environment allowlist was not empty at start"; fi
DENIED_LOCAL="$(free_port)"
"$BIN" forward dev "$DENIED_LOCAL:$REMOTE_PORT" --state "$WORK/client" >"$WORK/forward-denied.out" 2>"$WORK/forward-denied.log" &
DENIED_PID=$!
PIDS+=("$DENIED_PID")
wait_listen "$WORK/forward-denied.out" "$DENIED_LOCAL" || { cat "$WORK/forward-denied.log" >&2; fail "denied-test forward did not start"; }
if curl -fsS --max-time 10 "http://127.0.0.1:$DENIED_LOCAL/denied-probe-unlisted" -o "$WORK/denied.out" 2>"$WORK/denied-curl.err"; then fail "an unlisted device reached the environment target"; fi
DENIED_LOG_OK=0
for _ in $(seq 1 100); do
  if grep -Fq "access denied for this device" "$WORK/forward-denied.log" && grep -Fq "$DEVICE_FP" "$WORK/forward-denied.log"; then DENIED_LOG_OK=1; break; fi
  sleep 0.1
done
[ "$DENIED_LOG_OK" = 1 ] || { cat "$WORK/forward-denied.log" >&2; fail "client did not show a clear access denied error with its fingerprint"; }
if grep -Fq "denied-probe-unlisted" "$WORK/http.log"; then fail "environment dialed the target for an unlisted device"; fi
[ ! -f "$WORK/client/pins.json" ] || fail "a denied session created pins.json"

# Both sides print the same six-digit pairing code, and it matches an independent hash.
PAIR_CODE=""
for _ in $(seq 1 100); do
  DENIED_LINE="$(grep -F "access denied for this device" "$WORK/forward-denied.log" | head -n 1 || true)"
  if [[ "$DENIED_LINE" =~ Pairing\ code\ ([0-9]{6}) ]]; then PAIR_CODE="${BASH_REMATCH[1]}"; break; fi
  sleep 0.1
done
[[ "$PAIR_CODE" =~ ^[0-9]{6}$ ]] || { cat "$WORK/forward-denied.log" >&2; fail "client refusal did not print a six-digit pairing code"; }
grep -Fq "fastconnect environment allow --code $PAIR_CODE" "$WORK/forward-denied.log" || fail "client refusal did not print the exact --code command"
ENV_CODE_OK=0
for _ in $(seq 1 100); do
  if grep -Fq "refused client fingerprint $DEVICE_FP" "$WORK/environment1.log" && grep -Fq "pairing code $PAIR_CODE" "$WORK/environment1.log"; then ENV_CODE_OK=1; break; fi
  sleep 0.1
done
[ "$ENV_CODE_OK" = 1 ] || { cat "$WORK/environment1.log" >&2; fail "environment did not log the refused fingerprint with matching pairing code $PAIR_CODE"; }
EXPECTED_PAIR_CODE="$(python3 - "$WORK/environment/identity.pem" "$DEVICE_FP" <<'PY'
import hashlib, pathlib, re, ssl, sys
pem = pathlib.Path(sys.argv[1]).read_text()
blocks = re.findall(r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----", pem, re.S)
if len(blocks) != 1:
    raise SystemExit("expected one certificate in identity.pem")
env_raw = hashlib.sha256(ssl.PEM_cert_to_DER_cert(blocks[0])).digest()
dev_raw = bytes.fromhex(sys.argv[2])
h = hashlib.sha256(b"fastconnect-pairing-code-v1\x00" + env_raw + dev_raw).digest()
print(f"{int.from_bytes(h[:8], 'big') % 1000000:06d}")
PY
)" || fail "could not derive expected pairing code independently"
[ "$PAIR_CODE" = "$EXPECTED_PAIR_CODE" ] || fail "pairing code $PAIR_CODE differs from independent SHA-256 derivation $EXPECTED_PAIR_CODE"
[ -f "$WORK/environment/pending-clients.json" ] || fail "refusal did not create pending-clients.json"
[ "$(perm "$WORK/environment/pending-clients.json")" = "600" ] || fail "pending-clients.json is not mode 0600"
python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); assert any(c["fingerprint"]==sys.argv[2] for c in d["pending"])' "$WORK/environment/pending-clients.json" "$DEVICE_FP" || fail "pending-clients.json lacks the refused fingerprint"
pass "unlisted refusal logged the same pairing code on both sides, derived from both certificates, and saved pending state 0600"

# A wrong or malformed code cannot allow the device.
WRONG_CODE="$(python3 -c 'import sys; print(f"{(int(sys.argv[1])+1)%1000000:06d}")' "$PAIR_CODE")"
if "$BIN" environment allow --code "$WRONG_CODE" --state "$WORK/environment" >"$WORK/wrong-code.out" 2>"$WORK/wrong-code.err"; then fail "wrong pairing code $WRONG_CODE was accepted"; fi
if "$BIN" environment allow --code 12345 --state "$WORK/environment" >"$WORK/bad-code.out" 2>"$WORK/bad-code.err"; then fail "malformed pairing code was accepted"; fi
if "$BIN" environment allow --code "$PAIR_CODE" "$DEVICE_FP" --state "$WORK/environment" >"$WORK/both-code.out" 2>"$WORK/both-code.err"; then fail "mixing --code and fingerprint was accepted"; fi
if "$BIN" environment clients --state "$WORK/environment" | grep -Fq "$DEVICE_FP"; then fail "a refused code attempt added the device to the allowlist"; fi
pass "wrong, malformed and combined --code forms were refused without changing the allowlist"

# Approving by pairing code applies to a new session through the already running forward and agent.
"$BIN" environment allow --code "$PAIR_CODE" --state "$WORK/environment" >"$WORK/allow.out" || { cat "$WORK/allow.out" >&2; fail "environment allow --code failed"; }
grep -Fq "allowed $DEVICE_FP" "$WORK/allow.out" || { cat "$WORK/allow.out" >&2; fail "environment allow --code did not allow the refused device fingerprint"; }
[ "$(perm "$WORK/environment/allowed-clients.json")" = "600" ] || fail "allowed-clients.json is not mode 0600"
python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); assert not any(c["fingerprint"]==sys.argv[2] for c in d["pending"])' "$WORK/environment/pending-clients.json" "$DEVICE_FP" || fail "approved device stayed in pending-clients.json"
"$BIN" environment clients --state "$WORK/environment" >"$WORK/clients.out" || fail "environment clients failed"
grep -Fxq "$DEVICE_FP" "$WORK/clients.out" || { cat "$WORK/clients.out" >&2; fail "environment clients did not list the allowed fingerprint"; }
if ! curl -fsS --max-time 20 "http://127.0.0.1:$DENIED_LOCAL/index.txt" -o "$WORK/got-allowed-live.txt" 2>"$WORK/curl-allowed-live.err"; then
  cat "$WORK/curl-allowed-live.err" "$WORK/forward-denied.log" "$WORK/environment1.log" >&2
  fail "forward still refused after the device was allowed by code"
fi
cmp -s "$WORK/www/index.txt" "$WORK/got-allowed-live.txt" || fail "body differs after the live code allowlist change"
pass "environment allow --code and clients worked locally and a new session passed without restarting the agent or forward"

# Removing the fingerprint refuses the next session on the same processes.
PIN_BEFORE_REMOVE="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["environments"]["dev"])' "$WORK/client/pins.json")"
"$BIN" environment remove "$DEVICE_FP" --state "$WORK/environment" >"$WORK/remove.out" || { cat "$WORK/remove.out" >&2; fail "environment remove failed"; }
if "$BIN" environment clients --state "$WORK/environment" | grep -Fq "$DEVICE_FP"; then fail "environment clients still listed a removed fingerprint"; fi
if curl -fsS --max-time 10 "http://127.0.0.1:$DENIED_LOCAL/removed-probe-unlisted" -o "$WORK/removed.out" 2>"$WORK/removed-curl.err"; then fail "a removed device reached the environment target"; fi
if grep -Fq "removed-probe-unlisted" "$WORK/http.log"; then fail "environment dialed the target for a removed device"; fi
PIN_AFTER_REMOVE="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["environments"]["dev"])' "$WORK/client/pins.json")"
[ "$PIN_AFTER_REMOVE" = "$PIN_BEFORE_REMOVE" ] || fail "a refused session changed pins.json"
"$BIN" environment allow "$DEVICE_FP" --state "$WORK/environment" >"$WORK/reallow.out" || { cat "$WORK/reallow.out" >&2; fail "environment allow after remove failed"; }
pass "environment remove refused the next session immediately and kept the saved pin, and full fingerprint allow restored access"
kill "$DENIED_PID" 2>/dev/null || true
wait "$DENIED_PID" 2>/dev/null || true

LOCAL_PORT="$(free_port)"
"$BIN" forward dev "$LOCAL_PORT:$REMOTE_PORT" --state "$WORK/client" >"$WORK/forward1.out" 2>"$WORK/forward1.log" &
FWD_PID=$!
PIDS+=("$FWD_PID")
wait_listen "$WORK/forward1.out" "$LOCAL_PORT" || { cat "$WORK/forward1.log" >&2; fail "forward did not print its listen address"; }
grep -Fxq "listen: 127.0.0.1:$LOCAL_PORT" "$WORK/forward1.out" || fail "forward listen address is not 127.0.0.1:$LOCAL_PORT"
pass "forward printed listen: 127.0.0.1:$LOCAL_PORT without a URL scheme and is listening there"

if ! curl -fsS --max-time 20 "http://127.0.0.1:$LOCAL_PORT/index.txt" -o "$WORK/got-index.txt" 2>"$WORK/curl1.err"; then
  cat "$WORK/curl1.err" "$WORK/forward1.log" "$WORK/environment1.log" "$WORK/hub1.log" >&2
  fail "curl through forward failed"
fi
cmp -s "$WORK/www/index.txt" "$WORK/got-index.txt" || fail "forwarded body differs from target file"
grep -Fq "$MARKER" "$WORK/got-index.txt" || fail "forwarded body lacks the unique marker"
pass "curl through forward returned the exact target body with the unique marker"

# A target bound only to IPv6 loopback is reached after the IPv4 loopback dial is refused.
cat > "$WORK/v6target.py" <<'PY'
import socket, sys
body = open(sys.argv[1], "rb").read()
srv = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
for _ in range(100):
    srv.bind(("::1", 0))
    port = srv.getsockname()[1]
    probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        probe.bind(("127.0.0.1", port))
    except OSError:
        # Another process already owns this number on IPv4. Pick another port
        # instead of reporting the target as broken.
        probe.close()
        srv.close()
        srv = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
        continue
    probe.close()
    break
else:
    raise RuntimeError("could not find a ::1 port that is free on 127.0.0.1")
srv.listen(8)
with open(sys.argv[2], "w") as f:
    f.write(str(port))
while True:
    conn, _ = srv.accept()
    conn.recv(4096)
    conn.sendall(b"HTTP/1.0 200 OK\r\nContent-Length: " + str(len(body)).encode() + b"\r\nConnection: close\r\n\r\n" + body)
    conn.close()
PY
python3 "$WORK/v6target.py" "$WORK/www/index.txt" "$WORK/v6.port" >"$WORK/v6target.out" 2>"$WORK/v6target.log" &
V6_PID=$!
PIDS+=("$V6_PID")
wait_file "$WORK/v6.port" || { cat "$WORK/v6target.log" >&2; fail "IPv6 loopback target did not start"; }
IPV6_PORT="$(cat "$WORK/v6.port")"
LOCAL_V6="$(free_port)"
"$BIN" forward dev "$LOCAL_V6:$IPV6_PORT" --state "$WORK/client" >"$WORK/forward-v6.out" 2>"$WORK/forward-v6.log" &
FWD_V6_PID=$!
PIDS+=("$FWD_V6_PID")
wait_listen "$WORK/forward-v6.out" "$LOCAL_V6" || { cat "$WORK/forward-v6.log" >&2; fail "forward to the IPv6-only target did not start"; }
if ! curl -fsS --max-time 20 "http://127.0.0.1:$LOCAL_V6/index.txt" -o "$WORK/got-v6.txt" 2>"$WORK/curl-v6.err"; then
  cat "$WORK/curl-v6.err" "$WORK/forward-v6.log" "$WORK/environment1.log" >&2
  fail "forward did not reach a service bound only to IPv6 loopback"
fi
cmp -s "$WORK/www/index.txt" "$WORK/got-v6.txt" || fail "body through IPv6 loopback differs from target file"
pass "an allowed device reached a service bound only to IPv6 loopback ::1 after 127.0.0.1 refused"

[ -f "$WORK/client/pins.json" ] || fail "forward did not create pins.json on first use"
[ "$(perm "$WORK/client/pins.json")" = "600" ] || fail "pins.json is not 0600"
PIN="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["environments"]["dev"])' "$WORK/client/pins.json")"
LISTED_PREFIX="$(printf '%s\n' "$ENVIRONMENTS_OUT" | awk '$1=="dev"{print $3}')"
ACTUAL_FP="$(python3 - "$WORK/environment/identity.pem" <<'PY'
import hashlib, pathlib, re, ssl, sys
pem = pathlib.Path(sys.argv[1]).read_text()
blocks = re.findall(r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----", pem, re.S)
if len(blocks) != 1:
    raise SystemExit("expected one certificate in identity.pem")
print(hashlib.sha256(ssl.PEM_cert_to_DER_cert(blocks[0])).hexdigest())
PY
)" || fail "could not hash the environment certificate independently"
[ "${#ACTUAL_FP}" -eq 64 ] || fail "independent certificate hash has wrong length"
[ "${#PIN}" -eq 64 ] || fail "stored pin has wrong length"
[ "$PIN" = "$ACTUAL_FP" ] || fail "stored pin does not match the SHA-256 of the environment certificate"
[ "${ACTUAL_FP:0:16}" = "$LISTED_PREFIX" ] || fail "hub-listed prefix does not match the environment certificate"
pass "client pinned the actual environment certificate fingerprint and it matches the hub listing"

for _ in $(seq 1 50); do
  if grep -Eq "session close environment=dev port=$REMOTE_PORT client_to_environment=[1-9][0-9]* environment_to_client=[1-9][0-9]*" "$WORK/hub1.log"; then break; fi
  sleep 0.1
done
grep -Eq "session open environment=dev port=$REMOTE_PORT" "$WORK/hub1.log" || fail "hub did not log session open with environment, port"
grep -Eq "session close environment=dev port=$REMOTE_PORT client_to_environment=[1-9][0-9]* environment_to_client=[1-9][0-9]*" "$WORK/hub1.log" || fail "hub did not log session close with byte counts"
grep -Eq "environment online name=dev" "$WORK/hub1.log" || fail "hub did not log environment online with name"
pass "hub logged environment online and session open/close with environment name, port and byte counts"

# Two concurrent multi-megabyte transfers.
curl -fsS --max-time 90 "http://127.0.0.1:$LOCAL_PORT/big.bin" -o "$WORK/big-a.bin" 2>"$WORK/curl-a.err" &
CURL_A=$!
curl -fsS --max-time 90 "http://127.0.0.1:$LOCAL_PORT/big.bin" -o "$WORK/big-b.bin" 2>"$WORK/curl-b.err" &
CURL_B=$!
CURL_FAIL=0
wait "$CURL_A" || CURL_FAIL=1
wait "$CURL_B" || CURL_FAIL=1
if [ "$CURL_FAIL" != 0 ]; then
  cat "$WORK/curl-a.err" "$WORK/curl-b.err" "$WORK/forward1.log" "$WORK/hub1.log" >&2
  fail "a concurrent transfer failed"
fi
cmp -s "$WORK/www/big.bin" "$WORK/big-a.bin" || fail "first concurrent transfer is corrupt"
cmp -s "$WORK/www/big.bin" "$WORK/big-b.bin" || fail "second concurrent transfer is corrupt"
SESSION_CLOSES=0
for _ in $(seq 1 50); do
  SESSION_CLOSES="$(grep -c "session close environment=dev port=$REMOTE_PORT client_to_environment=" "$WORK/hub1.log" || true)"
  [ "$SESSION_CLOSES" -ge 3 ] && break
  sleep 0.1
done
[ "$SESSION_CLOSES" -ge 3 ] || fail "hub did not finish three separate relay sessions"
pass "two concurrent 8 MiB transfers completed with identical content in separate sessions"

# One multi-forward process serves two loopback services and a local port 0.
mkdir -p "$WORK/www2"
SECOND_MARKER="fastconnect-e2e-second-$(python3 -c 'import secrets; print(secrets.token_hex(16))')"
printf 'second service body: %s\n' "$SECOND_MARKER" > "$WORK/www2/index.txt"
SECOND_REMOTE_PORT="$(free_port)"
python3 -m http.server "$SECOND_REMOTE_PORT" --bind 127.0.0.1 --directory "$WORK/www2" >"$WORK/http2.log" 2>&1 &
HTTP2_PID=$!
PIDS+=("$HTTP2_PID")
SECOND_OK=0
for _ in $(seq 1 50); do
  if curl -fsS --max-time 1 "http://127.0.0.1:$SECOND_REMOTE_PORT/index.txt" -o "$WORK/target2-check.txt" 2>/dev/null && cmp -s "$WORK/www2/index.txt" "$WORK/target2-check.txt"; then
    SECOND_OK=1
    break
  fi
  sleep 0.1
done
[ "$SECOND_OK" = 1 ] || { cat "$WORK/http2.log" >&2; fail "second target HTTP server did not start"; }

port_is_free() {
  python3 - "$1" <<'PY'
import socket, sys
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
try:
    s.bind(("127.0.0.1", int(sys.argv[1])))
except OSError:
    raise SystemExit(1)
finally:
    s.close()
PY
}

MULTI_L1="$(free_port)"
MULTI_L2="$(free_port)"
"$BIN" forward dev "$MULTI_L1:$REMOTE_PORT" "$MULTI_L2:$SECOND_REMOTE_PORT" "0:$REMOTE_PORT" --state "$WORK/client" >"$WORK/forward-multi.out" 2>"$WORK/forward-multi.log" &
MULTI_PID=$!
PIDS+=("$MULTI_PID")
MULTI_LINES_OK=0
for _ in $(seq 1 100); do
  if [ "$(wc -l < "$WORK/forward-multi.out" | tr -d ' ')" = "3" ]; then MULTI_LINES_OK=1; break; fi
  sleep 0.1
done
[ "$MULTI_LINES_OK" = 1 ] || { cat "$WORK/forward-multi.log" >&2; cat "$WORK/forward-multi.out" >&2; fail "multi forward did not print three listen lines"; }
[ "$(sed -n '1p' "$WORK/forward-multi.out")" = "listen: 127.0.0.1:$MULTI_L1" ] || fail "multi forward line 1 is not the first pair: $(sed -n '1p' "$WORK/forward-multi.out")"
[ "$(sed -n '2p' "$WORK/forward-multi.out")" = "listen: 127.0.0.1:$MULTI_L2" ] || fail "multi forward line 2 is not the second pair: $(sed -n '2p' "$WORK/forward-multi.out")"
MULTI_AUTO_PORT="$(sed -n '3s/^listen: 127\.0\.0\.1://p' "$WORK/forward-multi.out")"
[[ "$MULTI_AUTO_PORT" =~ ^[0-9]+$ ]] || fail "multi forward line 3 is not a listen address: $(sed -n '3p' "$WORK/forward-multi.out")"
[ "$MULTI_AUTO_PORT" -ne 0 ] && [ "$MULTI_AUTO_PORT" != "$MULTI_L1" ] && [ "$MULTI_AUTO_PORT" != "$MULTI_L2" ] || fail "local port 0 got an invalid assigned port: $MULTI_AUTO_PORT"
pass "one multi forward printed three listen lines in argument order including a local port 0"

check_multi_body() {
  local port="$1" want="$2"
  if ! curl -fsS --max-time 20 "http://127.0.0.1:$port/index.txt" -o "$WORK/multi-got-$port.txt" 2>"$WORK/multi-curl-$port.err"; then
    cat "$WORK/multi-curl-$port.err" "$WORK/forward-multi.log" >&2
    fail "curl through multi forward local port $port failed"
  fi
  cmp -s "$want" "$WORK/multi-got-$port.txt" || fail "body on local port $port did not match its target service"
}
check_multi_body "$MULTI_L1" "$WORK/www/index.txt"
check_multi_body "$MULTI_L2" "$WORK/www2/index.txt"
check_multi_body "$MULTI_AUTO_PORT" "$WORK/www/index.txt"
grep -Fq "$MARKER" "$WORK/multi-got-$MULTI_L1.txt" || fail "first multi local port body lacks the first marker"
grep -Fq "$SECOND_MARKER" "$WORK/multi-got-$MULTI_L2.txt" || fail "second multi local port body lacks the second marker"
pass "one multi forward returned each distinct target body on its local port, including a second listener for one remote port"

# Duplicate local ports are refused before any listener opens.
MULTI_DUP="$(free_port)"
if "$BIN" forward dev "$MULTI_DUP:$REMOTE_PORT" "$MULTI_DUP:$SECOND_REMOTE_PORT" --state "$WORK/client" >"$WORK/multi-dup.out" 2>"$WORK/multi-dup.err"; then
  fail "multi forward accepted duplicate explicit local port $MULTI_DUP"
fi
[ ! -s "$WORK/multi-dup.out" ] || fail "duplicate local port refusal printed listen lines: $(cat "$WORK/multi-dup.out")"
grep -Fq "duplicate local port $MULTI_DUP" "$WORK/multi-dup.err" || { cat "$WORK/multi-dup.err" >&2; fail "duplicate local port error did not name the port"; }
port_is_free "$MULTI_DUP" || fail "duplicate local port refusal left a listener open"
pass "multi forward refused duplicate explicit local ports without opening a listener"

# A busy later local port closes the earlier listeners and prints nothing.
MULTI_BUSY_FIRST="$(free_port)"
if "$BIN" forward dev "$MULTI_BUSY_FIRST:$REMOTE_PORT" "$LOCAL_PORT:$SECOND_REMOTE_PORT" --state "$WORK/client" >"$WORK/multi-busy.out" 2>"$WORK/multi-busy.err"; then
  fail "multi forward succeeded with a busy later local port"
fi
[ ! -s "$WORK/multi-busy.out" ] || fail "busy local port failure printed partial listen lines: $(cat "$WORK/multi-busy.out")"
grep -Fq "127.0.0.1:$LOCAL_PORT" "$WORK/multi-busy.err" || { cat "$WORK/multi-busy.err" >&2; fail "busy local port error did not name the busy port $LOCAL_PORT"; }
port_is_free "$MULTI_BUSY_FIRST" || fail "busy local port failure left the earlier listener open"
pass "a busy later local port closed earlier listeners, printed nothing and named the busy port"

kill "$MULTI_PID" 2>/dev/null || fail "could not signal multi forward"
if ! wait "$MULTI_PID"; then
  cat "$WORK/forward-multi.log" >&2
  fail "multi forward did not exit cleanly on SIGTERM"
fi
port_is_free "$MULTI_L1" || fail "first multi local port is still bound after SIGTERM"
port_is_free "$MULTI_L2" || fail "second multi local port is still bound after SIGTERM"
port_is_free "$MULTI_AUTO_PORT" || fail "local port 0 listener is still bound after SIGTERM"
if ! curl -fsS --max-time 20 "http://127.0.0.1:$LOCAL_PORT/index.txt" -o "$WORK/after-multi.txt" 2>/dev/null; then
  fail "single forward broke after multi forward stopped"
fi
cmp -s "$WORK/www/index.txt" "$WORK/after-multi.txt" || fail "single forward body differs after multi forward stopped"
pass "stopping multi forward on SIGTERM exited cleanly and closed all local ports while single forward kept working"

# A fresh, unlogged client has no config.
if "$BIN" environments --state "$WORK/fresh" >"$WORK/fresh.out" 2>"$WORK/fresh.err"; then fail "environments succeeded without login"; fi
grep -q "not logged in" "$WORK/fresh.err" || fail "fresh environments error is not clear: $(cat "$WORK/fresh.err")"
LOCAL_FRESH="$(free_port)"
if "$BIN" forward dev "$LOCAL_FRESH:$REMOTE_PORT" --state "$WORK/fresh" >"$WORK/fresh-fwd.out" 2>"$WORK/fresh-fwd.err"; then fail "forward succeeded without login"; fi
grep -q "not logged in" "$WORK/fresh-fwd.err" || fail "fresh forward error is not clear"
pass "a fresh unlogged client is refused by the environments command and the forward command"

# Wrong device token and wrong admin token.
cp -R "$WORK/client" "$WORK/badclient"
python3 - "$WORK/badclient/config.json" <<'PY'
import json, sys
p = sys.argv[1]
d = json.load(open(p))
d["token"] = "wrong-device-token-0000000000"
json.dump(d, open(p, "w"))
PY
if "$BIN" environments --state "$WORK/badclient" >"$WORK/badtoken.out" 2>"$WORK/badtoken.err"; then fail "environments accepted a wrong device token"; fi
grep -q "401" "$WORK/badtoken.err" || fail "wrong device token was not rejected with 401: $(cat "$WORK/badtoken.err")"
if "$BIN" add-environment nope --hub "$HUB" --admin "wrong-admin-token-0000000000" >"$WORK/badadmin.out" 2>"$WORK/badadmin.err"; then fail "add-environment accepted a wrong admin token"; fi
grep -q "401" "$WORK/badadmin.err" || fail "wrong admin token was not rejected with 401: $(cat "$WORK/badadmin.err")"
pass "wrong device token and wrong admin token are refused with 401"

# Bogus invite and invite replay.
BOGUS_INVITE="$(python3 - "$HUB" <<'PY'
import base64, json, sys
code = base64.urlsafe_b64encode(b"\x01" * 32).rstrip(b"=").decode()
body = json.dumps({"v": 1, "kind": "environment", "name": "ghost", "code": code}, separators=(",", ":")).encode()
print(sys.argv[1] + "/join#" + base64.urlsafe_b64encode(body).rstrip(b"=").decode())
PY
)"
if "$BIN" environment "$BOGUS_INVITE" --state "$WORK/bogus-env" >"$WORK/bogus.out" 2>"$WORK/bogus.err"; then fail "bogus invite enrolled an environment"; fi
[ ! -f "$WORK/bogus-env/config.json" ] || fail "bogus invite left an environment config"
grep -q "enrollment refused" "$WORK/bogus.err" || fail "bogus invite error is not an enrollment refusal: $(cat "$WORK/bogus.err")"
pass "an unpaired bogus invite is refused and stores no environment config"

if "$BIN" environment "$ENVIRONMENT_INVITE" --state "$WORK/environment2" >"$WORK/environment2.out" 2>"$WORK/environment2.err"; then fail "the same environment invite enrolled twice"; fi
wait_file "$WORK/environment2/config.json" && fail "second environment enrollment wrote a config"
grep -q "enrollment refused" "$WORK/environment2.err" || fail "replayed environment invite error unclear: $(cat "$WORK/environment2.err")"
if "$BIN" login "$CLIENT_INVITE" --state "$WORK/client2" >"$WORK/client2.out" 2>"$WORK/client2.err"; then fail "the same client invite enrolled twice"; fi
[ ! -f "$WORK/client2/config.json" ] || fail "second client enrollment wrote a config"
grep -q "login refused" "$WORK/client2.err" || fail "replayed client invite error unclear: $(cat "$WORK/client2.err")"
if "$BIN" environment "$ENVIRONMENT_INVITE" --state "$WORK/environment" >"$WORK/environment-again.out" 2>"$WORK/environment-again.err"; then fail "enrolled environment state dir accepted another invite"; fi
grep -q "already has an environment" "$WORK/environment-again.err" || fail "enrolled state dir error unclear"
pass "environment and client invites work once, and an enrolled environment state dir refuses another invite"

# Restart the hub on the same state, with no admin token flag: it must not print one again.
kill "$HUB_PID" 2>/dev/null || true
wait "$HUB_PID" 2>/dev/null || true
"$BIN" hub --listen "127.0.0.1:$HUB_PORT" --state "$WORK/hub" >"$WORK/hub2.out" 2>"$WORK/hub2.log" &
HUB2_PID=$!
PIDS+=("$HUB2_PID")
wait_health || { cat "$WORK/hub2.log" >&2; fail "restarted hub did not become healthy"; }
[ ! -s "$WORK/hub2.out" ] || fail "restarted hub printed an admin token again: $(cat "$WORK/hub2.out")"
wait_environments online || { cat "$WORK/environment1.log" "$WORK/hub2.log" >&2; fail "environment did not reconnect after hub restart"; }
grep -q "environment online name=dev" "$WORK/hub2.log" || fail "restarted hub did not log environment online"
pass "hub restarted on saved state without printing a token, and the environment reconnected as online"

if ! curl -fsS --max-time 20 "http://127.0.0.1:$LOCAL_PORT/index.txt" -o "$WORK/got-after-hub.txt" 2>"$WORK/curl-hub.err"; then
  cat "$WORK/curl-hub.err" "$WORK/forward1.log" "$WORK/environment1.log" "$WORK/hub2.log" >&2
  fail "forwarding failed after hub restart"
fi
cmp -s "$WORK/www/index.txt" "$WORK/got-after-hub.txt" || fail "body differs after hub restart"
pass "forwarding through the already running forward works again after the hub restart"

# Stop the environment process: it must go offline, then come back from saved config without an invite.
kill "$ENVIRONMENT_PID" 2>/dev/null || true
wait "$ENVIRONMENT_PID" 2>/dev/null || true
OFFLINE_OK=0
for _ in $(seq 1 50); do
  if "$BIN" environments --state "$WORK/client" 2>/dev/null | awk '$1=="dev" && $2=="offline" {ok=1} END{exit !ok}'; then OFFLINE_OK=1; break; fi
  sleep 0.1
done
[ "$OFFLINE_OK" = 1 ] || fail "environments did not show dev offline after the environment stopped"
grep -q "environment offline name=dev" "$WORK/hub2.log" || fail "hub did not log environment offline"
pass "environments shows dev offline and the hub logged it after the environment process stopped"

"$BIN" environment --state "$WORK/environment" >"$WORK/environment2.out" 2>"$WORK/environment2run.log" &
ENVIRONMENT2_PID=$!
PIDS+=("$ENVIRONMENT2_PID")
wait_environments online || { cat "$WORK/environment2run.log" "$WORK/hub2.log" >&2; fail "restarted environment did not come online from saved config"; }
if ! curl -fsS --max-time 20 "http://127.0.0.1:$LOCAL_PORT/index.txt" -o "$WORK/got-after-environment.txt" 2>"$WORK/curl-environment.err"; then
  cat "$WORK/curl-environment.err" "$WORK/forward1.log" "$WORK/environment2run.log" "$WORK/hub2.log" >&2
  fail "forwarding failed after environment restart"
fi
cmp -s "$WORK/www/index.txt" "$WORK/got-after-environment.txt" || fail "body differs after environment restart"
pass "environment restarted from saved config without an invite and forwarding works again"

# A closed loopback port fails only its own session.
CLOSED_PORT="$(free_port)"
LOCAL2="$(free_port)"
"$BIN" forward dev "$LOCAL2:$CLOSED_PORT" --state "$WORK/client" >"$WORK/forward2.out" 2>"$WORK/forward2.log" &
FWD2_PID=$!
PIDS+=("$FWD2_PID")
wait_listen "$WORK/forward2.out" "$LOCAL2" || { cat "$WORK/forward2.log" >&2; fail "second forward did not start"; }
if curl -fsS --max-time 15 "http://127.0.0.1:$LOCAL2/" -o "$WORK/closed.out" 2>"$WORK/closed.err"; then fail "closed target port answered"; fi
if ! curl -fsS --max-time 20 "http://127.0.0.1:$LOCAL_PORT/index.txt" -o "$WORK/got-after-closed.txt" 2>/dev/null; then fail "primary forward broke after a closed-port session"; fi
cmp -s "$WORK/www/index.txt" "$WORK/got-after-closed.txt" || fail "primary forward body differs after closed-port session"
wait_environments online || fail "environment went offline after a closed-port session"
pass "a closed target port ends only its own session; the environment and other forwards keep working"

# A stored pin that disagrees with the hub listing is refused and never replaced.
cp -R "$WORK/client" "$WORK/pincli"
TAMPERED="$(printf '0%.0s' $(seq 1 64))"
python3 - "$WORK/pincli/pins.json" "$TAMPERED" <<'PY'
import json, sys
p, fp = sys.argv[1], sys.argv[2]
d = json.load(open(p))
d["environments"]["dev"] = fp
json.dump(d, open(p, "w"))
PY
LOCAL3="$(free_port)"
"$BIN" forward dev "$LOCAL3:$REMOTE_PORT" --state "$WORK/pincli" >"$WORK/forward3.out" 2>"$WORK/forward3.log" &
FWD3_PID=$!
PIDS+=("$FWD3_PID")
wait_listen "$WORK/forward3.out" "$LOCAL3" || { cat "$WORK/forward3.log" >&2; fail "pin-mismatch forward did not start"; }
if curl -fsS --max-time 15 "http://127.0.0.1:$LOCAL3/index.txt" -o "$WORK/pin-got.txt" 2>/dev/null; then fail "session succeeded despite a mismatched stored pin"; fi
PIN_WARN_OK=0
for _ in $(seq 1 50); do
  if grep -q "CERTIFICATE PIN MISMATCH" "$WORK/forward3.log" 2>/dev/null && grep -q "REFUSING this session" "$WORK/forward3.log" && grep -q "fastconnect forget-pin dev" "$WORK/forward3.log"; then PIN_WARN_OK=1; break; fi
  sleep 0.1
done
[ "$PIN_WARN_OK" = 1 ] || { cat "$WORK/forward3.log" >&2; fail "no clear pin mismatch warning was printed"; }
AFTER_PIN="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["environments"]["dev"])' "$WORK/pincli/pins.json")"
[ "$AFTER_PIN" = "$TAMPERED" ] || fail "pins.json was silently rewritten after a mismatch"
pass "a stored pin that disagrees with the hub listing is refused with a clear warning and left unchanged"

# forget-pin is explicit. The next allowed session pins the listed certificate again.
"$BIN" forget-pin dev --state "$WORK/client" >"$WORK/forget.out" 2>"$WORK/forget.err" || { cat "$WORK/forget.err" >&2; fail "forget-pin failed"; }
grep -Fq 'forgot pin for environment "dev"' "$WORK/forget.out" || fail "forget-pin did not report the removed pin"
if python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); raise SystemExit(0 if "dev" in d["environments"] else 1)' "$WORK/client/pins.json"; then fail "forget-pin left the environment pin in place"; fi
if ! curl -fsS --max-time 20 "http://127.0.0.1:$LOCAL_PORT/index.txt" -o "$WORK/got-after-forget.txt" 2>"$WORK/curl-forget.err"; then
  cat "$WORK/curl-forget.err" "$WORK/forward1.log" >&2
  fail "forward failed after an explicit forget-pin"
fi
cmp -s "$WORK/www/index.txt" "$WORK/got-after-forget.txt" || fail "body differs after explicit forget-pin"
PIN_AGAIN="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["environments"]["dev"])' "$WORK/client/pins.json")"
[ "$PIN_AGAIN" = "$ACTUAL_FP" ] || fail "next session did not pin the actual environment certificate again"
pass "forget-pin removed one saved pin explicitly and the next allowed session pinned the certificate again"

# The installer enrolls first, then starts the service from saved config.
if ! QUICK_ADD="$("$BIN" add-environment quick --hub "$HUB" --admin "$ADMIN" 2>"$WORK/quick-add.err")"; then
  cat "$WORK/quick-add.err" >&2
  fail "add-environment quick failed"
fi
QUICK_INVITE="$(printf '%s\n' "$QUICK_ADD" | awk '/^invite: /{print $2; exit}')"
QUICK_CODE="$(decode_code "$(fragment_of "$QUICK_INVITE")")"
if ! "$BIN" environment "$QUICK_INVITE" --state "$WORK/quick" --enroll-only >"$WORK/quick.out" 2>"$WORK/quick.err"; then
  cat "$WORK/quick.err" >&2
  fail "environment --enroll-only failed"
fi
grep -Fq 'enrolled environment "quick"' "$WORK/quick.out" || fail "environment --enroll-only did not report enrollment"
[ -f "$WORK/quick/config.json" ] || fail "environment --enroll-only saved no config"
pass "environment --enroll-only saved its config and returned without starting the loop"

# Hub removal commands invalidate tokens, delete unused invites, and free names.
if ! TEMP_ADD1="$("$BIN" add-client revoke-me --hub "$HUB" --admin "$ADMIN" 2>"$WORK/temp-add1.err")"; then cat "$WORK/temp-add1.err" >&2; fail "first add-client for removal test failed"; fi
if ! TEMP_ADD2="$("$BIN" add-client revoke-me --hub "$HUB" --admin "$ADMIN" 2>"$WORK/temp-add2.err")"; then cat "$WORK/temp-add2.err" >&2; fail "second add-client for removal test failed"; fi
TEMP_INVITE1="$(printf '%s\n' "$TEMP_ADD1" | awk '/^invite: /{print $2; exit}')"
TEMP_INVITE2="$(printf '%s\n' "$TEMP_ADD2" | awk '/^invite: /{print $2; exit}')"
"$BIN" login "$TEMP_INVITE1" --state "$WORK/tempclient" >"$WORK/temp-login.out" 2>"$WORK/temp-login.err" || { cat "$WORK/temp-login.err" >&2; fail "temporary client login failed"; }
"$BIN" environments --state "$WORK/tempclient" >/dev/null || fail "temporary client could not list before removal"
if ! REMOVE_CLIENT_OUT="$("$BIN" remove-client revoke-me --hub "$HUB" --admin "$ADMIN" 2>"$WORK/remove-client.err")"; then cat "$WORK/remove-client.err" >&2; fail "remove-client failed"; fi
grep -Fq 'removed client "revoke-me"' <<<"$REMOVE_CLIENT_OUT" || fail "remove-client did not report the removed name"
if "$BIN" environments --state "$WORK/tempclient" >"$WORK/temp-after.out" 2>"$WORK/temp-after.err"; then fail "removed client token still worked"; fi
grep -q '401' "$WORK/temp-after.err" || { cat "$WORK/temp-after.err" >&2; fail "removed client token did not get 401"; }
if "$BIN" login "$TEMP_INVITE2" --state "$WORK/tempclient2" >"$WORK/temp-replay.out" 2>"$WORK/temp-replay.err"; then fail "unused client invite still worked after removal"; fi
grep -q 'login refused' "$WORK/temp-replay.err" || { cat "$WORK/temp-replay.err" >&2; fail "removed unused invite was not refused at login"; }
[ ! -f "$WORK/tempclient2/config.json" ] || fail "removed unused client invite stored a config"
"$BIN" add-client revoke-me --hub "$HUB" --admin "$ADMIN" >"$WORK/temp-readd.out" 2>"$WORK/temp-readd.err" || { cat "$WORK/temp-readd.err" >&2; fail "remove-client did not free the name for a new invite"; }
pass "remove-client invalidated the token, deleted an unused invite, and freed the name"

if ! REMOVE_ENV_OUT="$("$BIN" remove-environment quick --hub "$HUB" --admin "$ADMIN" 2>"$WORK/remove-env.err")"; then cat "$WORK/remove-env.err" >&2; fail "remove-environment failed"; fi
grep -Fq 'removed environment "quick"' <<<"$REMOVE_ENV_OUT" || fail "remove-environment did not report the removed name"
"$BIN" add-environment quick --hub "$HUB" --admin "$ADMIN" >"$WORK/env-readd.out" 2>"$WORK/env-readd.err" || { cat "$WORK/env-readd.err" >&2; fail "remove-environment did not free the name for a new invite"; }
pass "remove-environment reported removal and freed the environment name for a new invite"

# The hub never receives plaintext payloads or secrets.
if grep -R -Fq "$MARKER" "$WORK/hub" "$WORK"/hub*.log "$WORK"/hub*.out; then fail "payload marker appeared in hub state or logs"; fi
if grep -R -Fq "$SECOND_MARKER" "$WORK/hub" "$WORK"/hub*.log "$WORK"/hub*.out; then fail "second payload marker appeared in hub state or logs"; fi
pass "both unique payload markers are absent from hub state and all hub logs"

ENVIRONMENT_TOKEN="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["token"])' "$WORK/environment/config.json")"
CLIENT_TOKEN="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["token"])' "$WORK/client/config.json")"
QUICK_TOKEN="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["token"])' "$WORK/quick/config.json")"
for secret in "$ADMIN" "$ENVIRONMENT_TOKEN" "$CLIENT_TOKEN" "$QUICK_TOKEN" "$ENVIRONMENT_CODE" "$CLIENT_CODE" "$QUICK_CODE" "wrong-device-token-0000000000" "wrong-admin-token-0000000000"; do
  if grep -Fq -- "$secret" "$WORK/hub/hub.json" "$WORK"/hub*.log "$WORK"/hub*.out; then fail "a plaintext secret appeared in hub state or logs"; fi
done
pass "hub state and logs contain no plaintext admin token, environment or device tokens, invite codes or rejected token attempts"

echo "ALL E2E CHECKS PASSED ($PASS_COUNT checks)"
echo "work dir kept for inspection: $WORK"
