package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/coherera/quelor/pkg/quelor"
)

// Exit codes for `quelor lease`. 0, 42 and 43 match `quelor admit`, so a CI
// step can treat both commands the same way. 44 is a definite refusal.
const (
	exitLeaseAdmit    = 0
	exitLeaseDefer    = 42
	exitLeaseDegraded = 43
	exitLeaseDenied   = 44
)

const leaseUsageText = `usage: quelor lease <acquire|renew|settle> [flags]

  acquire --unit <id> --holder <id> --demand <resource>=<n> [--demand ...]
          [--tenant <id>] [--priority <p>] [--coalesce-key <k>] [--wait <dur>] [--poll <dur>]
  renew   --lease <id> --holder <id> [--delta <resource>=<n> ...]
  settle  --lease <id> --holder <id> [--consumed <resource>=<n> ...]
          [--exit-code <n>] [--http-status <n>] [--timed-out]

common: --url <quelord url> (default $QUELOR_URL)  --json  --timeout <dur>
token:  $QUELOR_TOKEN is sent as a bearer token. It is never read from a flag.

exit:   0 admit/ok · 42 defer or shed (do not run now) · 43 degraded (could not
        reach or read the daemon; never treated as admit) · 44 denied · 2 usage
`

// demandFlag collects repeatable resource=n pairs.
type demandFlag map[string]int64

func (d demandFlag) String() string {
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, d[k]))
	}
	return strings.Join(parts, ",")
}

func (d demandFlag) Set(v string) error {
	id, n, ok := strings.Cut(v, "=")
	if !ok || !cleanID(id) {
		return fmt.Errorf("want <resource>=<n>, got %q", v)
	}
	// ParseUint refuses a sign and surrounding space; 63 bits fit an int64.
	q, err := strconv.ParseUint(n, 10, 63)
	if err != nil || q == 0 {
		return fmt.Errorf("quantity for %q must be a positive integer", id)
	}
	if _, dup := d[id]; dup {
		return fmt.Errorf("resource %q given twice", id)
	}
	d[id] = int64(q)
	return nil
}

// cleanID reports whether an identifier can be compared and printed exactly as
// written: not empty, no surrounding space, no control character, and no U+FFFD,
// which encoding/json puts in place of bytes it could not read.
func cleanID(s string) bool {
	return s != "" && s == strings.TrimSpace(s) && !strings.ContainsRune(s, unicode.ReplacementChar) &&
		strings.IndexFunc(s, unicode.IsControl) < 0
}

// oneLine blanks control characters, so daemon text cannot start a new line in
// the output or add a key to GITHUB_OUTPUT.
func oneLine(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, s)
}

// grants reports whether a lease in an admit reply is the one env asked for.
func grants(l *quelor.Lease, env quelor.Envelope) bool {
	if l == nil || l.UnitID != env.UnitID || l.HolderID != env.HolderID || l.TenantID != env.TenantID {
		return false
	}
	for id, n := range env.Demands {
		if l.Declared[id] < n {
			return false
		}
	}
	return true
}

// cleanLeaseID is stricter: a lease id is one space-delimited field of the
// output line, so it holds no space at all.
func cleanLeaseID(s string) bool {
	return cleanID(s) && strings.IndexFunc(s, unicode.IsSpace) < 0
}

// uniqueFields refuses a JSON reply that repeats a field, including two
// spellings that differ only in case: encoding/json would match both to the
// same struct field and keep the last one. Keys under "declared", "delta"
// and "consumed" are resource names, which are data and may differ in case.
func uniqueFields(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return uniqueFieldsIn(dec, true)
}

func uniqueFieldsIn(dec *json.Decoder, fold bool) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	open, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	var seen []string
	for dec.More() {
		childFold := fold
		if open == '{' {
			t, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := t.(string)
			for _, k := range seen {
				if k == key || (fold && strings.EqualFold(k, key)) {
					return fmt.Errorf("field %q given twice", key)
				}
			}
			seen = append(seen, key)
			childFold = !strings.EqualFold(key, "declared") && !strings.EqualFold(key, "delta") && !strings.EqualFold(key, "consumed")
		}
		if err := uniqueFieldsIn(dec, childFold); err != nil {
			return err
		}
	}
	_, err = dec.Token() // the closing delimiter
	return err
}

// leaseResult is what the CLI prints and writes to GITHUB_OUTPUT.
type leaseResult struct {
	Op          string           `json:"op"`
	Verdict     string           `json:"verdict"`
	Reason      string           `json:"reason,omitempty"`
	LeaseID     string           `json:"lease_id,omitempty"`
	ExpiresAt   *time.Time       `json:"expires_at,omitempty"`
	WakeAt      *time.Time       `json:"wake_at,omitempty"`
	DecisionRef string           `json:"decision_ref,omitempty"`
	Class       string           `json:"class,omitempty"`
	Delta       map[string]int64 `json:"delta,omitempty"`
	Attempts    int              `json:"attempts,omitempty"`
	Exit        int              `json:"exit"`
}

func (r leaseResult) line() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s verdict=%s", r.Op, r.Verdict)
	if r.LeaseID != "" {
		fmt.Fprintf(&b, " lease_id=%s", r.LeaseID)
	}
	if r.Reason != "" {
		fmt.Fprintf(&b, " reason=%s", r.Reason)
	}
	if r.WakeAt != nil {
		fmt.Fprintf(&b, " wake_at=%s", r.WakeAt.UTC().Format(time.RFC3339))
	}
	if r.Class != "" {
		fmt.Fprintf(&b, " class=%s", r.Class)
	}
	return oneLine(b.String())
}

func (r leaseResult) writeGitHubOutput(path string) error {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	kv := [][2]string{
		{"verdict", r.Verdict},
		{"reason", r.Reason},
		{"lease_id", r.LeaseID},
		{"exit", strconv.Itoa(r.Exit)},
	}
	if r.WakeAt != nil {
		kv = append(kv, [2]string{"wake_at", r.WakeAt.UTC().Format(time.RFC3339)})
	}
	if r.Class != "" {
		kv = append(kv, [2]string{"class", r.Class})
	}
	for _, p := range kv {
		if _, err := fmt.Fprintf(f, "%s=%s\n", p[0], oneLine(p[1])); err != nil {
			return err
		}
	}
	return nil
}

// verdictExit maps an engine verdict to the CLI verdict word and exit code.
func verdictExit(k quelor.VerdictKind) (string, int) {
	switch k {
	case quelor.Admit:
		return "admit", exitLeaseAdmit
	case quelor.Defer:
		return "defer", exitLeaseDefer
	case quelor.Shed:
		return "shed", exitLeaseDefer
	case quelor.Deny:
		return "deny", exitLeaseDenied
	}
	return "degraded", exitLeaseDegraded
}

type leaseClient struct {
	base  string
	token string
	http  *http.Client
}

// errDegraded marks every failure that means "no answer from the daemon".
var errDegraded = errors.New("degraded")

// errRefused marks a 403 or 404: the daemon answered that the lease is not
// held by this holder, or is gone.
var errRefused = errors.New("refused")

// post sends body and decodes a 200 or 401 verdict body into out. Any other
// outcome, including an unreachable daemon, is errDegraded.
func (c *leaseClient) post(ctx context.Context, path string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("%w: encode: %v", errDegraded, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("%w: %v", errDegraded, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "quelor-lease")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", errDegraded, err)
	}
	defer resp.Body.Close()
	const maxReply = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return fmt.Errorf("%w: read: %v", errDegraded, err)
	}
	if len(data) > maxReply {
		return fmt.Errorf("%w: reply too large", errDegraded)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusUnauthorized {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		kind := errDegraded
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
			kind = errRefused
		}
		return fmt.Errorf("%w: http %d: %s", kind, resp.StatusCode, e.Error)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%w: decode: %v", errDegraded, err)
	}
	if err := uniqueFields(data); err != nil {
		return fmt.Errorf("%w: ambiguous reply: %v", errDegraded, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		var v struct {
			Verdict quelor.Verdict `json:"verdict"`
		}
		if err := json.Unmarshal(data, &v); err != nil || v.Verdict.Kind != quelor.Deny {
			return fmt.Errorf("%w: http 401", errDegraded)
		}
	}
	return nil
}

func runLease(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, leaseUsageText)
		return exitUsage
	}
	op := args[0]
	switch op {
	case "acquire", "renew", "settle":
	case "-h", "--help", "help":
		fmt.Fprint(stderr, leaseUsageText)
		return exitUsage
	default:
		fmt.Fprintf(stderr, "lease: unknown subcommand %q\n", op)
		fmt.Fprint(stderr, leaseUsageText)
		return exitUsage
	}

	fs := flag.NewFlagSet("quelor lease "+op, flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", "", "quelord base URL (default $QUELOR_URL)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	timeout := fs.Duration("timeout", 10*time.Second, "per-request timeout")
	holder := fs.String("holder", "", "holder id")

	// acquire
	unit := fs.String("unit", "", "unit id (acquire)")
	tenant := fs.String("tenant", "default", "tenant id (acquire)")
	priority := fs.String("priority", "", "operator-directive|release-critical|change|scheduled|maintenance (acquire)")
	coalesceKey := fs.String("coalesce-key", "", "coalesce key (acquire)")
	wait := fs.Duration("wait", 0, "on defer, keep retrying for up to this long (acquire)")
	poll := fs.Duration("poll", 5*time.Second, "retry interval while waiting when the daemon gives no wake time (acquire)")
	demands := demandFlag{}
	fs.Var(demands, "demand", "resource=n, repeatable (acquire)")

	// renew / settle
	leaseID := fs.String("lease", "", "lease id (renew, settle)")
	delta := demandFlag{}
	fs.Var(delta, "delta", "resource=n to reserve next, repeatable (renew)")
	consumed := demandFlag{}
	fs.Var(consumed, "consumed", "resource=n actually used, repeatable (settle)")
	exitCode := fs.Int("exit-code", 0, "the unit's exit code (settle)")
	httpStatus := fs.Int("http-status", 0, "HTTP status the unit observed (settle)")
	timedOut := fs.Bool("timed-out", false, "the unit timed out (settle)")

	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "lease %s: unexpected argument %q\n", op, fs.Arg(0))
		return exitUsage
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	allowed := map[string][]string{
		"acquire": {"unit", "tenant", "priority", "coalesce-key", "wait", "poll", "demand"},
		"renew":   {"lease", "delta"},
		"settle":  {"lease", "consumed", "exit-code", "http-status", "timed-out"},
	}
	common := map[string]bool{"url": true, "json": true, "timeout": true, "holder": true}
	ok := map[string]bool{}
	for _, n := range allowed[op] {
		ok[n] = true
	}
	for n := range set {
		if !common[n] && !ok[n] {
			fmt.Fprintf(stderr, "lease %s: --%s does not apply to %s\n", op, n, op)
			return exitUsage
		}
	}

	// Identifiers are sent as given or refused. An empty value is refused too:
	// it usually means an unset CI variable, and would silently use a default.
	for n, v := range map[string]string{"holder": *holder, "unit": *unit, "tenant": *tenant,
		"priority": *priority, "coalesce-key": *coalesceKey, "lease": *leaseID} {
		if set[n] && !cleanID(v) {
			fmt.Fprintf(stderr, "lease %s: --%s %q is empty, padded or has a control character\n", op, n, v)
			return exitUsage
		}
	}

	base := strings.TrimRight(strings.TrimSpace(*url), "/")
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(getenv("QUELOR_URL")), "/")
	}
	if base == "" {
		fmt.Fprintf(stderr, "lease %s: --url or $QUELOR_URL is required\n", op)
		return exitUsage
	}
	if *holder == "" {
		fmt.Fprintf(stderr, "lease %s: --holder is required\n", op)
		return exitUsage
	}
	if *timeout <= 0 {
		fmt.Fprintf(stderr, "lease %s: --timeout must be > 0\n", op)
		return exitUsage
	}
	c := &leaseClient{
		base:  base,
		token: strings.TrimSpace(getenv("QUELOR_TOKEN")),
		http: &http.Client{Timeout: *timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // only the configured daemon may answer; a 3xx is degraded
		}},
	}

	var res leaseResult
	switch op {
	case "acquire":
		if *unit == "" || len(demands) == 0 {
			fmt.Fprintln(stderr, "lease acquire: --unit and at least one --demand are required")
			return exitUsage
		}
		if *wait < 0 || *poll <= 0 {
			fmt.Fprintln(stderr, "lease acquire: --wait must be >= 0 and --poll > 0")
			return exitUsage
		}
		p := quelor.Priority(*priority)
		switch p {
		case "", quelor.PriorityOperatorDirective, quelor.PriorityReleaseCritical,
			quelor.PriorityChange, quelor.PriorityScheduled, quelor.PriorityMaintenance:
		default:
			fmt.Fprintf(stderr, "lease acquire: unknown priority %q\n", p)
			return exitUsage
		}
		env := quelor.Envelope{
			UnitID:      *unit,
			TenantID:    *tenant,
			HolderID:    *holder,
			Demands:     map[string]int64(demands),
			CoalesceKey: *coalesceKey,
			Priority:    p,
		}
		res = acquireWithWait(c, env, *wait, *poll, time.Now, sleepCtx)
	case "renew":
		if *leaseID == "" {
			fmt.Fprintln(stderr, "lease renew: --lease is required")
			return exitUsage
		}
		req := quelor.RenewRequest{LeaseID: *leaseID, HolderID: *holder}
		if len(delta) > 0 {
			req.Delta = map[string]int64(delta)
		}
		var out quelor.RenewResult
		res = leaseResult{Op: "renew"}
		if err := c.post(context.Background(), "/v1/lease/renew", req, &out); errors.Is(err, errRefused) {
			res.Verdict, res.Reason, res.Exit = "deny", err.Error(), exitLeaseDenied
		} else if err != nil {
			res.Verdict, res.Reason, res.Exit = "degraded", err.Error(), exitLeaseDegraded
		} else {
			res.Verdict, res.Exit = verdictExit(out.Verdict.Kind)
			res.Reason, res.WakeAt, res.DecisionRef = out.Verdict.Reason, out.Verdict.WakeAt, out.DecisionRef
			res.LeaseID = req.LeaseID
			if out.Lease != nil {
				res.ExpiresAt = &out.Lease.ExpiresAt
			}
			if out.Verdict.Kind == quelor.Admit && (out.Lease == nil || out.Lease.ID != req.LeaseID || out.Lease.HolderID != req.HolderID) {
				// Nothing shows that this lease was the one extended.
				res.Verdict, res.Reason, res.Exit = "degraded", "admit-for-another-lease", exitLeaseDegraded
				res.ExpiresAt = nil
			}
		}
	case "settle":
		if *leaseID == "" {
			fmt.Fprintln(stderr, "lease settle: --lease is required")
			return exitUsage
		}
		req := quelor.SettleRequest{LeaseID: *leaseID, HolderID: *holder}
		if len(consumed) > 0 {
			req.Consumed = map[string]int64(consumed)
		}
		if set["exit-code"] || set["http-status"] || set["timed-out"] {
			req.Outcome = &quelor.ExecutionOutcome{ExitCode: *exitCode, HTTPStatus: *httpStatus, TimedOut: *timedOut}
		}
		var out struct {
			quelor.SettleResult
			Verdict *quelor.Verdict `json:"verdict"`
			Error   string          `json:"error"`
		}
		res = leaseResult{Op: "settle", LeaseID: req.LeaseID}
		if err := c.post(context.Background(), "/v1/lease/settle", req, &out); err != nil {
			res.Verdict, res.Reason, res.Exit = "degraded", err.Error(), exitLeaseDegraded
		} else if out.LeaseID != req.LeaseID || out.Verdict != nil || out.Error != "" {
			// An empty reply, a refusal, or one about another lease decodes without
			// error but does not settle this one; never report it as settled.
			res.Verdict, res.Reason, res.Exit = "degraded", "settle-not-acknowledged", exitLeaseDegraded
		} else {
			res.Verdict, res.Exit = "settled", exitLeaseAdmit
			res.Class, res.Delta = string(out.Class), out.Delta
			if out.Duplicate {
				res.Reason = "duplicate"
			}
		}
	}

	if werr := res.writeGitHubOutput(getenv("GITHUB_OUTPUT")); werr != nil {
		fmt.Fprintf(stderr, "lease %s: write GITHUB_OUTPUT: %v\n", op, werr)
		return exitIO
	}
	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(res); err != nil {
			fmt.Fprintf(stderr, "lease %s: %v\n", op, err)
			return exitIO
		}
	} else if _, err := fmt.Fprintln(stdout, res.line()); err != nil {
		fmt.Fprintf(stderr, "lease %s: %v\n", op, err)
		return exitIO
	}
	return res.Exit
}

func sleepCtx(d time.Duration) { time.Sleep(d) }

// acquireWithWait asks once, and on DEFER keeps asking until admitted, refused
// or out of time. A degraded answer is never retried into an admit: it ends the
// wait at once, so a dead daemon cannot hold a CI job for the whole window.
func acquireWithWait(c *leaseClient, env quelor.Envelope, wait, poll time.Duration, now func() time.Time, sleep func(time.Duration)) leaseResult {
	deadline := now().Add(wait)
	attempts := 0
	for {
		attempts++
		var out quelor.AcquireResult
		res := leaseResult{Op: "acquire", Attempts: attempts}
		if err := c.post(context.Background(), "/v1/lease/acquire", quelor.AcquireRequest{Envelope: env}, &out); err != nil {
			res.Verdict, res.Reason, res.Exit = "degraded", err.Error(), exitLeaseDegraded
			return res
		}
		res.Verdict, res.Exit = verdictExit(out.Verdict.Kind)
		res.Reason, res.WakeAt, res.DecisionRef = out.Verdict.Reason, out.Verdict.WakeAt, out.DecisionRef
		if out.Lease != nil {
			res.LeaseID = out.Lease.ID
			res.ExpiresAt = &out.Lease.ExpiresAt
		}
		if out.Verdict.Kind == quelor.Admit && res.LeaseID == "" {
			// An admit with no lease cannot be settled; report it, never run on it.
			res.Verdict, res.Reason, res.Exit = "degraded", "admit-without-lease", exitLeaseDegraded
			return res
		}
		if res.LeaseID != "" && !cleanLeaseID(res.LeaseID) {
			res.LeaseID, res.ExpiresAt = "", nil
			res.Verdict, res.Reason, res.Exit = "degraded", "unusable-lease-id", exitLeaseDegraded
			return res
		}
		if out.Verdict.Kind == quelor.Admit && !grants(out.Lease, env) {
			res.LeaseID, res.ExpiresAt = "", nil
			res.Verdict, res.Reason, res.Exit = "degraded", "admit-for-another-request", exitLeaseDegraded
			return res
		}
		if out.Verdict.Kind != quelor.Defer {
			return res
		}
		left := deadline.Sub(now())
		if left <= 0 {
			return res
		}
		step := poll
		if out.Verdict.WakeAt != nil {
			if d := out.Verdict.WakeAt.Sub(now()); d > 0 {
				step = d
			}
		}
		if step > left {
			step = left
		}
		sleep(step)
	}
}
