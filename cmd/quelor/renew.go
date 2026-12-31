package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// exitCheckpoint is a deferral of work that is already running: save it now
// and resume after the reset. It differs from 42, which means do not start.
const exitCheckpoint = 45

const defaultRenewThreshold = 0.15

// renewResult is the decision for a running session. Remaining is nil when the
// reading is unknown, and Reset is nil when it was not given.
type renewResult struct {
	Verdict   string     `json:"verdict"`
	Resource  string     `json:"resource"`
	Remaining *float64   `json:"remaining"`
	Threshold float64    `json:"threshold"`
	Reset     *time.Time `json:"reset"`
	Reason    string     `json:"reason"`
	Exit      int        `json:"exit"`
}

// decideRenew compares the share of a window that is left with the threshold.
// A reading that is missing, malformed or older than the reset is unknown. So is
// a sufficient share with no reset, because its age cannot be checked.
func decideRenew(resource, remaining, reset string, threshold float64, now time.Time) renewResult {
	res := renewResult{Resource: resource, Threshold: threshold}
	unknown := func(why string) renewResult {
		res.Verdict = "degraded"
		res.Exit = exitLeaseDegraded
		res.Reason = why + "; reading is unknown and is not treated as available"
		return res
	}
	if reset != "" {
		at, err := time.Parse(time.RFC3339, reset)
		if err != nil {
			return unknown("reset is not an RFC 3339 time")
		}
		at = at.UTC()
		res.Reset = &at
		if !at.After(now) {
			return unknown("the window has reset since this reading")
		}
	}
	if remaining == "" {
		return unknown("no remaining share given")
	}
	share, err := strconv.ParseFloat(remaining, 64)
	if err != nil || !(share >= 0 && share <= 1) {
		return unknown("remaining is not a share from 0 to 1")
	}
	res.Remaining = &share
	if share < threshold {
		res.Verdict = "defer"
		res.Exit = exitCheckpoint
		res.Reason = "remaining is below the threshold: checkpoint now and resume after the reset"
		return res
	}
	if res.Reset == nil {
		return unknown("no reset time given, so the reading can be outdated")
	}
	res.Verdict = "admit"
	res.Exit = exitOK
	res.Reason = "remaining covers the threshold"
	return res
}

// line is the one-line human verdict. Unknown values are left blank.
func (r renewResult) line() string {
	remaining, reset := "", ""
	if r.Remaining != nil {
		remaining = strconv.FormatFloat(*r.Remaining, 'g', -1, 64)
	}
	if r.Reset != nil {
		reset = r.Reset.Format(time.RFC3339)
	}
	return fmt.Sprintf("%s %s remaining=%s threshold=%s reset=%s", r.Verdict, r.Resource,
		remaining, strconv.FormatFloat(r.Threshold, 'g', -1, 64), reset)
}

func runRenew(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("quelor renew", flag.ContinueOnError)
	fs.SetOutput(stderr)
	resource := fs.String("resource", "", "name of the model-credit window, such as model_credits")
	threshold := fs.Float64("threshold", defaultRenewThreshold, "smallest remaining share that lets the session continue, above 0 and at most 1")
	remaining := fs.String("remaining", "", "share of the window that is left, from 0 to 1; unknown when empty")
	reset := fs.String("reset", "", "when the window resets, as an RFC 3339 time; needed to continue")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "renew: unexpected argument %q\n", fs.Arg(0))
		fmt.Fprint(stderr, usageText)
		return exitUsage
	}
	if !cleanID(*resource) || !(*threshold > 0 && *threshold <= 1) {
		fmt.Fprintln(stderr, "renew: --resource is required and --threshold must be above 0 and at most 1")
		fmt.Fprint(stderr, usageText)
		return exitUsage
	}
	res := decideRenew(*resource, strings.TrimSpace(*remaining), strings.TrimSpace(*reset), *threshold, time.Now())
	var err error
	if *asJSON {
		err = json.NewEncoder(stdout).Encode(res)
	} else {
		_, err = fmt.Fprintln(stdout, res.line())
	}
	if err != nil {
		fmt.Fprintf(stderr, "renew: %v\n", err)
		return exitIO
	}
	return res.Exit
}
