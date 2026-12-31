//go:build !windows

package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const orbDir = "../circleci"

var includePattern = regexp.MustCompile(`^<< include\((.+)\) >>$`)

type orbRun struct {
	Name            string            `yaml:"name"`
	When            string            `yaml:"when,omitempty"`
	Background      bool              `yaml:"background,omitempty"`
	NoOutputTimeout string            `yaml:"no_output_timeout,omitempty"`
	Environment     map[string]string `yaml:"environment,omitempty"`
	Command         string            `yaml:"command"`
}

type orbCommand struct {
	Parameters map[string]map[string]any `yaml:"parameters,omitempty"`
	Steps      []map[string]orbRun       `yaml:"steps"`
}

// loadCommand reads a command and puts each included script in place, as
// `circleci orb pack` does.
func loadCommand(t *testing.T, name string) orbCommand {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(orbDir, "src/commands", name+".yml"))
	if err != nil {
		t.Fatal(err)
	}
	var c orbCommand
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	for _, step := range c.Steps {
		run := step["run"]
		m := includePattern.FindStringSubmatch(run.Command)
		if m == nil {
			t.Fatalf("%s: command is not an include: %q", name, run.Command)
		}
		script, err := os.ReadFile(filepath.Join(orbDir, "src", m[1]))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(script), "<<") {
			t.Fatalf("%s: scripts must not contain <<, CircleCI reads it as config syntax", m[1])
		}
		run.Command = string(script)
		step["run"] = run
	}
	return c
}

// The stub logs one line per call, with each argument in brackets.
const stubQuelor = `#!/usr/bin/env bash
{ for a in "$@"; do printf '[%s]' "$a"; done; echo; } >> "$STUB_LOG"
case "$2" in
  acquire) printf '%s\n' "$STUB_LINE"; exit "$STUB_EXIT" ;;
  renew) exit "${STUB_RENEW_EXIT:-0}" ;;
  settle) echo "settle verdict=settled"; exit "${STUB_SETTLE_EXIT:-0}" ;;
esac
`

type orbJob struct {
	t             *testing.T
	root          string
	env           []string
	failed        bool
	halted        bool
	out           strings.Builder
	background    []*exec.Cmd
	backgroundOut []string
}

func newOrbJob(t *testing.T, line, exit string) *orbJob {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"quelor":         stubQuelor,
		"circleci-agent": "#!/usr/bin/env bash\necho \"$*\" >> \"$HALT_LOG\"\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	j := &orbJob{t: t, root: root, env: []string{
		"PATH=" + root + string(os.PathListSeparator) + os.Getenv("PATH"),
		"QUELOR_ORB_STATE_ROOT=" + root,
		"CIRCLE_WORKFLOW_JOB_ID=job-1",
		"STUB_LOG=" + filepath.Join(root, "calls"),
		"HALT_LOG=" + filepath.Join(root, "halts"),
		"STUB_LINE=" + line,
		"STUB_EXIT=" + exit,
	}}
	t.Cleanup(func() {
		for _, c := range j.background {
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	})
	return j
}

// command runs the steps of an orb command the way CircleCI does: bash with
// -eo pipefail, `when` rules, background steps, and halt. It returns the exit
// status of the first step that failed here.
func (j *orbJob) command(name string, params map[string]string) int {
	j.t.Helper()
	c := loadCommand(j.t, name)
	values := map[string]string{}
	for p, def := range c.Parameters {
		if v, ok := def["default"]; ok {
			b, err := yaml.Marshal(v)
			if err != nil {
				j.t.Fatal(err)
			}
			var s string
			if err := yaml.Unmarshal(b, &s); err != nil {
				j.t.Fatal(err)
			}
			values[p] = s
		}
	}
	for p, v := range params {
		if _, ok := c.Parameters[p]; !ok {
			j.t.Fatalf("%s has no parameter %q", name, p)
		}
		values[p] = v
	}
	status := 0
	for _, step := range c.Steps {
		run := step["run"]
		switch {
		case j.halted,
			run.When == "" && j.failed,
			run.When == "on_success" && j.failed:
			continue
		}
		env := append([]string{}, j.env...)
		for k, v := range run.Environment {
			p := strings.TrimSuffix(strings.TrimPrefix(v, "<< parameters."), " >>")
			value, ok := values[p]
			if !ok {
				j.t.Fatalf("%s: %s has no value (%q)", name, k, v)
			}
			env = append(env, k+"="+value)
		}
		cmd := exec.Command("bash", "-eo", "pipefail", "-c", run.Command)
		cmd.Env = env
		cmd.Dir = j.root
		if run.Background {
			if err := cmd.Start(); err != nil {
				j.t.Fatal(err)
			}
			j.background = append(j.background, cmd)
			continue
		}
		out, err := cmd.CombinedOutput()
		j.out.Write(out)
		if err != nil {
			exit, ok := err.(*exec.ExitError)
			if !ok {
				j.t.Fatal(err)
			}
			status, j.failed = exit.ExitCode(), true
		}
		if j.read("halts") != "" {
			j.halted = true
		}
	}
	return status
}

func (j *orbJob) read(name string) string {
	b, err := os.ReadFile(filepath.Join(j.root, name))
	if err != nil && !os.IsNotExist(err) {
		j.t.Fatal(err)
	}
	return string(b)
}

func (j *orbJob) waitFor(what string, ok func() bool) {
	j.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			j.t.Fatalf("timed out waiting for %s; calls:\n%s", what, j.read("calls"))
		}
	}
}

func (j *orbJob) waitBackground() {
	j.t.Helper()
	for _, c := range j.background {
		done := make(chan error, 1)
		go func() { done <- c.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				j.t.Fatal("renew step:", err)
			}
		case <-time.After(10 * time.Second):
			_ = c.Process.Kill()
			j.t.Fatal("renew step did not end after settle")
		}
	}
	j.background = nil
}

const admitLine = "acquire verdict=admit lease_id=lease-1"

var demand = map[string]string{"demand": "runner_slots=1"}

func TestCircleCIAdmitRenewSettle(t *testing.T) {
	j := newOrbJob(t, admitLine, "0")
	if code := j.command("lease", map[string]string{"demand": "runner_slots=1", "renew_every": "1", "url": "http://q.invalid"}); code != 0 {
		t.Fatalf("lease: %d\n%s", code, j.out.String())
	}
	j.waitFor("two renewals", func() bool { return strings.Count(j.read("calls"), "[renew]") >= 2 })
	if code := j.command("settle", nil); code != 0 {
		t.Fatalf("settle: %d\n%s", code, j.out.String())
	}
	j.waitBackground()
	calls := j.read("calls")
	for _, want := range []string{
		"[lease][acquire][--url][http://q.invalid][--holder][circleci][--unit]",
		"[--demand][runner_slots=1][--wait][10m][--priority][change]",
		"[lease][renew][--url][http://q.invalid][--timeout][3s][--lease][lease-1][--holder][circleci]",
		"[lease][settle][--url][http://q.invalid][--lease][lease-1][--holder][circleci][--exit-code][0]",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing call %s in:\n%s", want, calls)
		}
	}
	// A second settle has nothing to do.
	j.command("settle", nil)
	if n := strings.Count(j.read("calls"), "[settle]"); n != 1 {
		t.Errorf("settled %d times", n)
	}
}

func TestCircleCIFailedJobNeverSettlesSuccess(t *testing.T) {
	j := newOrbJob(t, admitLine, "0")
	j.command("lease", demand)
	j.failed = true // a step between lease and settle failed
	j.command("settle", nil)
	j.waitBackground()
	if calls := j.read("calls"); !strings.Contains(calls, "[--exit-code][1]") || strings.Contains(calls, "[--exit-code][0]") {
		t.Fatalf("want settle with exit code 1:\n%s", calls)
	}
}

func TestCircleCIRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, line, exit, skipExit string
		want                       int
		halt                       bool
	}{
		{"defer", "acquire verdict=defer reason=busy", "42", "0", 0, true},
		{"degraded", "acquire verdict=degraded reason=unreachable", "43", "0", 0, true},
		{"defer-red", "acquire verdict=defer", "42", "43", 43, false},
		{"denied", "acquire verdict=deny reason=bad_token", "44", "0", 44, false},
		{"usage", "", "2", "0", 2, false},
		{"admit-without-id", "acquire verdict=admit", "0", "0", 0, true},
		{"id-inside-reason", "acquire verdict=admit reason=lease_id=fake", "0", "0", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newOrbJob(t, tc.line, tc.exit)
			code := j.command("lease", map[string]string{"demand": "runner_slots=1", "skip_exit": tc.skipExit})
			if code != tc.want || j.halted != tc.halt {
				t.Fatalf("exit %d halted %v, want %d %v\n%s", code, j.halted, tc.want, tc.halt, j.out.String())
			}
			if tc.halt && j.read("halts") != "step halt\n" {
				t.Fatalf("halt call: %q", j.read("halts"))
			}
			if len(j.background) != 0 {
				t.Fatal("renew step started without a lease")
			}
			j.halted = false // run settle anyway: it must find no lease
			j.command("settle", nil)
			if calls := j.read("calls"); strings.Contains(calls, "[settle]") {
				t.Fatalf("settled without a lease:\n%s", calls)
			}
		})
	}
}

func TestCircleCIMissingBinary(t *testing.T) {
	j := newOrbJob(t, admitLine, "0")
	code := j.command("lease", map[string]string{"demand": "runner_slots=1", "quelor_bin": "no-such-quelor"})
	if code != 127 || !strings.Contains(j.out.String(), "binary 'no-such-quelor' not found") {
		t.Fatalf("exit %d\n%s", code, j.out.String())
	}
}

func TestCircleCISettleWithoutLease(t *testing.T) {
	j := newOrbJob(t, "", "0")
	if code := j.command("settle", nil); code != 0 || !strings.Contains(j.out.String(), "no lease to settle") {
		t.Fatalf("exit %d\n%s", code, j.out.String())
	}
	if calls := j.read("calls"); calls != "" {
		t.Fatalf("unexpected calls:\n%s", calls)
	}
}

func TestCircleCISettleFailureKeepsJobStatus(t *testing.T) {
	j := newOrbJob(t, admitLine, "0")
	j.env = append(j.env, "STUB_SETTLE_EXIT=43")
	j.command("lease", demand)
	if code := j.command("settle", nil); code != 0 || !strings.Contains(j.out.String(), "settle failed") {
		t.Fatalf("exit %d\n%s", code, j.out.String())
	}
}

func TestCircleCILostLeaseWarns(t *testing.T) {
	j := newOrbJob(t, admitLine, "0")
	j.env = append(j.env, "STUB_RENEW_EXIT=44")
	j.command("lease", demand)
	j.waitBackground() // a denied renewal ends the renew step
	j.command("settle", nil)
	if !strings.Contains(j.out.String(), "work may have run without a lease") {
		t.Fatal(j.out.String())
	}
}

func TestCircleCIParametersAreNotShell(t *testing.T) {
	j := newOrbJob(t, admitLine, "0")
	evil := `x"; touch pwned; $(touch pwned) ` + "`touch pwned`" + ` '`
	params := map[string]string{}
	for _, p := range []string{"demand", "wait", "priority", "url", "holder", "unit"} {
		params[p] = evil
	}
	j.command("lease", params)
	j.command("settle", nil)
	j.waitBackground()
	for _, p := range []string{"renew_every", "skip_exit", "quelor_bin"} {
		bad := newOrbJob(t, "", "42")
		bad.command("lease", map[string]string{"demand": "r=1", p: evil})
		if _, err := os.Stat(filepath.Join(bad.root, "pwned")); err == nil {
			t.Fatalf("%s was run as shell", p)
		}
	}
	if _, err := os.Stat(filepath.Join(j.root, "pwned")); err == nil {
		t.Fatal("a parameter was run as shell")
	}
	if !strings.Contains(j.read("calls"), "[--demand]["+evil+"]") {
		t.Fatalf("value not passed as one argument:\n%s", j.read("calls"))
	}
}

// example-config.yml carries the orb inline, so that it can be validated and
// used before the orb is published. It must match src/.
func TestCircleCIExampleConfig(t *testing.T) {
	config := map[string]any{
		"version": 2.1,
		"orbs": map[string]any{"quelor": map[string]any{"commands": map[string]any{
			"lease":  loadCommand(t, "lease"),
			"settle": loadCommand(t, "settle"),
		}}},
		"jobs": map[string]any{"test": map[string]any{
			"docker": []any{map[string]any{"image": "cimg/go:1.26"}},
			"steps": []any{
				"checkout",
				map[string]any{"run": "go install github.com/coherera/quelor/cmd/quelor@v0.3.0"},
				map[string]any{"quelor/lease": map[string]any{"demand": "runner_slots=1"}},
				map[string]any{"run": "go test ./..."},
				"quelor/settle",
			},
		}},
		"workflows": map[string]any{"test": map[string]any{"jobs": []any{"test"}}},
	}
	want, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	want = append([]byte("# Built from src/ by TestCircleCIExampleConfig. Do not edit by hand.\n"), want...)
	path := filepath.Join(orbDir, "example-config.yml")
	if os.Getenv("UPDATE") == "1" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := yaml.Unmarshal(want, &a); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(got, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatal("example-config.yml is out of date: UPDATE=1 go test ./integrations/ci -run CircleCIExample")
	}
}
