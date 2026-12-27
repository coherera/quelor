//go:build linux

package ci_test

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

var uuidSuffixPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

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
				name, verdict          string
				code, settleCode, want int
				runs, wantSettle       bool
				wantStderr             string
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
					env := append(os.Environ(),
						"TRACE="+filepath.Join(dir, "trace"),
						"VERDICT="+tc.verdict,
						"CODE="+strconv.Itoa(tc.code),
						"SETTLE_CODE="+strconv.Itoa(tc.settleCode),
						"CI_PROJECT_DIR="+dir, "CI_PROJECT_PATH=owner/project", "CI_PIPELINE_ID=101", "CI_JOB_ID=9",
						"CI_REPO=owner/project", "CI_PIPELINE_NUMBER=105", "CI_STEP_NAME=heavy-tests",
						"QUELOR_COMMAND="+work, "QUELOR_DEMAND=runner_slots=$(touch pwned)",
						"QUELOR_WAIT=30s", "QUELOR_PRIORITY=maintenance")
					if platform == "forgejo" {
						env = append(env, forgejoJobEnv(t)...)
					} else {
						env = append(env, "QUELOR_HOLDER="+platform, "QUELOR_SKIP_EXIT=43")
					}
					cmd.Env = env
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
					unit := traceUnit(t, string(trace))
					switch platform {
					case "gitlab":
						if unit != "owner/project/101/9" || !strings.Contains(string(trace), "--demand\nrunner_slots=$(touch pwned)\n") {
							t.Fatalf("unit or quoting changed: %s", trace)
						}
					case "woodpecker", "forgejo":
						const prefix = "owner/project/105/heavy-tests/"
						if !strings.HasPrefix(unit, prefix) || !uuidSuffixPattern.MatchString(strings.TrimPrefix(unit, prefix)) {
							t.Fatalf("%s unit %q missing per-invocation UUID suffix (%s)", platform, unit, trace)
						}
					}
					if _, err := os.Stat(filepath.Join(dir, "pwned")); !os.IsNotExist(err) {
						t.Fatal("input was evaluated as shell source")
					}
				})
			}
		})
	}
}

func TestParallelUnitsAreDistinct(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal("pipeline contract checks require Bash on the Linux runner:", err)
	}
	for _, platform := range []string{"woodpecker", "forgejo"} {
		t.Run(platform, func(t *testing.T) {
			command := pipelineCommand(t, platform)
			var units [2]string
			for i := range units {
				dir, bin := setupFakeQuelor(t)
				work := `echo "admit: protected work started"`
				cmdText := bindPipelineCommand(t, platform, command, bin, work)
				cmd := exec.Command(bash, "-e", "-c", cmdText)
				cmd.Dir = dir
				env := append(os.Environ(),
					"TRACE="+filepath.Join(dir, "trace"),
					"VERDICT=admit lease_id=test-lease",
					"CODE=0",
					"SETTLE_CODE=0",
					"CI_REPO=owner/project", "CI_PIPELINE_NUMBER=105", "CI_STEP_NAME=heavy-tests")
				if platform == "forgejo" {
					env = append(env, forgejoJobEnv(t)...)
				} else {
					env = append(env, "QUELOR_HOLDER="+platform, "QUELOR_SKIP_EXIT=43")
				}
				cmd.Env = env
				if out, runErr := cmd.CombinedOutput(); runErr != nil {
					t.Fatalf("run %d failed: %v: %s", i, runErr, out)
				}
				trace, err := os.ReadFile(filepath.Join(dir, "trace"))
				if err != nil {
					t.Fatal(err)
				}
				units[i] = traceUnit(t, string(trace))
			}
			if units[0] == units[1] {
				t.Fatalf("%s reused identical unit %q across separate invocations", platform, units[0])
			}
		})
	}
}

func TestDemoDaemonTokenWiring(t *testing.T) {
	cfgBytes, err := os.ReadFile("quelord.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(cfgBytes, &cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg["shared_token_env"]; got != "QUELOR_TOKEN" {
		t.Fatalf("quelord.yaml shared_token_env = %v, want QUELOR_TOKEN", got)
	}

	wpBytes, err := os.ReadFile("../woodpecker/pipeline.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var wp map[string]any
	if err := yaml.Unmarshal(wpBytes, &wp); err != nil {
		t.Fatal(err)
	}
	wpStepEnv := wp["steps"].([]any)[0].(map[string]any)["environment"].(map[string]any)
	wpSvcEnv := wp["services"].([]any)[0].(map[string]any)["environment"].(map[string]any)
	for label, env := range map[string]map[string]any{"step": wpStepEnv, "service": wpSvcEnv} {
		tok, ok := env["QUELOR_TOKEN"].(map[string]any)
		if !ok || tok["from_secret"] != "quelor_token" {
			t.Fatalf("woodpecker %s QUELOR_TOKEN = %#v, want from_secret: quelor_token", label, env["QUELOR_TOKEN"])
		}
	}

	fjBytes, err := os.ReadFile("../forgejo/workflow.yml")
	if err != nil {
		t.Fatal(err)
	}
	var fj map[string]any
	if err := yaml.Unmarshal(fjBytes, &fj); err != nil {
		t.Fatal(err)
	}
	fjJob := fj["jobs"].(map[string]any)["heavy-tests"].(map[string]any)
	fjJobEnv := fjJob["env"].(map[string]any)
	if _, leaked := fjJobEnv["QUELOR_TOKEN"]; leaked {
		t.Fatalf("forgejo job-level env must not expose QUELOR_TOKEN to install steps")
	}
	fjSteps := fjJob["steps"].([]any)
	fjRunStepEnv := fjSteps[len(fjSteps)-1].(map[string]any)["env"].(map[string]any)
	fjSvcEnv := fjJob["services"].(map[string]any)["quelord"].(map[string]any)["env"].(map[string]any)
	const wantSecret = "${{ secrets.QUELOR_TOKEN }}"
	if fjRunStepEnv["QUELOR_TOKEN"] != wantSecret || fjSvcEnv["QUELOR_TOKEN"] != wantSecret {
		t.Fatalf("forgejo QUELOR_TOKEN step=%v service=%v, want %q", fjRunStepEnv["QUELOR_TOKEN"], fjSvcEnv["QUELOR_TOKEN"], wantSecret)
	}

	glFile, err := os.Open("../gitlab/template.yml")
	if err != nil {
		t.Fatal(err)
	}
	defer glFile.Close()
	glDec := yaml.NewDecoder(glFile)
	foundGitLabJob := false
	for {
		var doc map[string]any
		if err := glDec.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if job, ok := doc[".quelor"].(map[string]any); ok {
			foundGitLabJob = true
			vars := job["variables"].(map[string]any)
			if _, hardcoded := vars["QUELOR_TOKEN"]; hardcoded {
				t.Fatalf("gitlab template must not hardcode QUELOR_TOKEN in YAML variables")
			}
			for _, line := range job["script"].([]any) {
				if strings.Contains(line.(string), "--token") {
					t.Fatalf("gitlab script must pass QUELOR_TOKEN via env, not --token flag")
				}
			}
		}
	}
	if !foundGitLabJob {
		t.Fatal("gitlab template missing .quelor job")
	}
	glReadme, err := os.ReadFile("../gitlab/README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(glReadme), "QUELOR_TOKEN") || !strings.Contains(string(glReadme), "CI/CD") {
		t.Fatalf("gitlab README must document supplying QUELOR_TOKEN via CI/CD Variables")
	}
}

func TestDemoDaemonRefusesWithoutToken(t *testing.T) {
	cfgRaw, err := os.ReadFile("quelord.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfgRaw), "listen: 0.0.0.0:8080") {
		t.Fatalf("quelord.yaml missing expected non-loopback listen address:\n%s", cfgRaw)
	}
	tmpDir := t.TempDir()
	// Bind an ephemeral port on the same non-loopback 0.0.0.0 interface so the
	// test never collides with a daemon already listening on :8080 in CI.
	cfgPath := filepath.Join(tmpDir, "quelord.yaml")
	write(t, cfgPath, strings.Replace(string(cfgRaw), "listen: 0.0.0.0:8080", "listen: 0.0.0.0:0", 1))

	bin := filepath.Join(tmpDir, "quelord")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/quelord")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build quelord: %v\n%s", err, out)
	}
	var baseEnv []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "QUELOR_TOKEN=") {
			continue
		}
		baseEnv = append(baseEnv, kv)
	}
	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{"unset", nil},
		{"empty", []string{"QUELOR_TOKEN="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "-config", cfgPath)
			cmd.Env = append(append([]string(nil), baseEnv...), tc.extra...)
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("quelord (%s QUELOR_TOKEN) timed out instead of refusing to serve:\n%s", tc.name, out)
			}
			if got := exitCode(t, err); got != 1 {
				t.Fatalf("quelord (%s QUELOR_TOKEN) exited %d, want 1:\n%s", tc.name, got, out)
			}
			if !strings.Contains(string(out), "refusing to serve 0.0.0.0:0 without authentication") {
				t.Fatalf("unexpected output (%s QUELOR_TOKEN):\n%s", tc.name, out)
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
					env := append(os.Environ(),
						"TRACE="+filepath.Join(dir, "trace"),
						"READY="+ready,
						"VERDICT=admit lease_id=test-lease",
						"CODE=0",
						"SETTLE_CODE=0",
						"CI_PROJECT_DIR="+dir, "CI_PROJECT_PATH=owner/project", "CI_PIPELINE_ID=101", "CI_JOB_ID=9",
						"CI_REPO=owner/project", "CI_PIPELINE_NUMBER=105", "CI_STEP_NAME=heavy-tests",
						"QUELOR_COMMAND="+work, "QUELOR_DEMAND=runner_slots=1",
						"QUELOR_WAIT=30s", "QUELOR_PRIORITY=maintenance")
					if platform == "forgejo" {
						env = append(env, forgejoJobEnv(t)...)
					} else {
						env = append(env, "QUELOR_HOLDER="+platform, "QUELOR_SKIP_EXIT=43")
					}
					cmd.Env = env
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

func traceUnit(t *testing.T, trace string) string {
	t.Helper()
	lines := strings.Split(trace, "\n")
	for i := 0; i+1 < len(lines); i++ {
		if lines[i] == "--unit" {
			return lines[i+1]
		}
	}
	t.Fatalf("trace missing --unit argument:\n%s", trace)
	return ""
}

func forgejoJobEnv(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../forgejo/workflow.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf map[string]any
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	jobEnv := wf["jobs"].(map[string]any)["heavy-tests"].(map[string]any)["env"].(map[string]any)
	replacer := strings.NewReplacer(
		"${{ github.repository }}", "owner/project",
		"${{ github.run_id }}", "105",
		"${{ github.job }}", "heavy-tests",
	)
	out := make([]string, 0, len(jobEnv))
	for k, v := range jobEnv {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("forgejo job env %s = %#v, want string", k, v)
		}
		out = append(out, k+"="+replacer.Replace(s))
	}
	return out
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
			if len(commands) < 2 {
				t.Fatal("woodpecker pipeline missing JOB_ID and run commands")
			}
			return "set -e\n" + commands[len(commands)-2].(string) + "\n" + commands[len(commands)-1].(string)
		}
		if platform == "forgejo" {
			jobs := m["jobs"].(map[string]any)
			steps := jobs["heavy-tests"].(map[string]any)["steps"].([]any)
			s := steps[len(steps)-1].(map[string]any)["run"].(string)
			idx := strings.Index(s, "JOB_ID=")
			if idx < 0 {
				t.Fatal("forgejo workflow missing JOB_ID assignment")
			}
			return "set -e\n" + s[idx:]
		}
	}
}

func pipelineReadinessCommand(t *testing.T, platform string) string {
	t.Helper()
	name := map[string]string{"woodpecker": "pipeline.yaml", "forgejo": "workflow.yml"}[platform]
	f, err := os.Open("../" + platform + "/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var m map[string]any
	if err := yaml.NewDecoder(f).Decode(&m); err != nil {
		t.Fatal(err)
	}
	if platform == "woodpecker" {
		steps := m["steps"].([]any)
		commands := steps[0].(map[string]any)["commands"].([]any)
		for _, c := range commands {
			s := c.(string)
			if strings.Contains(s, "/healthz") {
				return "set -e\n" + s
			}
		}
		t.Fatal("woodpecker readiness loop not found")
	}
	jobs := m["jobs"].(map[string]any)
	steps := jobs["heavy-tests"].(map[string]any)["steps"].([]any)
	s := steps[len(steps)-1].(map[string]any)["run"].(string)
	idx := strings.Index(s, "JOB_ID=")
	if idx < 0 {
		t.Fatal("forgejo readiness loop missing JOB_ID boundary")
	}
	return "set -e\n" + s[:idx]
}

func pipelineInstallCommand(t *testing.T, platform string) string {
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
			t.Fatal("install commands not found for " + platform)
		} else if err != nil {
			t.Fatal(err)
		}
		if platform == "gitlab" {
			if job, ok := m[".quelor"].(map[string]any); ok {
				lines := job["before_script"].([]any)
				parts := make([]string, 0, len(lines))
				for _, l := range lines {
					parts = append(parts, l.(string))
				}
				return "set -e\n" + strings.Join(parts, "\n")
			}
		}
		if platform == "woodpecker" {
			steps := m["steps"].([]any)
			commands := steps[0].(map[string]any)["commands"].([]any)
			parts := make([]string, 0, 3)
			for _, c := range commands {
				s := c.(string)
				if strings.Contains(s, "/healthz") {
					break
				}
				parts = append(parts, s)
			}
			return "set -e\n" + strings.Join(parts, "\n")
		}
		if platform == "forgejo" {
			jobs := m["jobs"].(map[string]any)
			steps := jobs["heavy-tests"].(map[string]any)["steps"].([]any)
			return "set -e\n" + steps[0].(map[string]any)["run"].(string)
		}
	}
}

func TestPipelineReadinessLoopAndTimeout(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal("pipeline contract checks require Bash on the Linux runner:", err)
	}
	for _, platform := range []string{"woodpecker", "forgejo"} {
		t.Run(platform, func(t *testing.T) {
			readinessCmd := pipelineReadinessCommand(t, platform)
			for _, tc := range []struct {
				name       string
				succeedOn  int
				wantExit   int
				wantPolls  int
				wantStderr string
			}{
				{"becomes-ready", 3, 0, 3, ""},
				{"readiness-timeout", 0, 1, 60, "quelord did not become ready"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					dir := t.TempDir()
					fakeBin := filepath.Join(dir, "bin")
					if err := os.MkdirAll(fakeBin, 0755); err != nil {
						t.Fatal(err)
					}
					countFile := filepath.Join(dir, "polls")
					write(t, filepath.Join(fakeBin, "curl"), `#!/usr/bin/env bash
n=0
[ -f "$COUNT_FILE" ] && n=$(cat "$COUNT_FILE")
n=$((n + 1))
printf '%s' "$n" >"$COUNT_FILE"
if [ "$SUCCEED_ON" -gt 0 ] && [ "$n" -ge "$SUCCEED_ON" ]; then
  exit 0
fi
exit 22
`)
					write(t, filepath.Join(fakeBin, "sleep"), "#!/usr/bin/env bash\nexit 0\n")
					cmd := exec.Command(bash, "-c", readinessCmd)
					cmd.Dir = dir
					env := append(os.Environ(),
						"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
						"COUNT_FILE="+countFile,
						"SUCCEED_ON="+strconv.Itoa(tc.succeedOn),
					)
					if platform == "forgejo" {
						env = append(env, forgejoJobEnv(t)...)
					} else {
						env = append(env, "QUELOR_URL=http://quelord:8080")
					}
					cmd.Env = env
					out, runErr := cmd.CombinedOutput()
					if got := exitCode(t, runErr); got != tc.wantExit {
						t.Fatalf("exit %d, want %d: %s", got, tc.wantExit, out)
					}
					if tc.wantStderr != "" && !strings.Contains(string(out), tc.wantStderr) {
						t.Fatalf("output missing %q: %s", tc.wantStderr, out)
					}
					rawPolls, err := os.ReadFile(countFile)
					if err != nil {
						t.Fatal(err)
					}
					polls, err := strconv.Atoi(strings.TrimSpace(string(rawPolls)))
					if err != nil || polls != tc.wantPolls {
						t.Fatalf("poll count = %q, want %d", string(rawPolls), tc.wantPolls)
					}
				})
			}
		})
	}
}

func TestPipelineInstallSteps(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal("pipeline contract checks require Bash on the Linux runner:", err)
	}
	const pinnedSHA = "da93052036340b0842c27a47631f2c2fcae569f5"
	for _, platform := range []string{"gitlab", "woodpecker", "forgejo"} {
		t.Run(platform, func(t *testing.T) {
			installCmd := pipelineInstallCommand(t, platform)
			for _, tc := range []struct {
				name       string
				goExit     int
				curlExit   int
				wantExit   int
				wantCurl   bool
				wantMarker bool
			}{
				{"success", 0, 0, 0, true, true},
				{"go-install-fails", 1, 0, 1, false, false},
				{"curl-fails", 0, 22, 22, true, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					dir := t.TempDir()
					fakeBin := filepath.Join(dir, "bin")
					if err := os.MkdirAll(fakeBin, 0755); err != nil {
						t.Fatal(err)
					}
					logFile := filepath.Join(dir, "install.log")
					write(t, filepath.Join(fakeBin, "go"), `#!/usr/bin/env bash
printf 'go GOBIN=%s ARGS=%s\n' "$GOBIN" "$*" >>"$INSTALL_LOG"
exit "$GO_EXIT"
`)
					write(t, filepath.Join(fakeBin, "curl"), `#!/usr/bin/env bash
printf 'curl ARGS=%s\n' "$*" >>"$INSTALL_LOG"
exit "$CURL_EXIT"
`)
					cmd := exec.Command(bash, "-c", installCmd+"\necho install-step-completed")
					cmd.Dir = dir
					cmd.Env = append(os.Environ(),
						"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
						"CI_PROJECT_DIR="+dir,
						"INSTALL_LOG="+logFile,
						"GO_EXIT="+strconv.Itoa(tc.goExit),
						"CURL_EXIT="+strconv.Itoa(tc.curlExit),
					)
					out, runErr := cmd.CombinedOutput()
					if got := exitCode(t, runErr); got != tc.wantExit {
						t.Fatalf("exit %d, want %d: %s", got, tc.wantExit, out)
					}
					if strings.Contains(string(out), "install-step-completed") != tc.wantMarker {
						t.Fatalf("subsequent step execution mismatch (want=%v): %s", tc.wantMarker, out)
					}
					raw, err := os.ReadFile(logFile)
					if err != nil {
						t.Fatal(err)
					}
					logText := string(raw)
					wantGo := "github.com/coherera/quelor/cmd/quelor@" + pinnedSHA
					if !strings.Contains(logText, wantGo) {
						t.Fatalf("go install missing %q:\n%s", wantGo, logText)
					}
					if strings.Contains(logText, "curl ARGS=") != tc.wantCurl {
						t.Fatalf("curl invocation mismatch (want=%v):\n%s", tc.wantCurl, logText)
					}
					if tc.wantCurl {
						wantCurl := "https://raw.githubusercontent.com/coherera/quelor/" + pinnedSHA + "/examples/ci/quelor-run.sh"
						if !strings.Contains(logText, wantCurl) || !strings.Contains(logText, "--output") {
							t.Fatalf("curl download missing pinned wrapper or --output:\n%s", logText)
						}
					}
					if platform == "gitlab" {
						wantBin := filepath.Join(dir, ".quelor", "bin")
						if !strings.Contains(logText, "GOBIN="+wantBin) {
							t.Fatalf("gitlab GOBIN mismatch, want %q:\n%s", wantBin, logText)
						}
					}
				})
			}
		})
	}
}
