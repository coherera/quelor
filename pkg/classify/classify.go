// Package classify maps an execution outcome onto Quelor's five-class
// failure classes using an ordered, first-match ruleset.
package classify

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"
	"regexp"
	"sync"

	"github.com/coherera/quelor/pkg/quelor"
	"gopkg.in/yaml.v3"
)

// Synthesized rule ids. They are reported in Result.RuleID and
// quelor.SettleResult.RuleID but belong to no ruleset. They are stable across
// rulesets and versions in the 0.x line.
const (
	// RuleSuccess marks a clean outcome (exit 0, HTTP 0 to 399, not timed out).
	RuleSuccess = "success"
	// RuleSuperseded marks a run replaced by a newer generation. It is set by
	// the engine, never by Classify.
	RuleSuperseded = "superseded"
	// RuleDefault is the empty id reported when no rule matched and the
	// ruleset Default class applied.
	RuleDefault = ""
)

// Rule is one ordered classifier entry. A rule matches when any specified
// condition matches. Empty exit_codes, empty http_status, an empty log_regex,
// and a nil TimedOut are unspecified and are not conditions.
type Rule struct {
	ID         string              `json:"id" yaml:"id"`
	Class      quelor.OutcomeClass `json:"class" yaml:"class"`
	ExitCodes  []int               `json:"exit_codes,omitempty" yaml:"exit_codes,omitempty"`
	HTTPStatus []int               `json:"http_status,omitempty" yaml:"http_status,omitempty"`
	LogRegex   string              `json:"log_regex,omitempty" yaml:"log_regex,omitempty"`
	TimedOut   *bool               `json:"timed_out,omitempty" yaml:"timed_out,omitempty"`
	Note       string              `json:"note,omitempty" yaml:"note,omitempty"`

	re *regexp.Regexp
}

// Ruleset is an immutable, ordered rule list. Parse compiles every log_regex;
// callers share the pointer and leave the value unchanged. Classify is then
// safe for concurrent use.
type Ruleset struct {
	ID      string              `json:"id" yaml:"id"`
	Rules   []Rule              `json:"rules" yaml:"rules"`
	Default quelor.OutcomeClass `json:"default" yaml:"default"`
	// DefectRegex names log lines that prove a defect in the unit under test.
	// When it matches, log text alone no longer selects a class other than
	// real-defect: such a rule then needs its exit code, HTTP status or timeout
	// to match. Empty keeps plain first-match behaviour.
	DefectRegex string `json:"defect_regex,omitempty" yaml:"defect_regex,omitempty"`

	defectRE *regexp.Regexp
}

// Result is the classification of one execution outcome.
// RuleID is RuleSuccess for a clean outcome and RuleDefault (empty) when the
// ruleset default is used; otherwise it is the id of the matching rule. A rule
// id is stable for a given ruleset id: renaming or re-meaning one requires a
// new ruleset id. RuleSuperseded is set by the engine, not by Classify.
type Result struct {
	Failed bool
	Class  quelor.OutcomeClass
	RuleID string
}

// Classify applies rs to o. Exit 0 with HTTP status below 400 (0 counts) and
// TimedOut false is success before any rule runs. A negative HTTP status is
// invalid and is never a success. Otherwise the first matching
// rule wins. With no match, Class is the ruleset default and RuleID is empty.
// A log that matches DefectRegex skips the log text of every rule whose class is
// not real-defect, because test output often quotes transient-looking errors.
// TODO(v0.2): exit 0 is treated as success before any rule runs, so a job the
// platform refused before step 1 can read green. Running the rules first would
// break the contract that a green exit ignores log text (see the "success
// ignores panic log" cases) and the default ruleset has no refusal signature,
// so the fix needs a signal ExecutionOutcome does not carry yet; deferred to
// the v0.2 API review rather than adding a public field now. Until then the
// gha-budget-wall rule matches only a non-zero exit, a 4xx/5xx status or a
// timeout; an exit-0 refusal is unreachable.
func (rs *Ruleset) Classify(o quelor.ExecutionOutcome) Result {
	if o.ExitCode == 0 && o.HTTPStatus >= 0 && o.HTTPStatus < 400 && !o.TimedOut {
		return Result{RuleID: RuleSuccess}
	}
	defect := rs.defectRE != nil && rs.defectRE.MatchString(o.Log)
	for i := range rs.Rules {
		useLog := !defect || rs.Rules[i].Class == quelor.RealDefect
		if rs.Rules[i].matches(o, useLog) {
			return Result{
				Failed: true,
				Class:  rs.Rules[i].Class,
				RuleID: rs.Rules[i].ID,
			}
		}
	}
	return Result{Failed: true, Class: rs.Default}
}

// matches reports whether any specified condition holds. The log condition is
// considered only when useLog is true.
func (r *Rule) matches(o quelor.ExecutionOutcome, useLog bool) bool {
	if len(r.ExitCodes) > 0 && intsContain(r.ExitCodes, o.ExitCode) {
		return true
	}
	if len(r.HTTPStatus) > 0 && intsContain(r.HTTPStatus, o.HTTPStatus) {
		return true
	}
	if useLog && r.re != nil && r.re.MatchString(o.Log) {
		return true
	}
	if r.TimedOut != nil && *r.TimedOut == o.TimedOut {
		return true
	}
	return false
}

func (r *Rule) hasCondition() bool {
	return len(r.ExitCodes) > 0 || len(r.HTTPStatus) > 0 || r.LogRegex != "" || r.TimedOut != nil
}

func intsContain(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func validClass(c quelor.OutcomeClass) bool {
	switch c {
	case quelor.ResourceExhausted,
		quelor.DependencyUnavailable,
		quelor.Flaky,
		quelor.RealDefect,
		quelor.Unknown:
		return true
	default:
		return false
	}
}

// Parse decodes a YAML ruleset. Unknown fields are rejected. Every class must
// be one of the five outcome classes, every rule needs at least one condition,
// and every log_regex is compiled once.
func Parse(b []byte) (*Ruleset, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, fmt.Errorf("classify: parse yaml: empty document")
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var rs Ruleset
	if err := dec.Decode(&rs); err != nil {
		return nil, fmt.Errorf("classify: parse yaml: %w", err)
	}
	if err := rs.validate(); err != nil {
		return nil, err
	}
	return &rs, nil
}

func (rs *Ruleset) validate() error {
	if !validClass(rs.Default) {
		return fmt.Errorf("classify: default class %q is not a known outcome class", rs.Default)
	}
	if rs.DefectRegex != "" {
		re, err := regexp.Compile(rs.DefectRegex)
		if err != nil {
			return fmt.Errorf("classify: defect_regex: %w", err)
		}
		rs.defectRE = re
	}
	for i := range rs.Rules {
		r := &rs.Rules[i]
		if !validClass(r.Class) {
			return fmt.Errorf("classify: rules[%d] id %q: class %q is not a known outcome class", i, r.ID, r.Class)
		}
		if !r.hasCondition() {
			return fmt.Errorf("classify: rules[%d] id %q: no conditions", i, r.ID)
		}
		if r.LogRegex == "" {
			continue
		}
		re, err := regexp.Compile(r.LogRegex)
		if err != nil {
			return fmt.Errorf("classify: rules[%d] id %q: log_regex: %w", i, r.ID, err)
		}
		r.re = re
	}
	return nil
}

// Load reads a YAML ruleset from path.
func Load(path string) (*Ruleset, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("classify: load %s: %w", path, err)
	}
	return Parse(b)
}

//go:embed default_gha.yaml
var defaultGHA []byte

var (
	defaultOnce sync.Once
	defaultRS   *Ruleset
	defaultErr  error
)

// Default returns the shared embedded GitHub Actions ruleset.
// The pointer is stable; callers leave the value unchanged.
func Default() *Ruleset {
	defaultOnce.Do(func() {
		defaultRS, defaultErr = Parse(defaultGHA)
	})
	if defaultErr != nil {
		panic("classify: embedded default ruleset is invalid: " + defaultErr.Error())
	}
	return defaultRS
}
