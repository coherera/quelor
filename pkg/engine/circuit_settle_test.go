package engine

import (
	"context"
	"testing"
	"time"

	"github.com/coherera/quelor/pkg/quelor"
	"github.com/coherera/quelor/pkg/resource"
)

// refused is a call the dependency never answered: no HTTP status.
var refused = &quelor.ExecutionOutcome{ExitCode: 1, Log: "dial tcp 192.0.2.10:443: connect: connection refused"}

func circuitEngine(t *testing.T, threshold int) (*Engine, *testClock) {
	t.Helper()
	clk := baseClock()
	m := manifest("up", resource.ModelCircuit, 1, resource.UnknownHoldCursor)
	m.FailureThreshold = threshold
	e, _, _ := newTestEngine(t, clk, []resource.Manifest{m}, nil, nil)
	return e, clk
}

// halfOpen trips the circuit and waits until it admits a probe.
func halfOpen(t *testing.T) *Engine {
	t.Helper()
	e, clk := circuitEngine(t, 1)
	if err := e.Observe(context.Background(), quelor.Observation{Resource: "up", HTTPStatus: 503}); err != nil {
		t.Fatal(err)
	}
	clk.t = clk.t.Add(time.Minute)
	_ = e.Advance(clk.t)
	wantCircuit(t, e, modeHalfOpen)
	return e
}

func wantCircuit(t *testing.T, e *Engine, want circuitMode) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if got := e.res["up"].circ; got != want {
		t.Fatalf("circuit mode %d, want %d", got, want)
	}
}

func upWork(unit string) quelor.Envelope {
	return work(unit, "h1", map[string]int64{"up": 1}, "")
}

func settleWith(t *testing.T, e *Engine, l quelor.Lease, o *quelor.ExecutionOutcome, obs ...quelor.Observation) {
	t.Helper()
	if _, err := e.SettleLease(context.Background(), quelor.SettleRequest{
		LeaseID: l.ID, HolderID: "h1", Outcome: o, Observations: obs,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCircuitCountsCallsWithoutStatus(t *testing.T) {
	t.Run("one failure per settle", func(t *testing.T) {
		e, _ := circuitEngine(t, 2)
		settleWith(t, e, acquireLease(t, e, upWork("a"), ""), refused)
		wantCircuit(t, e, modeClosed)
		settleWith(t, e, acquireLease(t, e, upWork("b"), ""), refused)
		wantCircuit(t, e, modeOpen)
	})
	t.Run("a status is not counted twice", func(t *testing.T) {
		e, _ := circuitEngine(t, 2)
		settleWith(t, e, acquireLease(t, e, upWork("a"), ""), &quelor.ExecutionOutcome{ExitCode: 1, HTTPStatus: 503})
		wantCircuit(t, e, modeClosed)
	})
	t.Run("a 4xx is an answer, even when the job failed", func(t *testing.T) {
		e, _ := circuitEngine(t, 1)
		settleWith(t, e, acquireLease(t, e, upWork("a"), ""), &quelor.ExecutionOutcome{ExitCode: 1, HTTPStatus: 404})
		wantCircuit(t, e, modeClosed)
	})
	t.Run("a defect in the job is not the dependency's failure", func(t *testing.T) {
		e, _ := circuitEngine(t, 1)
		settleWith(t, e, acquireLease(t, e, upWork("a"), ""), &quelor.ExecutionOutcome{ExitCode: 1, Log: "--- FAIL: TestAdd\n"})
		wantCircuit(t, e, modeClosed)
	})
}

func TestCircuitFailedProbeReopens(t *testing.T) {
	tests := []struct {
		name    string
		outcome quelor.ExecutionOutcome
		obs     []quelor.Observation
		want    circuitMode
	}{
		{name: "resource exhausted", outcome: quelor.ExecutionOutcome{ExitCode: 1, Log: "API rate limit exceeded"}, want: modeOpen},
		{name: "timed out", outcome: quelor.ExecutionOutcome{ExitCode: 1, TimedOut: true}, want: modeOpen},
		{name: "dependency unavailable", outcome: *refused, want: modeOpen},
		{name: "unknown failure with a 4xx status", outcome: quelor.ExecutionOutcome{ExitCode: 1, HTTPStatus: 404}, want: modeOpen},
		{name: "failure with a 200 observation", outcome: *refused, obs: []quelor.Observation{{Resource: "up", HTTPStatus: 200}}, want: modeOpen},
		{name: "success", outcome: quelor.ExecutionOutcome{}, want: modeClosed},
		{name: "success with a status", outcome: quelor.ExecutionOutcome{HTTPStatus: 200}, want: modeClosed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := halfOpen(t)
			settleWith(t, e, acquireLease(t, e, upWork("probe"), ""), &tt.outcome, tt.obs...)
			wantCircuit(t, e, tt.want)
		})
	}
}

func TestCircuitProbeWithoutOutcome(t *testing.T) {
	up := quelor.Observation{Resource: "up", HTTPStatus: 200}
	down := quelor.Observation{Resource: "up", HTTPStatus: 503}
	tests := []struct {
		name       string
		superseded bool
		obs        []quelor.Observation
		want       circuitMode
	}{
		{name: "nothing reported", want: modeHalfOpen},
		{name: "observed 200", obs: []quelor.Observation{up}, want: modeClosed},
		{name: "observed 503", obs: []quelor.Observation{down}, want: modeOpen},
		{name: "superseded, observed 200", superseded: true, obs: []quelor.Observation{up}, want: modeClosed},
		{name: "superseded, observed 503", superseded: true, obs: []quelor.Observation{down}, want: modeOpen},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := halfOpen(t)
			probe := acquireLease(t, e, upWork("probe"), "")
			e.mu.Lock()
			e.leases[probe.ID].superseded = tt.superseded
			e.mu.Unlock()
			settleWith(t, e, probe, nil, tt.obs...)
			wantCircuit(t, e, tt.want)
			if tt.want == modeHalfOpen {
				// The slot is free again for the next probe.
				acquireLease(t, e, upWork("next"), "")
			}
		})
	}
}

func TestCircuitSupersededProbeIsNeutral(t *testing.T) {
	for name, outcome := range map[string]*quelor.ExecutionOutcome{
		"refused":    refused,
		"503":        {ExitCode: 1, HTTPStatus: 503},
		"success":    {},
		"no outcome": nil,
		"cancelled":  {ExitCode: 1, Log: "Error: The operation was canceled."},
	} {
		t.Run(name, func(t *testing.T) {
			e := halfOpen(t)
			probe := acquireLease(t, e, upWork("probe"), "")
			e.mu.Lock()
			e.leases[probe.ID].superseded = true
			e.mu.Unlock()
			settleWith(t, e, probe, outcome)
			wantCircuit(t, e, modeHalfOpen)
			// The slot is free again for the next probe.
			acquireLease(t, e, upWork("next"), "")
		})
	}
}
