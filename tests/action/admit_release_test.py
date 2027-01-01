"""Exercise the Action using its checksum-verified default CLI release."""

import json
import os
import platform
import re
import shutil
import subprocess
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
RESET = "2033-05-18T03:33:20Z"


class RateLimitHandler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/rate_limit":
            self.send_error(404)
            return
        self.server.calls += 1
        self.send_response(self.server.status)
        self.end_headers()
        if self.server.status == 200:
            self.wfile.write(json.dumps({"resources": {"core": {
                "limit": 10, "remaining": self.server.remaining, "reset": 2000000000,
            }}}).encode())

    def log_message(self, *_args):
        pass


def main():
    manifest = (ROOT / "action.yml").read_text()
    version_input = re.search(r"(?m)^  version:\n((?:    [^\n]*\n)+)", manifest)
    assert version_input, "Action version input not found"
    pin = re.search(r"default: '(v[0-9]+\.[0-9]+\.[0-9]+)'", version_input[1])
    assert pin, "Action default release pin not found"
    bash = shutil.which("bash")
    assert bash and shutil.which("jq"), "bash and jq are required"
    runner_os = {"Darwin": "macOS", "Linux": "Linux"}[platform.system()]
    runner_arch = {"arm64": "ARM64", "aarch64": "ARM64", "x86_64": "X64"}[platform.machine()]

    with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(("127.0.0.1", 0), RateLimitHandler) as server:
        temp = Path(tmp)
        path_file = temp / "path"
        env = dict(os.environ, RUNNER_TEMP=tmp, GITHUB_PATH=str(path_file),
                   QUELOR_VERSION=pin[1], RUNNER_OS_NAME=runner_os, RUNNER_ARCH_NAME=runner_arch)
        subprocess.run([bash, ROOT / "scripts/install-action.sh"], env=env, check=True, timeout=90)
        installed = temp / "quelor-bin" / "quelor"
        assert path_file.read_text().splitlines() == [str(installed.parent)]
        env["PATH"] = str(installed.parent) + os.pathsep + env["PATH"]
        assert shutil.which("quelor", path=env["PATH"]) == str(installed)
        print(f"Testing {pin[1]} at {installed}", flush=True)

        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            server.calls = 0
            output, summary = temp / "output", temp / "summary"
            env.update(GITHUB_OUTPUT=str(output), GITHUB_STEP_SUMMARY=str(summary),
                       GITHUB_TOKEN="fixture-token", GITHUB_API_URL=f"http://127.0.0.1:{server.server_port}",
                       Q_RESOURCE="github_api", Q_NEED="5")
            for verdict, code, remaining, status, optional in (
                ("admit", 0, 7, 200, False),
                ("defer", 42, 0, 200, True),
                ("degraded", 43, 0, 200, False),
                ("degraded", 43, 0, 503, False),
            ):
                server.status, server.remaining = status, remaining
                reset = RESET if status == 200 else ""
                quota = str(remaining) if status == 200 else ""
                cli_output = f"verdict={verdict}\nremaining={quota}\n"
                args = [installed, "admit", "--resource", "github_api", "--need", "5", "--json"]
                if optional:
                    args.append("--optional")
                output.write_text("")
                before = server.calls
                result = subprocess.run(args, env=env, text=True, capture_output=True, timeout=15)
                assert result.returncode == code and not result.stderr, result
                assert server.calls == before + 1
                data = json.loads(result.stdout)
                assert (data["verdict"], data["resource"], data["need"], data["remaining"], data["exit"]) == (
                    verdict, "github_api", 5, remaining, code,
                ), data
                assert data["reset"] == (reset or "0001-01-01T00:00:00Z") and data["reason"], data
                assert output.read_text() == cli_output

                for fail in ("false", "true"):
                    output.write_text("existing=1\n")
                    summary.write_text("")
                    env.update(Q_OPTIONAL=str(optional).lower(), Q_FAIL=fail)
                    before = server.calls
                    result = subprocess.run(
                        [bash, "-c", 'test "$(command -v quelor)" = "$1" && exec bash "$2"',
                         "check-pin", installed, ROOT / "scripts/admit-action.sh"],
                        env=env, text=True, capture_output=True, timeout=15,
                    )
                    assert result.returncode == (code if fail == "true" else 0) and not result.stderr, result
                    assert server.calls == before + 1
                    assert output.read_text() == f"existing=1\n{cli_output}reset={reset}\n"
                    assert result.stdout.splitlines()[0] == f"{verdict} github_api need=5 remaining={remaining} reset={reset}"
                    notice_count = int(code != 0)
                    assert result.stdout.count("::notice::") == notice_count and "fixture-token" not in result.stdout
                    assert summary.read_text().count(f"### Quelor: {verdict}") == notice_count
                    if notice_count:
                        assert f"- Remaining: {quota or 'unknown'}\n- Reset: {reset or 'unknown'}\n" in summary.read_text()
                    print(f"PASS pinned {verdict} HTTP={status} fail-on-defer={fail} CLI exit={code}")
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    main()
