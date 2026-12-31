// Package admit gates a unit of work on a live reading: a GitHub rate limit or
// this machine's load.
// There is no daemon and no local capacity cache: an unknown reading is never
// treated as available.
package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultBaseURL = "https://api.github.com"
const acceptHeader = "application/vnd.github+json"
const githubAPIVersion = "2022-11-28"
const userAgent = "quelor-admit"
const reasonSecondaryLimit = "secondary_rate_limit"
const verdictAdmit = "admit"
const verdictDefer = "defer"
const verdictDegraded = "degraded"
const exitAdmit = 0
const exitDefer = 42
const exitDegraded = 43

// ResourceDockerHubPulls is the Docker Hub pull-budget resource.
const ResourceDockerHubPulls = "dockerhub_pulls"

// ErrMissingToken means no GitHub token was configured. The rate limit is
// unknown and must not be treated as available.
var ErrMissingToken = errors.New("github token is not set")

// SecondaryLimitError means GitHub answered the probe with a secondary rate
// limit. The primary budget can look healthy while this is in effect.
type SecondaryLimitError struct {
	Status int
	// RetryAfter is how long GitHub asked callers to wait. Zero means it did
	// not say.
	RetryAfter time.Duration
	detail     string
}

func (e *SecondaryLimitError) Error() string { return e.detail }

// nowFn is the clock used for "seconds until reset". Tests replace it.
var nowMu sync.Mutex
var nowFn = time.Now

func now() time.Time {
	nowMu.Lock()
	defer nowMu.Unlock()
	return nowFn()
}

// ResourceReader reads one named resource.
type ResourceReader interface {
	Read(context.Context, string) (Reading, error)
}

// Client reads GitHub rate-limit resources.
// A zero BaseURL resolves to $GITHUB_API_URL or https://api.github.com.
// A nil HTTP client uses a 10s timeout.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// Reading is one GitHub rate-limit window. Reset is UTC.
type Reading struct {
	Resource  string
	Limit     int64
	Remaining int64
	Reset     time.Time
}

// Result is the admission decision for one demand against one reading.
type Result struct {
	Verdict   string    `json:"verdict"`
	Resource  string    `json:"resource"`
	Need      int64     `json:"need"`
	Remaining int64     `json:"remaining"`
	Reset     time.Time `json:"reset,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	// RetryAfterSeconds is how long to wait on a secondary rate limit. It is
	// absent when GitHub did not say.
	RetryAfterSeconds int64 `json:"retry_after_seconds,omitempty"`
	Exit              int   `json:"exit"`

	// known is false when the reading is unknown. WriteGitHubOutput then
	// leaves remaining blank so a real zero is distinct from "no reading".
	known bool
}

type ghWindow struct {
	Limit     int64 `json:"limit"`
	Remaining int64 `json:"remaining"`
	Reset     int64 `json:"reset"`
	Used      int64 `json:"used"`
}

type ghPayload struct {
	Resources map[string]ghWindow `json:"resources"`
}

func (c *Client) resolveBaseURL() string {
	raw := ""
	if c != nil {
		raw = strings.TrimSpace(c.BaseURL)
	}
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("GITHUB_API_URL"))
	}
	if raw == "" {
		return defaultBaseURL
	}
	return strings.TrimRight(raw, "/")
}

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func mapResource(resource string) (string, error) {
	switch resource {
	case "github_api":
		return "core", nil
	case "github_search":
		return "search", nil
	case "github_graphql":
		return "graphql", nil
	case "github_code_search":
		return "code_search", nil
	default:
		return "", fmt.Errorf("unknown resource %q", resource)
	}
}

func scrub(msg, token string) string {
	if msg == "" || token == "" {
		return msg
	}
	msg = strings.ReplaceAll(msg, token, "REDACTED")
	if esc := url.QueryEscape(token); esc != token {
		msg = strings.ReplaceAll(msg, esc, "REDACTED")
	}
	return msg
}

// Read GETs {BaseURL}/rate_limit and returns the window for resource.
// Unknown resources and a missing token fail before any request. The error
// text never contains the token.
func (c *Client) Read(ctx context.Context, resource string) (Reading, error) {
	if c == nil {
		c = &Client{}
	}
	out := Reading{Resource: resource}
	ghName, err := mapResource(resource)
	if err != nil {
		return out, err
	}
	token := strings.TrimSpace(c.Token)
	if token == "" {
		return out, ErrMissingToken
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.resolveBaseURL()+"/rate_limit", nil)
	if err != nil {
		return out, errors.New(scrub(err.Error(), token))
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", acceptHeader)
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return out, errors.New(scrub(err.Error(), token))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		message := fmt.Sprintf("github rate_limit: http %d", resp.StatusCode)
		if retryAfter := strings.TrimSpace(resp.Header.Get("Retry-After")); retryAfter != "" {
			if seconds, err := strconv.ParseUint(retryAfter, 10, 64); err == nil {
				message += fmt.Sprintf(" (retry after %d seconds)", seconds)
			} else {
				message += fmt.Sprintf(" (retry after %s)", retryAfter)
			}
		}
		message = scrub(message, token)
		if isSecondaryLimit(resp, body) {
			return out, &SecondaryLimitError{
				Status:     resp.StatusCode,
				RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
				detail:     message,
			}
		}
		return out, errors.New(message)
	}
	var payload ghPayload
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return out, errors.New(scrub("github rate_limit: "+err.Error(), token))
	}
	window, ok := payload.Resources[ghName]
	if !ok {
		return out, fmt.Errorf("github rate_limit: resource %q (%s) absent from response", resource, ghName)
	}
	out.Limit = window.Limit
	out.Remaining = window.Remaining
	out.Reset = time.Unix(window.Reset, 0).UTC()
	return out, nil
}

// isSecondaryLimit reports whether a refused probe is a secondary rate limit:
// a 403 or 429 that carries Retry-After or names the limit in its body.
// https://docs.github.com/en/rest/using-the-rest-api/troubleshooting-the-rest-api
func isSecondaryLimit(resp *http.Response, body []byte) bool {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return false
	}
	if strings.TrimSpace(resp.Header.Get("Retry-After")) != "" {
		return true
	}
	return bytes.Contains(bytes.ToLower(body), []byte("secondary rate limit"))
}

// parseRetryAfter reads both forms of Retry-After, seconds and an HTTP date.
// It returns 0 for a missing, malformed or past value.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if secs, err := strconv.ParseInt(v, 10, 32); err == nil {
		return max(0, time.Duration(secs)*time.Second)
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(0, at.Sub(now()))
	}
	return 0
}

// secondsUntil rounds up, so a reset that is still ahead is never reported as 0.
func secondsUntil(reset time.Time) int64 {
	d := reset.Sub(now())
	if d <= 0 {
		return 0
	}
	secs := int64(d / time.Second)
	if d%time.Second > 0 {
		secs++
	}
	return secs
}

// invalidInput says why need or r cannot be real, or returns "" when they can.
func invalidInput(r Reading, need int64) string {
	switch {
	case need <= 0:
		return fmt.Sprintf("need %d is not positive", need)
	case r.Remaining < 0:
		return fmt.Sprintf("remaining %d is negative", r.Remaining)
	case r.Remaining > r.Limit:
		return fmt.Sprintf("remaining %d is above the limit %d", r.Remaining, r.Limit)
	}
	return ""
}

// Decide turns a rate-limit reading into an admission result.
// A non-nil err, including ErrMissingToken, is an unknown reading: Remaining
// on r is ignored and is never treated as available capacity. The same goes for
// a need or a reading that cannot be real, such as a negative Remaining. A
// secondary rate limit is the one read failure an optional demand defers on,
// because it says GitHub is reachable and refusing for now.
func Decide(r Reading, err error, need int64, optional bool) Result {
	res := Result{Resource: r.Resource, Need: need}
	if err != nil {
		res.Verdict = verdictDegraded
		res.Exit = exitDegraded
		var limited *SecondaryLimitError
		if errors.As(err, &limited) {
			res.RetryAfterSeconds = int64((limited.RetryAfter + time.Second - 1) / time.Second)
			if optional {
				res.Verdict = verdictDefer
				res.Exit = exitDefer
			}
			res.Reason = reasonSecondaryLimit + ": " + limited.Error()
		} else if errors.Is(err, ErrMissingToken) {
			res.Reason = "missing token: reading is unknown and is not treated as available"
		} else {
			what := "rate-limit"
			if r.Resource == ResourceHostLoad {
				what = "host load"
			}
			res.Reason = fmt.Sprintf("%s read failed: %s; reading is unknown and is not treated as available", what, err.Error())
		}
		return res
	}
	if why := invalidInput(r, need); why != "" {
		res.Verdict = verdictDegraded
		res.Exit = exitDegraded
		res.Reason = fmt.Sprintf("invalid input: %s; reading is unknown and is not treated as available", why)
		return res
	}
	res.Remaining = r.Remaining
	res.Reset = r.Reset
	res.known = true
	if r.Remaining >= need {
		res.Verdict = verdictAdmit
		res.Exit = exitAdmit
		res.Reason = "remaining covers need"
		return res
	}
	if optional {
		res.Verdict = verdictDefer
		res.Exit = exitDefer
		res.Reason = fmt.Sprintf("remaining %d < need %d", r.Remaining, need)
		if !r.Reset.IsZero() {
			res.Reason += fmt.Sprintf("; reset %s (%d seconds until reset)", r.Reset.UTC().Format(time.RFC3339), secondsUntil(r.Reset))
		}
		return res
	}
	res.Verdict = verdictDegraded
	res.Exit = exitDegraded
	res.Reason = fmt.Sprintf("remaining %d < need %d; demand is required", r.Remaining, need)
	return res
}

// Line is the one-line human verdict. A zero reset is left blank.
func (r Result) Line() string {
	reset := ""
	if !r.Reset.IsZero() {
		reset = r.Reset.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("%s %s need=%d remaining=%d reset=%s", r.Verdict, r.Resource, r.Need, r.Remaining, reset)
}

// WriteGitHubOutput appends verdict and remaining lines to path, which is the
// GitHub Actions GITHUB_OUTPUT file. An empty path is a no-op. remaining is
// blank when the reading is unknown, and numeric (including 0) when it is known.
func (r Result) WriteGitHubOutput(path string) error {
	if path == "" {
		return nil
	}
	rem := ""
	if r.known {
		rem = strconv.FormatInt(r.Remaining, 10)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintf(f, "verdict=%s\nremaining=%s\n", r.Verdict, rem)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}
