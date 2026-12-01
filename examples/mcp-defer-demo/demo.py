"""Send eight independent JSON-RPC messages in one burst (not an RPC batch)."""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def timeout(*_):
    raise TimeoutError("demo timed out waiting for the proxy")


def run(directory):
    log = Path(directory, "received")
    log.touch()
    args = [os.environ.get("QUELOR_BIN", "quelor"), "mcp", "--max-concurrent", "1",
            "--rate", "3/1m", "--coalesce", "--", sys.executable, "echo.py", str(log)]
    calls = {i: "hello" if i <= 2 else f"message-{i}" for i in range(1, 9)}
    proc = subprocess.Popen(args, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                            text=True)
    try:
        for i, value in calls.items():
            print(json.dumps({"jsonrpc": "2.0", "id": i, "method": "tools/call",
                              "params": {"name": "echo", "arguments": {"text": value}}}),
                  file=proc.stdin)
        # Same stream, so the stub receives this after all admitted calls.
        print('{"jsonrpc":"2.0","method":"notifications/demo/release"}',
              file=proc.stdin, flush=True)
        admitted = []
        seen = set()
        for _ in calls:
            msg = json.loads(proc.stdout.readline())
            i = msg["id"]
            check(i in calls and i not in seen, f"unexpected or duplicate id: {i}")
            seen.add(i)
            result = msg["result"]
            text = result["content"][0]["text"]
            if i == 1:
                check(not result.get("isError") and text == calls[i], f"bad echo: {msg}")
                admitted.append(i)
            else:
                verdict = "SHED" if i == 2 else "DEFER"
                check(result.get("isError") and text.startswith(f"quelor {verdict}:"),
                      f"expected {verdict} for {i}: {msg}")
            print(f"client id={i}: {text}")
        proc.stdin.close()
        check(proc.wait() == 0, "proxy exited unsuccessfully")
        received = [int(line) for line in log.read_text().splitlines()]
        print(f"admitted IDs: {sorted(admitted)}; child received IDs: {received}")
        check(sorted(received) == sorted(admitted), "child IDs differ from admitted IDs")
    finally:
        if proc.poll() is None:
            proc.kill()
        proc.wait()


if __name__ == "__main__":
    signal.signal(signal.SIGALRM, timeout)
    signal.alarm(20)
    with tempfile.TemporaryDirectory() as directory:
        run(directory)
