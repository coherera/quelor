//go:build linux

package ci_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Exercise the commands from the actual pipeline files, not copies of them.
// The CLI protocol is faked; real daemon/runner runs are recorded separately.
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
				name, verdict string
				code, want    int
				runs          bool
			}{
				{"admit", "admit lease_id=test-lease", 0, 0, true},
				{"work-fails", "admit lease_id=test-lease", 0, 7, true},
				{"defer", "defer reason=busy", 42, 43, false},
				{"shed", "shed reason=superseded", 42, 43, false},
				{"degraded", "degraded reason=unreachable", 43, 43, false},
				{"deny", "deny reason=bad_token", 44, 44, false},
				{"missing-lease", "admit", 0, 43, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					dir := t.TempDir()
					bin := filepath.Join(dir, ".quelor", "bin")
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
echo 'settle verdict=settled lease_id=test-lease'
`)
					work := `echo "admit: protected work started"`
					if tc.name == "work-fails" {
						work += "; exit 7"
					}
					cmdText := command
					if platform != "gitlab" {
						// Replace only the demo command, retaining the adapter's real
						// invocation, unit, holder and acquisition flags.
						pos := strings.LastIndex(cmdText, "bash -c '")
						if pos < 0 {
							t.Fatal("protected command not found")
						}
						cmdText = cmdText[:pos] + "bash -c '" + work + "'"
						cmdText = strings.ReplaceAll(cmdText, "/tmp/quelor-bin/quelor", filepath.Join(bin, "quelor"))
						cmdText = strings.ReplaceAll(cmdText, "/tmp/quelor-run.sh", filepath.Join(bin, "quelor-run.sh"))
					}
					cmd := exec.Command(bash, "-c", cmdText)
					cmd.Dir = dir
					cmd.Env = append(os.Environ(), "TRACE="+filepath.Join(dir, "trace"), "VERDICT="+tc.verdict,
						"CODE="+strconv.Itoa(tc.code),
						"CI_PROJECT_DIR="+dir, "CI_PROJECT_PATH=owner/project", "CI_PIPELINE_ID=101", "CI_JOB_ID=9",
						"CI_REPO=owner/project", "CI_PIPELINE_NUMBER=105", "CI_STEP_NAME=heavy-tests",
						"QUELOR_UNIT=owner/project/105/heavy-tests", "QUELOR_HOLDER="+platform,
						"QUELOR_SKIP_EXIT=43", "QUELOR_COMMAND="+work, "QUELOR_DEMAND=runner_slots=$(touch pwned)",
						"QUELOR_WAIT=30s", "QUELOR_PRIORITY=maintenance")
					out, runErr := cmd.CombinedOutput()
					got := 0
					if runErr != nil {
						if e, ok := runErr.(*exec.ExitError); ok {
							got = e.ExitCode()
						} else {
							t.Fatal(runErr)
						}
					}
					if got != tc.want {
						t.Fatalf("exit %d, want %d: %s", got, tc.want, out)
					}
					if strings.Contains(string(out), "admit: protected work started") != tc.runs {
						t.Fatalf("work execution: %s", out)
					}
					trace, err := os.ReadFile(filepath.Join(dir, "trace"))
					if err != nil {
						t.Fatal(err)
					}
					if strings.Contains(string(trace), "\nsettle\n") != tc.runs {
						t.Fatalf("settle execution: %s", trace)
					}
					if tc.runs && !strings.Contains(string(trace), "--exit-code\n"+strconv.Itoa(tc.want)+"\n") {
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
