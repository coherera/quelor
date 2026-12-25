package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/coherera/quelor/pkg/quelor"
	"github.com/coherera/quelor/pkg/resource"
	"github.com/coherera/quelor/pkg/trace"
)

// lockProbe is a trace writer that notes the ops written while e.mu was held.
type lockProbe struct {
	trace.MemoryWriter
	e      *Engine
	locked []trace.Op
}

func (p *lockProbe) Write(rec trace.Record) error {
	if p.e.mu.TryLock() {
		p.e.mu.Unlock()
	} else {
		p.locked = append(p.locked, rec.Op)
	}
	return p.MemoryWriter.Write(rec)
}

func TestTraceIsWrittenWithoutEngineLock(t *testing.T) {
	ctx := context.Background()
	clk := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	probe := &lockProbe{}
	e, _, _ := newTestEngine(t, clk, []resource.Manifest{
		manifest("api", resource.ModelLease, 2, resource.UnknownHoldCursor),
	}, nil, func(c *Config) { c.Trace = probe })
	probe.e = e

	demand := map[string]int64{"api": 1}
	a := acquireLease(t, e, work("a", "h", demand, quelor.PriorityChange), "")
	acquireLease(t, e, work("b", "h", demand, quelor.PriorityChange), "")
	if _, err := e.AcquireLease(ctx, quelor.AcquireRequest{Envelope: work("c", "h", demand, quelor.PriorityChange)}); err != nil {
		t.Fatalf("refused acquire: %v", err)
	}
	if _, err := e.RenewLease(ctx, quelor.RenewRequest{LeaseID: a.ID, HolderID: "h"}); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if _, err := e.RenewLease(ctx, quelor.RenewRequest{LeaseID: a.ID, HolderID: "h", Delta: demand}); err != nil {
		t.Fatalf("refused renew: %v", err)
	}
	if err := e.Observe(ctx, quelor.Observation{Resource: "api", HTTPStatus: 200}); err != nil {
		t.Fatalf("observe: %v", err)
	}
	if _, err := e.SettleLease(ctx, quelor.SettleRequest{LeaseID: a.ID, HolderID: "h", Outcome: &quelor.ExecutionOutcome{ExitCode: 1}}); err != nil {
		t.Fatalf("settle: %v", err)
	}
	e.Advance(clk.Now().Add(time.Hour))

	want := []trace.Op{
		trace.OpAcquire, trace.OpAcquire, trace.OpAcquire, trace.OpRenew,
		trace.OpRenew, trace.OpObserve, trace.OpSettle, trace.OpExpire,
	}
	recs := probe.Records()
	if len(recs) != len(want) {
		t.Fatalf("records = %d, want %d", len(recs), len(want))
	}
	for i, rec := range recs {
		if rec.Op != want[i] {
			t.Errorf("record %d op = %s, want %s", i, rec.Op, want[i])
		}
		if rec.Envelope != nil && rec.EnvelopeHash != trace.HashEnvelope(*rec.Envelope) {
			t.Errorf("record %d (%s) has envelope hash %q", i, rec.Op, rec.EnvelopeHash)
		}
	}
	if len(probe.locked) > 0 {
		t.Errorf("written with the engine lock held: %v", probe.locked)
	}
}

// scribbler changes the envelope and lease maps of every record it is given.
type scribbler struct{}

func (scribbler) Write(rec trace.Record) error {
	if rec.Envelope != nil {
		clear(rec.Envelope.Demands)
	}
	clear(rec.Declared)
	clear(rec.Consumed)
	return nil
}

func (scribbler) Close() error { return nil }

func TestTraceRecordsDoNotShareEngineState(t *testing.T) {
	ctx := context.Background()
	clk := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	e, _, _ := newTestEngine(t, clk, []resource.Manifest{
		manifest("api", resource.ModelLease, 2, resource.UnknownHoldCursor),
	}, nil, func(c *Config) { c.Trace = scribbler{} })

	l := acquireLease(t, e, work("a", "h", map[string]int64{"api": 1}, quelor.PriorityChange), "")
	check := func(after string) {
		t.Helper()
		rec := e.leases[l.ID]
		if rec.env.Demands["api"] != 1 || rec.lease.Declared["api"] != 1 {
			t.Fatalf("after %s: demands %v, declared %v", after, rec.env.Demands, rec.lease.Declared)
		}
	}
	check("acquire")
	if _, err := e.RenewLease(ctx, quelor.RenewRequest{LeaseID: l.ID, HolderID: "h"}); err != nil {
		t.Fatalf("renew: %v", err)
	}
	check("renew")
	if _, err := e.SettleLease(ctx, quelor.SettleRequest{LeaseID: l.ID, HolderID: "h"}); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if got := e.settled[l.ID]; got.Declared["api"] != 1 || got.Consumed["api"] != 1 {
		t.Fatalf("after settle: %+v", got)
	}
}

func TestSettleOutcomeWithoutConfiguredClassifier(t *testing.T) {
	clk := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	e, _, _ := newTestEngine(t, clk, []resource.Manifest{
		manifest("api", resource.ModelLease, 1, resource.UnknownHoldCursor),
	}, nil, func(c *Config) { c.Classifier = nil })
	l := acquireLease(t, e, work("a", "h", map[string]int64{"api": 1}, quelor.PriorityChange), "")
	res, err := e.SettleLease(context.Background(), quelor.SettleRequest{
		LeaseID: l.ID, HolderID: "h", Outcome: &quelor.ExecutionOutcome{HTTPStatus: 429},
	})
	if err != nil || res.Class != quelor.ResourceExhausted {
		t.Fatalf("class %q, err %v", res.Class, err)
	}
}

// failingWriter refuses every record.
type failingWriter struct{}

func (failingWriter) Write(trace.Record) error { return errors.New("disk full") }

func (failingWriter) Close() error { return nil }

func TestTraceWriteErrorsAreCounted(t *testing.T) {
	clk := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	e, _, _ := newTestEngine(t, clk, []resource.Manifest{
		manifest("api", resource.ModelLease, 1, resource.UnknownHoldCursor),
	}, nil, func(c *Config) { c.Trace = failingWriter{} })
	l := acquireLease(t, e, work("a", "h", map[string]int64{"api": 1}, quelor.PriorityChange), "")
	if _, err := e.SettleLease(context.Background(), quelor.SettleRequest{LeaseID: l.ID, HolderID: "h"}); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if got := e.Stats().TraceErrors; got != 2 {
		t.Fatalf("trace errors = %d, want 2", got)
	}
}

// TestParallelCallsWriteWholeTraces runs the file and memory writers from many
// goroutines at once. CI runs it with the race detector.
func TestParallelCallsWriteWholeTraces(t *testing.T) {
	const workers, rounds = 16, 25
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "trace.jsonl")
	file, err := trace.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mem := &trace.MemoryWriter{}
	clk := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	e, _, _ := newTestEngine(t, clk, []resource.Manifest{
		manifest("api", resource.ModelLease, workers, resource.UnknownHoldCursor),
	}, nil, func(c *Config) { c.Trace = trace.Multi(file, mem) })

	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			holder := fmt.Sprintf("h%d", w)
			for r := range rounds {
				env := work(fmt.Sprintf("u%d-%d", w, r), holder, map[string]int64{"api": 1}, quelor.PriorityChange)
				res, err := e.AcquireLease(ctx, quelor.AcquireRequest{Envelope: env})
				if err != nil || res.Lease == nil {
					t.Errorf("acquire %s: %+v, %v", env.UnitID, res.Verdict, err)
					return
				}
				if _, err := e.SettleLease(ctx, quelor.SettleRequest{LeaseID: res.Lease.ID, HolderID: holder}); err != nil {
					t.Errorf("settle %s: %v", env.UnitID, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fromFile, err := trace.ReadAll(f)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	for name, recs := range map[string][]trace.Record{"file": fromFile, "memory": mem.Records()} {
		ops := map[trace.Op]int{}
		for _, rec := range recs {
			ops[rec.Op]++
		}
		if ops[trace.OpAcquire] != workers*rounds || ops[trace.OpSettle] != workers*rounds {
			t.Errorf("%s writer has %v, want %d of each", name, ops, workers*rounds)
		}
	}
	if got := e.Stats().TraceErrors; got != 0 {
		t.Errorf("trace errors = %d", got)
	}
}
