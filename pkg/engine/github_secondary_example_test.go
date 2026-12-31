package engine

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/coherera/quelor/pkg/quelor"
	"github.com/coherera/quelor/pkg/resource"
)

func TestGitHubSecondaryExampleRetryAfter(t *testing.T) {
	ms, err := resource.LoadManifestFile(filepath.Join("..", "..", "examples", "manifests", "github-secondary.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	clk := baseClock()
	e, _, _ := newTestEngine(t, clk, ms, nil, nil)
	ctx := context.Background()

	acquire := func(unit string, want quelor.VerdictKind) {
		t.Helper()
		got, err := e.AcquireLease(ctx, quelor.AcquireRequest{
			Envelope: work(unit, "h1", map[string]int64{
				"github_concurrent":  1,
				"github_rest_points": 1,
			}, ""),
		})
		if err != nil || got.Verdict.Kind != want || (got.Lease != nil) != (want == quelor.Admit) {
			t.Fatalf("acquire %s: %+v, %v; want %s", unit, got, err, want)
		}
	}
	acquire("before-observation", quelor.Admit)

	const delay = 5 * time.Second
	if err := e.Observe(ctx, quelor.Observation{
		Resource: "github_rest_points", HTTPStatus: 429, RetryAfter: delay,
	}); err != nil {
		t.Fatal(err)
	}
	acquire("immediately-after-429", quelor.Defer)
	clk.t = clk.t.Add(delay - time.Nanosecond)
	e.Advance(clk.t)
	acquire("just-before-expiry", quelor.Defer)
	clk.t = clk.t.Add(time.Nanosecond)
	e.Advance(clk.t)
	acquire("at-expiry", quelor.Admit)
}
