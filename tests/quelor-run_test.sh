#!/usr/bin/env bash
# Offline cases for examples/ci/quelor-run.sh, with a stub in place of quelor.
set -uo pipefail
cd "$(dirname "$0")/.."
run=${1:-examples/ci/quelor-run.sh}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export RUN="$run" STUB_LOG="$root/log" QUELOR_BIN="$root/quelor" QUELOR_RENEW_EVERY=1
cat > "$QUELOR_BIN" <<'S'
#!/usr/bin/env bash
if [ "$2" = acquire ]; then
  [ -n "${STUB_ACQUIRE_SLEEP:-}" ] && sleep "$STUB_ACQUIRE_SLEEP"
  echo "$STUB_LINE"
  exit "$STUB_EXIT"
fi
echo "$*" >> "$STUB_LOG"
if [ "$2" = renew ] && [ -n "${STUB_RENEW_SLEEP:-}" ]; then exec sleep "$STUB_RENEW_SLEEP"; fi
if [ "$2" = renew ]; then exit "${STUB_RENEW_EXIT:-0}"; fi
exit 0
S
chmod +x "$QUELOR_BIN"
fails=0
check() { if [ "$2" = "$3" ]; then echo "PASS $1"; else echo "FAIL $1: got '$2', want '$3'"; fails=$((fails + 1)); fi; }
last() { tail -1 "$STUB_LOG"; }
running() { pgrep -f "$1" | wc -l | tr -d ' '; }
ran() { if [ -e "$root/ran" ]; then echo yes; else echo no; fi; }

# outcome <name> <acquire exit> <acquire line> <want exit> <want ran>
outcome() {
  : > "$STUB_LOG"; rm -f "$root/ran"
  STUB_EXIT=$2 STUB_LINE=$3 bash "$run" --unit u --demand x=1 -- touch "$root/ran" 2> /dev/null
  check "$1" "exit=$? ran=$(ran)" "exit=$4 ran=$5"
}
outcome admit 0 'acquire verdict=admit lease_id=L1' 0 yes
outcome 'admit without a lease' 0 'acquire verdict=admit' 0 no
outcome defer 42 'acquire verdict=defer reason=held' 0 no
outcome degraded 43 'acquire verdict=degraded reason=down' 0 no
outcome deny 44 'acquire verdict=deny reason=unknown-resource' 44 no
outcome 'lease id inside a reason' 0 'acquire verdict=admit reason=lease_id=L9' 0 no

export STUB_EXIT=0 STUB_LINE='acquire verdict=admit lease_id=L1'

# The lease outlives a command that runs longer than the renew interval.
: > "$STUB_LOG"
bash "$run" --unit u --demand x=1 -- bash -c 'sleep 2.5; exit 7' 2> /dev/null
check 'command status is kept' "$?" 7
check 'a long command renews, first at once' "$(grep -c '^lease renew .*--lease L1' "$STUB_LOG")" 3
check 'settle is last' "$(last)" 'lease settle --lease L1 --exit-code 7 --holder ci'
sleep 1.5
check 'renewing stops after settle' "$(last)" 'lease settle --lease L1 --exit-code 7 --holder ci'

echo hello > "$root/in"
check 'the command reads stdin' "$(bash "$run" --unit u -- cat < "$root/in" 2> /dev/null)" hello

: > "$STUB_LOG"
bash "$run" --url http://d:1 --timeout=3s --unit u -- true 2> /dev/null
check 'settle uses the same daemon' "$(last)" 'lease settle --url http://d:1 --timeout=3s --lease L1 --exit-code 0 --holder ci'

rm -f "$root/ran"
bash "$run" --unit u --json -- touch "$root/ran" 2> /dev/null
check 'json output is refused' "exit=$? ran=$(ran)" 'exit=2 ran=no'
bash "$run" -- touch "$root/ran" 2> /dev/null
check 'no lease flags is a usage error' "exit=$? ran=$(ran)" 'exit=2 ran=no'

# cancel <signal> <seconds before it> <command...>: signals only the script.
cat > "$root/cancel.py" <<'P'
import os, signal, subprocess, sys, time
signal.signal(signal.SIGINT, signal.default_int_handler)
p = subprocess.Popen(["bash", os.environ["RUN"], "--unit", "u", "--demand", "x=1", "--"] + sys.argv[3:],
                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
time.sleep(float(sys.argv[2]))
start = time.time()
p.send_signal(getattr(signal, "SIG" + sys.argv[1]))
rc = p.wait()
print("exit=%d %s" % (rc, "prompt" if time.time() - start < 2 else "slow"))
P
cancel() { : > "$STUB_LOG"; python3 "$root/cancel.py" "$@"; }

# A cancelled job stops the command and everything it started, then settles once.
for pair in INT:130 TERM:143 HUP:129; do
  sig=${pair%:*} want=${pair#*:}
  check "SIG$sig is prompt" "$(cancel "$sig" 0.7 bash -c 'sleep 7.77; true')" "exit=$want prompt"
  check "SIG$sig settles once" "$(grep '^lease settle' "$STUB_LOG")" "lease settle --lease L1 --exit-code $want --holder ci"
  check "SIG$sig leaves no command behind" "$(running 'sleep 7.77')" 0
done

# Two failed renewals in a row: the slot may go to another job, so the work stops.
: > "$STUB_LOG"
STUB_RENEW_EXIT=43 timeout 6 bash "$run" --unit u --demand x=1 -- sleep 7.77 2> /dev/null
check 'a lost lease stops the command' "exit=$? left=$(running 'sleep 7.77')" 'exit=143 left=0'
check 'and settles as failed' "$(last)" 'lease settle --lease L1 --exit-code 143 --holder ci'

: > "$STUB_LOG"
STUB_RENEW_EXIT=44 timeout 6 bash "$run" --unit u --demand x=1 -- sleep 7.77 2> /dev/null
check 'a denied renewal stops the command at once' "exit=$? renewals=$(grep -c renew "$STUB_LOG")" 'exit=143 renewals=1'
check 'a renewal gives up quickly' "$(grep -c 'renew --timeout 3s ' "$STUB_LOG")" 1

export STUB_RENEW_SLEEP=6.66
check 'a hung renew does not delay a cancel' "$(cancel TERM 1.7 sleep 8)" 'exit=143 prompt'
check 'a hung renew is not left behind' "$(running 'sleep 6.66')" 0
unset STUB_RENEW_SLEEP

rm -f "$root/ran"
export STUB_ACQUIRE_SLEEP=5.55
check 'a cancel while waiting for a slot is prompt' "$(cancel TERM 0.7 touch "$root/ran")" 'exit=143 prompt'
check 'and stops asking' "$(running 'sleep 5.55') ran=$(ran)" '0 ran=no'
unset STUB_ACQUIRE_SLEEP

# If the script itself is killed, renewing stops, so the lease can expire.
cancel KILL 0.7 sleep 3 > /dev/null
sleep 1.5
before=$(grep -c renew "$STUB_LOG")
sleep 1.5
check 'renewing stops when the script is killed' "$(grep -c renew "$STUB_LOG")" "$before"
[ "$fails" -eq 0 ]
