//go:build linux

package ci_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Exercise the commands from the actual pipeline files, not copies of them.
// The CLI protocol is faked; real daemon/runner runs are recorded separately,
// and full wrapper renewal/HUP/cancellation unit tests also live in
// tests/quelor-run_test.sh (#113).
// These recipes use Linux containers, so execute their shell commands on Linux.
func TestPipelineAdmission(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal("pipeline contract checks require Bash on the Linux runner:", err)
	}
	for _, platform := range []string{"gitlab", "woodpecker", "forgejo"} {
		t.Run(platform, func(t *testing.T) {
			command := pipelineCommand(t, platform)
			for _, tc := range []struct {
				name, verdict            string
				code, settleCode, want   int
				runs, wantSettle         bool
				wantStderr               string
			}{
				{"admit", "admit lease_id=test-lease", 0, 0, 0, true, true, ""},
				{"work-fails", "admit lease_id=test-lease", 0, 0, 7, true, true, ""},
				{"settle-fails", "admit lease_id=test-lease", 0, 1, 0, true, true, "settle failed"},
				{"defer", "defer reason=busy", 42, 0, 43, false, false, ""},
				{"shed", "shed reason=superseded", 42, 0, 43, false, false, ""},
				{"degraded", "degraded reason=unreachable", 43, 0, 43, false, false, ""},
				{"deny", "deny reason=bad_token", 44, 0, 44, false, false, ""},
				{"missing-lease", "admit", 0, 0, 43, false, false, ""},
				{"acquire-unexpected-1", "error reason=boom", 1, 0, 1, false, false, "lease acquire failed with exit 1"},
				{"acquire-unexpected-2", "error reason=usage", 2, 0, 2, false, false, "lease acquire failed with exit 2"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					dir, bin := setupFakeQuelor(t)
					work := `echo "admit: protected work started"`
					if tc.name == "work-fails" {
						work += "; exit 7"
					}
					cmdText := bindPipelineCommand(t, platform, command, bin, work)
					cmd := exec.Command(bash, "-c", cmdText)
					cmd.Dir = dir
					cmd.Env = append(os.Environ(),
						"TRACE="+filepath.Join(dir, "trace"),
						"VERDICT="+tc.verdict,
						"CODE="+strconv.Itoa(tc.code),
						"SETTLE_CODE="+strconv.Itoa(tc.settleCode),
						"CI_PROJECT_DIR="+dir, "CI_PROJECT_PATH=owner/project", "CI_PIPELINE_ID=101", "CI_JOB_ID=9",
						"CI_REPO=owner/project", "CI_PIPELINE_NUMBER=105", "CI_STEP_NAME=heavy-tests",
						"QUELOR_UNIT=owner/project/105/heavy-tests", "QUELOR_HOLDER="+platform,
						"QUELOR_SKIP_EXIT=43", "QUELOR_COMMAND="+work, "QUELOR_DEMAND=runner_slots=$(touch pwned)",
						"QUELOR_WAIT=30s", "QUELOR_PRIORITY=maintenance")
					out, runErr := cmd.CombinedOutput()
					got := exitCode(t, runErr)
					if got != tc.want {
						t.Fatalf("exit %d, want %d: %s", got, tc.want, out)
					}
					if strings.Contains(string(out), "admit: protected work started") != tc.runs {
						t.Fatalf("work execution: %s", out)
					}
					if tc.wantStderr != "" && !strings.Contains(string(out), tc.wantStderr) {
						t.Fatalf("output missing %q: %s", tc.wantStderr, out)
					}
					trace, err := os.ReadFile(filepath.Join(dir, "trace"))
					if err != nil {
						t.Fatal(err)
					}
					if strings.Contains(string(trace), "\nsettle\n") != tc.wantSettle {
						t.Fatalf("settle execution: %s", trace)
					}
					if tc.wantSettle && !strings.Contains(string(trace), "--exit-code\n"+strconv.Itoa(tc.want)+"\n") {
						t.Fatalf("wrong settlement: %s", trace)
					}
					if platform == "gitlab" && !strings.Contains(string(trace), "owner/project/101/9\n--demand\nrunner_slots=$(touch pwned)\n") {
						t.Fatalf("unit or quoting changed: %s", trace)
					}
					if _, err := os.Stat(filepath.Join(dir, "pwned")); !os.IsNotExist(err) {
						t.Fatal("input was evaluated as shell source")
					}
				})
			}
		})
	}
}

func TestPipelineSignals(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal("pipeline contract checks require Bash on the Linux runner:", err)
	}
	for _, platform := range []string{"gitlab", "woodpecker", "forgejo"} {
		t.Run(platform, func(t *testing.T) {
			command := pipelineCommand(t, platform)
			for _, tc := range []struct {
				name string
				sig  syscall.Signal
				want int
			}{
				{"sigint", syscall.SIGINT, 130},
				{"sigterm", syscall.SIGTERM, 143},
			} {
				t.Run(tc.name, func(t *testing.T) {
					dir, bin := setupFakeQuelor(t)
					ready := filepath.Join(dir, "ready")
					work := `touch "$READY"; sleep 15`
					cmdText := bindPipelineCommand(t, platform, command, bin, work)
					cmd := exec.Command(bash, "-c", cmdText)
					cmd.Dir = dir
					cmd.Env = append(os.Environ(),
						"TRACE="+filepath.Join(dir, "trace"),
						"READY="+ready,
						"VERDICT=admit lease_id=test-lease",
						"CODE=0",
						"SETTLE_CODE=0",
						"CI_PROJECT_DIR="+dir, "CI_PROJECT_PATH=owner/project", "CI_PIPELINE_ID=101", "CI_JOB_ID=9",
						"CI_REPO=owner/project", "CI_PIPELINE_NUMBER=105", "CI_STEP_NAME=heavy-tests",
						"QUELOR_UNIT=owner/project/105/heavy-tests", "QUELOR_HOLDER="+platform,
						"QUELOR_SKIP_EXIT=43", "QUELOR_COMMAND="+work, "QUELOR_DEMAND=runner_slots=1",
						"QUELOR_WAIT=30s", "QUELOR_PRIORITY=maintenance")
					if err := cmd.Start(); err != nil {
						t.Fatal(err)
					}
					deadline := time.Now().Add(5 * time.Second)
					for {
						if _, err := os.Stat(ready); err == nil {
							break
						}
						if time.Now().After(deadline) {
							_ = cmd.Process.Kill()
							t.Fatal("protected work did not start before timeout")
						}
						time.Sleep(25 * time.Millisecond)
					}
					if err := cmd.Process.Signal(tc.sig); err != nil {
						t.Fatal(err)
					}
					got := exitCode(t, cmd.Wait())
					if got != tc.want {
						t.Fatalf("signal %s exit %d, want %d", tc.name, got, tc.want)
					}
					trace, err := os.ReadFile(filepath.Join(dir, "trace"))
					if err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(string(trace), "\nsettle\n") || !strings.Contains(string(trace), "--exit-code\n"+strconv.Itoa(tc.want)+"\n") {
						t.Fatalf("expected settle with %d, got trace:\n%s", tc.want, trace)
					}
				})
			}
		})
	}
}

func setupFakeQuelor(t *testing.T) (dir, bin string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, ".quelor", "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	wrapper, err := os.ReadFile("../../examples/ci/quelor-run.sh")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(bin, "quelor-run.sh"), string(wrapper))
	write(t, filepath.Join(bin, "quelor"), `#!/usr/bin/env bash
printf '%s\n' "$@" >> "$TRACE"
if [ "$2" = acquire ]; then
  printf 'acquire verdict=%s\n' "$VERDICT"
  exit "$CODE"
fi
if [ "$2" = renew ]; then
  echo 'renew verdict=renewed lease_id=test-lease'
  exit "${RENEW_CODE:-0}"
fi
echo 'settle verdict=settled lease_id=test-lease'
exit "${SETTLE_CODE:-0}"
`)
	return dir, bin
}

func bindPipelineCommand(t *testing.T, platform, command, bin, work string) string {
	t.Helper()
	if platform == "gitlab" {
		return command
	}
	// Replace only the demo command, retaining the adapter's real
	// invocation, unit, holder and acquisition flags.
	pos := strings.LastIndex(command, "bash -c '")
	if pos < 0 {
		t.Fatal("protected command not found")
	}
	cmdText := command[:pos] + "bash -c '" + work + "'"
	cmdText = strings.ReplaceAll(cmdText, "/tmp/quelor-bin/quelor", filepath.Join(bin, "quelor"))
	cmdText = strings.ReplaceAll(cmdText, "/tmp/quelor-run.sh", filepath.Join(bin, "quelor-run.sh"))
	return cmdText
}

func exitCode(t *testing.T, runErr error) int {
	t.Helper()
	if runErr == nil {
		return 0
	}
	if e, ok := runErr.(*exec.ExitError); ok {
		return e.ExitCode()
	}
	t.Fatal(runErr)
	return -1
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0755); err != nil {
		t.Fatal(err)
	}
}

func pipelineCommand(t *testing.T, platform string) string {
	t.Helper()
	name := map[string]string{"gitlab": "template.yml", "woodpecker": "pipeline.yaml", "forgejo": "workflow.yml"}[platform]
	f, err := os.Open("../" + platform + "/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d := yaml.NewDecoder(f)
	for {
		var m map[string]any
		if err := d.Decode(&m); err == io.EOF {
			t.Fatal("pipeline command not found")
		} else if err != nil {
			t.Fatal(err)
		}
		if platform == "gitlab" {
			if job, ok := m[".quelor"].(map[string]any); ok {
				return job["script"].([]any)[0].(string)
			}
		}
		if platform == "woodpecker" {
			steps := m["steps"].([]any)
			commands := steps[0].(map[string]any)["commands"].([]any)
			return commands[len(commands)-1].(string)
		}
		if platform == "forgejo" {
			jobs := m["jobs"].(map[string]any)
			steps := jobs["heavy-tests"].(map[string]any)["steps"].([]any)
			s := steps[len(steps)-1].(map[string]any)["run"].(string)
			return s[strings.Index(s, "QUELOR_BIN="):]
		}
	}
}
