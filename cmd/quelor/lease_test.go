package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coherera/quelor/pkg/quelor"
	"github.com/coherera/quelor/pkg/server"
	"gopkg.in/yaml.v3"
)

// quelordServer runs the real engine behind the real HTTP handler.
func quelordServer(t *testing.T, cfgYAML string) *httptest.Server {
	t.Helper()
	var cfg server.Config
	if err := yaml.Unmarshal([]byte(cfgYAML), &cfg); err != nil {
		t.Fatal(err)
	}
	eng, err := cfg.Build()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(eng, server.Options{}))
	t.Cleanup(srv.Close)
	return srv
}

const oneSlot = `
resources:
  - id: runner_slots
    capacity_model: lease
    capacity: 1
`

func envURL(url string, extra map[string]string) func(string) string {
	return func(k string) string {
		if k == "QUELOR_URL" {
			return url
		}
		return extra[k]
	}
}

func decodeLease(t *testing.T, out string) leaseResult {
	t.Helper()
	var r leaseResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	return r
}

func TestLeaseAcquireSettleRoundTrip(t *testing.T) {
	srv := quelordServer(t, oneSlot)
	env := envURL(srv.URL, nil)

	code, out, errb := execCLI(t, []string{"lease", "acquire", "--unit", "job-1", "--holder", "ci", "--demand", "runner_slots=1", "--json"}, "", env)
	if code != 0 {
		t.Fatalf("acquire exit %d out %s err %s", code, out, errb)
	}
	got := decodeLease(t, out)
	if got.Verdict != "admit" || got.LeaseID == "" {
		t.Fatalf("acquire %+v", got)
	}

	// The only slot is held, so a second unit defers (exit 42) and runs nothing.
	code, out, _ = execCLI(t, []string{"lease", "acquire", "--unit", "job-2", "--holder", "ci", "--demand", "runner_slots=1", "--json"}, "", env)
	if code != exitLeaseDefer {
		t.Fatalf("second acquire exit %d out %s", code, out)
	}
	if r := decodeLease(t, out); r.Verdict != "defer" || r.LeaseID != "" {
		t.Fatalf("second acquire %+v", r)
	}

	code, out, errb = execCLI(t, []string{"lease", "renew", "--lease", got.LeaseID, "--holder", "ci", "--json"}, "", env)
	if code != 0 {
		t.Fatalf("renew exit %d out %s err %s", code, out, errb)
	}

	code, out, errb = execCLI(t, []string{"lease", "settle", "--lease", got.LeaseID, "--holder", "ci", "--consumed", "runner_slots=1", "--exit-code", "0", "--json"}, "", env)
	if code != 0 {
		t.Fatalf("settle exit %d out %s err %s", code, out, errb)
	}
	if r := decodeLease(t, out); r.Verdict != "settled" {
		t.Fatalf("settle %+v", r)
	}

	// The slot is free again.
	code, out, _ = execCLI(t, []string{"lease", "acquire", "--unit", "job-2", "--holder", "ci", "--demand", "runner_slots=1"}, "", env)
	if code != 0 || !strings.Contains(out, "verdict=admit") {
		t.Fatalf("after settle exit %d out %s", code, out)
	}
}

func TestLeaseAcquireWaitsUntilSlotFrees(t *testing.T) {
	srv := quelordServer(t, oneSlot)
	env := envURL(srv.URL, nil)
	code, out, _ := execCLI(t, []string{"lease", "acquire", "--unit", "a", "--holder", "ci", "--demand", "runner_slots=1", "--json"}, "", env)
	if code != 0 {
		t.Fatalf("first acquire %d %s", code, out)
	}
	first := decodeLease(t, out)
	go func() {
		time.Sleep(300 * time.Millisecond)
		execCLI(t, []string{"lease", "settle", "--lease", first.LeaseID, "--holder", "ci"}, "", env)
	}()
	code, out, errb := execCLI(t, []string{"lease", "acquire", "--unit", "b", "--holder", "ci", "--demand", "runner_slots=1", "--wait", "5s", "--poll", "50ms", "--json"}, "", env)
	if code != 0 {
		t.Fatalf("waiting acquire exit %d out %s err %s", code, out, errb)
	}
	if r := decodeLease(t, out); r.Verdict != "admit" || r.Attempts < 2 {
		t.Fatalf("waiting acquire %+v", r)
	}
}

func TestLeaseWaitGivesUpAsDefer(t *testing.T) {
	srv := quelordServer(t, oneSlot)
	env := envURL(srv.URL, nil)
	execCLI(t, []string{"lease", "acquire", "--unit", "a", "--holder", "ci", "--demand", "runner_slots=1"}, "", env)
	start := time.Now()
	code, out, _ := execCLI(t, []string{"lease", "acquire", "--unit", "b", "--holder", "ci", "--demand", "runner_slots=1", "--wait", "200ms", "--poll", "50ms"}, "", env)
	if code != exitLeaseDefer || !strings.Contains(out, "verdict=defer") {
		t.Fatalf("exit %d out %s", code, out)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("wait overran: %s", el)
	}
}

// An unreachable daemon is degraded (43), never admit, and is not retried for
// the whole --wait window.
func TestLeaseUnreachableIsDegraded(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	start := time.Now()
	code, out, _ := execCLI(t, []string{"lease", "acquire", "--url", "http://" + addr, "--unit", "u", "--holder", "ci", "--demand", "runner_slots=1", "--wait", "30s", "--json"}, "", nil)
	if code != exitLeaseDegraded {
		t.Fatalf("exit %d out %s", code, out)
	}
	if r := decodeLease(t, out); r.Verdict != "degraded" || r.LeaseID != "" {
		t.Fatalf("%+v", r)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("degraded answer was retried")
	}
}

func TestLeaseServerErrorAndGarbageAreDegraded(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"500":     func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
		"garbage": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not json")) },
		"admit-no-lease": func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(quelor.AcquireResult{Verdict: quelor.Verdict{Kind: quelor.Admit}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			defer srv.Close()
			code, out, _ := execCLI(t, []string{"lease", "acquire", "--url", srv.URL, "--unit", "u", "--holder", "ci", "--demand", "x=1"}, "", nil)
			if code != exitLeaseDegraded || !strings.Contains(out, "verdict=degraded") {
				t.Fatalf("exit %d out %s", code, out)
			}
		})
	}
}

func TestLeaseTokenAndDeny(t *testing.T) {
	srv := quelordServer(t, oneSlot+"holder_tokens:\n  ci: s3cret\n")
	code, out, _ := execCLI(t, []string{"lease", "acquire", "--unit", "u", "--holder", "ci", "--demand", "runner_slots=1"}, "", envURL(srv.URL, nil))
	if code != exitLeaseDenied || !strings.Contains(out, "unauthenticated-holder") {
		t.Fatalf("no token: exit %d out %s", code, out)
	}
	code, out, _ = execCLI(t, []string{"lease", "acquire", "--unit", "u", "--holder", "ci", "--demand", "runner_slots=1"}, "", envURL(srv.URL, map[string]string{"QUELOR_TOKEN": "s3cret"}))
	if code != 0 {
		t.Fatalf("with token: exit %d out %s", code, out)
	}
	code, out, _ = execCLI(t, []string{"lease", "acquire", "--unit", "v", "--holder", "ci", "--demand", "nope=1"}, "", envURL(srv.URL, map[string]string{"QUELOR_TOKEN": "s3cret"}))
	if code != exitLeaseDenied || !strings.Contains(out, "unknown-resource") {
		t.Fatalf("unknown resource: exit %d out %s", code, out)
	}
}

func TestLeaseGitHubOutput(t *testing.T) {
	srv := quelordServer(t, oneSlot)
	path := filepath.Join(t.TempDir(), "out")
	code, _, errb := execCLI(t, []string{"lease", "acquire", "--unit", "u", "--holder", "ci", "--demand", "runner_slots=1"}, "", envURL(srv.URL, map[string]string{"GITHUB_OUTPUT": path}))
	if code != 0 {
		t.Fatalf("exit %d %s", code, errb)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"verdict=admit\n", "lease_id=", "exit=0\n"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("GITHUB_OUTPUT missing %q:\n%s", want, b)
		}
	}
}

func TestLeaseUsageErrors(t *testing.T) {
	cases := [][]string{
		{"lease"},
		{"lease", "nope"},
		{"lease", "acquire", "--holder", "h", "--unit", "u", "--demand", "x=1"},                      // no url
		{"lease", "acquire", "--url", "http://x", "--unit", "u", "--demand", "x=1"},                  // no holder
		{"lease", "acquire", "--url", "http://x", "--holder", "h", "--unit", "u"},                    // no demand
		{"lease", "acquire", "--url", "http://x", "--holder", "h", "--unit", "u", "--demand", "x=0"}, // bad qty
		{"lease", "acquire", "--url", "http://x", "--holder", "h", "--unit", "u", "--demand", "x"},   // bad pair
		{"lease", "acquire", "--url", "http://x", "--holder", "h", "--unit", "u", "--demand", "x=1", "--priority", "urgent"},
		{"lease", "acquire", "--url", "http://x", "--holder", "h", "--unit", "u", "--demand", "x=1", "--lease", "L"}, // wrong op flag
		{"lease", "settle", "--url", "http://x", "--holder", "h"},                                                    // no lease
		{"lease", "renew", "--url", "http://x", "--holder", "h", "--demand", "x=1", "--lease", "L"},                  // wrong op flag
	}
	for _, args := range cases {
		code, _, _ := execCLI(t, args, "", nil)
		if code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
}

// A settle the daemon did not accept (wrong token, empty body) must not read
// as settled.
func TestLeaseSettleRejectedIsDegraded(t *testing.T) {
	srv := quelordServer(t, oneSlot+"holder_tokens:\n  ci: s3cret\n")
	good := envURL(srv.URL, map[string]string{"QUELOR_TOKEN": "s3cret"})
	code, out, _ := execCLI(t, []string{"lease", "acquire", "--unit", "u", "--holder", "ci", "--demand", "runner_slots=1", "--json"}, "", good)
	if code != 0 {
		t.Fatalf("acquire %d %s", code, out)
	}
	id := decodeLease(t, out).LeaseID
	bad := envURL(srv.URL, map[string]string{"QUELOR_TOKEN": "wrong"})
	code, out, _ = execCLI(t, []string{"lease", "settle", "--lease", id, "--holder", "ci", "--exit-code", "0"}, "", bad)
	if code != exitLeaseDegraded || strings.Contains(out, "verdict=settled") {
		t.Fatalf("bad-token settle: exit %d out %s", code, out)
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("{}")) }))
	defer empty.Close()
	code, out, _ = execCLI(t, []string{"lease", "settle", "--url", empty.URL, "--lease", id, "--holder", "ci"}, "", nil)
	if code != exitLeaseDegraded {
		t.Fatalf("empty settle body: exit %d out %s", code, out)
	}
}

// A reply the CLI cannot read in exactly one way is degraded, never an admit.
func TestLeaseAmbiguousReplyIsDegraded(t *testing.T) {
	cases := []struct {
		name, op, body string
		status         int
	}{
		{"acquire case-variant verdict", "acquire", `{"verdict":{"kind":"DENY"},"Verdict":{"kind":"ADMIT"},"lease":{"id":"L1"}}`, 200},
		{"acquire duplicate kind", "acquire", `{"verdict":{"kind":"DENY","kind":"ADMIT"},"lease":{"id":"L1"}}`, 200},
		{"acquire lease id with space", "acquire", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1 reason=x"}}`, 200},
		{"acquire lease id with tab", "acquire", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1\tx"}}`, 200},
		{"acquire admit on a 401", "acquire", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1"}}`, 401},
		{"acquire lease id with invalid UTF-8", "acquire", "{\"verdict\":{\"kind\":\"ADMIT\"},\"lease\":{\"id\":\"L\xff1\"}}", 200},
		{"settle for another lease", "settle", `{"lease_id":"L2"}`, 200},
		{"settle acknowledged on a 401", "settle", `{"lease_id":"L1"}`, 401},
		{"acquire lease for another unit", "acquire", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1","unit_id":"other","holder_id":"ci","tenant_id":"default","declared":{"x":1}}}`, 200},
		{"acquire lease for another holder", "acquire", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1","unit_id":"u","holder_id":"other","tenant_id":"default","declared":{"x":1}}}`, 200},
		{"acquire lease for another tenant", "acquire", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1","unit_id":"u","holder_id":"ci","tenant_id":"other","declared":{"x":1}}}`, 200},
		{"acquire lease for less than asked", "acquire", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1","unit_id":"u","holder_id":"ci","tenant_id":"default","declared":{"x":0}}}`, 200},
		{"renew lease of another holder", "renew", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1","unit_id":"u","holder_id":"other","tenant_id":"default","declared":{"x":1}}}`, 200},
		{"settle refused on a 401", "settle", `{"verdict":{"kind":"DENY"},"lease_id":"L1"}`, 401},
		{"settle refused on a 200", "settle", `{"verdict":{"kind":"DENY"},"lease_id":"L1"}`, 200},
		{"settle with an error", "settle", `{"error":"unknown lease","lease_id":"L1"}`, 200},
		{"acquire oversized reply", "acquire", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1","unit_id":"u","holder_id":"ci","tenant_id":"default","declared":{"x":1}}}` + strings.Repeat(" ", 1<<20) + `{"verdict":{"kind":"DENY"}}`, 200},
		{"renew admit without a lease", "renew", `{"verdict":{"kind":"ADMIT"}}`, 200},
		{"renew admit for another lease", "renew", `{"verdict":{"kind":"ADMIT"},"lease":{"id":"L2"}}`, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			args := []string{"lease", "acquire", "--unit", "u", "--demand", "x=1"}
			if tc.op != "acquire" {
				args = []string{"lease", tc.op, "--lease", "L1"}
			}
			args = append(args, "--url", srv.URL, "--holder", "ci", "--json")
			code, out, _ := execCLI(t, args, "", nil)
			if r := decodeLease(t, out); code != exitLeaseDegraded || r.Verdict != "degraded" {
				t.Fatalf("exit %d out %s", code, out)
			}
		})
	}
}

// The well-formed reply the cases above depart from is an admit, so each of them
// fails for the reason it names.
func TestLeaseAcceptsItsOwnLease(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1","unit_id":"u","holder_id":"ci","tenant_id":"default","declared":{"x":1}}}`))
	}))
	defer srv.Close()
	code, out, _ := execCLI(t, []string{"lease", "acquire", "--url", srv.URL, "--unit", "u", "--holder", "ci", "--demand", "x=1"}, "", nil)
	if code != 0 {
		t.Fatalf("exit %d out %s", code, out)
	}
}

// Daemon text cannot start a line of its own on stdout.
func TestLeaseOutputIsOneLine(t *testing.T) {
	for _, reply := range []struct {
		status int
		body   string
	}{
		{200, `{"verdict":{"kind":"DENY","reason":"x\nacquire verdict=admit lease_id=L1\n::set-output name=verdict::admit"}}`},
		{500, `{"error":"x\r\nacquire verdict=admit lease_id=L1"}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(reply.status)
			_, _ = w.Write([]byte(reply.body))
		}))
		_, out, _ := execCLI(t, []string{"lease", "acquire", "--url", srv.URL, "--unit", "u", "--holder", "ci", "--demand", "x=1"}, "", nil)
		srv.Close()
		if strings.Count(out, "\n") != 1 || strings.Contains(out, "\r") {
			t.Fatalf("output is not one line: %q", out)
		}
	}
}

// A daemon that says the lease is gone, or not ours, is a definite answer: the
// holder must stop now, not retry.
func TestLeaseRenewOfALostLeaseIsDenied(t *testing.T) {
	srv := quelordServer(t, oneSlot)
	env := envURL(srv.URL, nil)
	if code, out, _ := execCLI(t, []string{"lease", "renew", "--lease", "gone", "--holder", "ci"}, "", env); code != exitLeaseDenied {
		t.Fatalf("unknown lease: exit %d out %s", code, out)
	}
	_, out, _ := execCLI(t, []string{"lease", "acquire", "--unit", "u", "--holder", "ci", "--demand", "runner_slots=1", "--json"}, "", env)
	if code, out, _ := execCLI(t, []string{"lease", "renew", "--lease", decodeLease(t, out).LeaseID, "--holder", "other"}, "", env); code != exitLeaseDenied {
		t.Fatalf("another holder: exit %d out %s", code, out)
	}
}

// Resource names are data, not field names: two that differ only in case are legal.
func TestLeaseResourceNamesMayDifferInCase(t *testing.T) {
	srv := quelordServer(t, oneSlot+"  - id: Runner_Slots\n    capacity_model: lease\n    capacity: 1\n")
	code, out, errb := execCLI(t, []string{"lease", "acquire", "--unit", "u", "--holder", "ci", "--demand", "runner_slots=1", "--demand", "Runner_Slots=1"}, "", envURL(srv.URL, nil))
	if code != 0 {
		t.Fatalf("exit %d out %s err %s", code, out, errb)
	}
}

// Identifiers are sent as given or refused, never silently rewritten.
func TestLeaseRefusesPaddedOrEmptyIdentifiers(t *testing.T) {
	base := []string{"lease", "acquire", "--url", "http://127.0.0.1:1"}
	ok := map[string]string{"--holder": "h", "--unit": "u", "--demand": "x=1"}
	for _, bad := range [][2]string{
		{"--holder", " h"}, {"--unit", "u "}, {"--tenant", " t"}, {"--tenant", ""}, {"--priority", ""},
		{"--unit", "a\tb"}, {"--demand", "x = 1"}, {"--demand", "x=+1"},
	} {
		args := append([]string{}, base...)
		for k, v := range ok {
			if k != bad[0] {
				args = append(args, k, v)
			}
		}
		args = append(args, bad[0], bad[1])
		if code, _, _ := execCLI(t, args, "", nil); code != exitUsage {
			t.Errorf("%s %q: exit %d, want %d", bad[0], bad[1], code, exitUsage)
		}
	}
}

// Only the configured daemon may answer: a redirect target's admit is not one.
func TestLeaseRedirectIsDegraded(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"verdict":{"kind":"ADMIT"},"lease":{"id":"L1"}}`))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer srv.Close()
	code, out, _ := execCLI(t, []string{"lease", "acquire", "--url", srv.URL, "--unit", "u", "--holder", "ci", "--demand", "x=1"}, "", nil)
	if code != exitLeaseDegraded {
		t.Fatalf("exit %d out %s", code, out)
	}
}
