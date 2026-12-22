#!/usr/bin/env bash
# Offline cases for examples/ci/quelor-run.sh, with a stub in place of quelor.
set -uo pipefail
cd "$(dirname "$0")/.."
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export STUB_LOG="$root/log" QUELOR_BIN="$root/quelor" QUELOR_RENEW_EVERY=1
cat > "$QUELOR_BIN" <<'S'
#!/usr/bin/env bash
if [ "$2" = acquire ]; then echo "$STUB_LINE"; exit "$STUB_EXIT"; fi
echo "$*" >> "$STUB_LOG"
S
chmod +x "$QUELOR_BIN"
fails=0
check() { if [ "$2" = "$3" ]; then echo "PASS $1"; else echo "FAIL $1: got '$2', want '$3'"; fails=$((fails + 1)); fi; }

# outcome <name> <acquire exit> <acquire line> <want exit> <want ran>
outcome() {
  : > "$STUB_LOG"; rm -f "$root/ran"
  STUB_EXIT=$2 STUB_LINE=$3 bash examples/ci/quelor-run.sh --unit u --demand x=1 -- touch "$root/ran" 2> /dev/null
  local rc=$? ran=no
  [ -e "$root/ran" ] && ran=yes
  check "$1" "exit=$rc ran=$ran" "exit=$4 ran=$5"
}
outcome admit 0 'acquire verdict=admit lease_id=L1' 0 yes
outcome 'admit without a lease' 0 'acquire verdict=admit' 0 no
outcome defer 42 'acquire verdict=defer reason=held' 0 no
outcome degraded 43 'acquire verdict=degraded reason=down' 0 no
outcome 'deny' 44 'acquire verdict=deny reason=unknown-resource' 44 no
outcome 'lease id inside a reason' 0 'acquire verdict=admit reason=lease_id=L9' 0 no

# The lease outlives a command that runs longer than the renew interval.
: > "$STUB_LOG"
STUB_EXIT=0 STUB_LINE='acquire verdict=admit lease_id=L1' \
  bash examples/ci/quelor-run.sh --unit u --demand x=1 -- bash -c 'sleep 2.5; exit 7' 2> /dev/null
check 'command status is kept' "$?" 7
[ "$(grep -c '^lease renew .*--lease L1' "$STUB_LOG")" -ge 1 ] && r=yes || r=no
check 'a long command renews' "$r" yes
check 'settle is last' "$(tail -1 "$STUB_LOG")" 'lease settle --holder ci --lease L1 --exit-code 7'
sleep 1.5
check 'renewing stops after settle' "$(tail -1 "$STUB_LOG")" 'lease settle --holder ci --lease L1 --exit-code 7'

# A cancelled job stops the command at once and settles.
for sig in INT TERM; do
  : > "$STUB_LOG"
  STUB_EXIT=0 STUB_LINE='acquire verdict=admit lease_id=L1' python3 - "$sig" <<'P'
import signal, subprocess, sys, time
signal.signal(signal.SIGINT, signal.default_int_handler)
p = subprocess.Popen(["bash", "examples/ci/quelor-run.sh", "--unit", "u", "--demand", "x=1", "--", "sleep", "8"], stderr=subprocess.DEVNULL)
time.sleep(0.7)
start = time.time()
p.send_signal(getattr(signal, "SIG" + sys.argv[1]))
p.wait()
sys.exit(0 if time.time() - start < 3 else 1)
P
  check "SIG$sig stops the command" "$?" 0
  [ "$sig" = INT ] && want=130 || want=143
  check "SIG$sig settles" "$(tail -1 "$STUB_LOG")" "lease settle --holder ci --lease L1 --exit-code $want"
done
[ "$fails" -eq 0 ]
