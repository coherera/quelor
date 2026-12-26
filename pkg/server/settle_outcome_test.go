package server_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/coherera/quelor/pkg/quelor"
	"github.com/coherera/quelor/pkg/server"
)

func TestSettleHTTPOutcomeAndCircuitProbe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields string
		closes bool
	}{
		{"omitted", "", false},
		{"null", `,"outcome":null`, false},
		{"empty", `,"outcome":{}`, false},
		{"log only", `,"outcome":{"log":"probe output"}`, false},
		{"zero exit code", `,"outcome":{"exit_code":0}`, true},
		{"HTTP status", `,"outcome":{"http_status":200}`, true},
		{"explicit timeout flag", `,"outcome":{"timed_out":false}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := startEngine(t, server.Config{
				Resources: mustManifests(t, "- id: upstream\n  capacity_model: circuit\n  capacity: 2\n  failure_threshold: 1\n  open_for: 1m\n"),
			})
			h := server.New(eng, server.Options{})
			if err := eng.Observe(context.Background(), quelor.Observation{
				Resource: "upstream", HTTPStatus: http.StatusServiceUnavailable,
			}); err != nil {
				t.Fatal(err)
			}
			acquire := func(unit string, want quelor.VerdictKind) *quelor.Lease {
				t.Helper()
				res := doReq(h, http.MethodPost, "/v1/lease/acquire", "", acquireBody(quelor.Envelope{
					UnitID: unit, TenantID: "ten", HolderID: "ci",
					Demands: map[string]int64{"upstream": 1},
				}))
				got := decodeBody[quelor.AcquireResult](t, res)
				if got.Verdict.Kind != want {
					t.Fatalf("acquire %s: got %s, want %s (%s)", unit, got.Verdict.Kind, want, res.Body)
				}
				return got.Lease
			}
			acquire("open", quelor.Defer)
			eng.Advance(time.Now().Add(2 * time.Minute))
			probe := acquire("probe", quelor.Admit)
			acquire("during-probe", quelor.Defer)
			body := fmt.Sprintf(`{"lease_id":%q,"holder_id":"ci"%s}`, probe.ID, tc.fields)
			res := doReq(h, http.MethodPost, "/v1/lease/settle", "", body)
			if res.Code != http.StatusOK {
				t.Fatalf("settle: %d %s", res.Code, res.Body)
			}
			acquire("next", quelor.Admit)
			want := quelor.Defer
			if tc.closes {
				want = quelor.Admit
			}
			acquire("alongside-next", want)
		})
	}
}
