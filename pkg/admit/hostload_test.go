package admit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeLoadavg(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "loadavg")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHostLoadRead(t *testing.T) {
	cases := []struct {
		name      string
		loadavg   string
		perCore   float64
		limit     int64
		remaining int64
	}{
		{"idle", "0.00 0.01 0.05 1/512 4242\n", 0, 10, 10},
		{"rounds down", "3.20 9.00 9.00 4/512 4242\n", 0, 10, 6},
		{"at the limit", "10.00 1.00 1.00 9/512 4242\n", 0, 10, 0},
		{"over the limit", "40.50 1.00 1.00 9/512 4242\n", 0, 10, 0},
		{"configured limit", "3.20 9.00 9.00 4/512 4242\n", 5, 20, 16},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := HostLoad{Path: fakeLoadavg(t, tc.loadavg), Cores: 4, MaxLoadPerCore: tc.perCore}
			got, err := h.Read()
			if err != nil {
				t.Fatal(err)
			}
			want := Reading{Resource: ResourceHostLoad, Limit: tc.limit, Remaining: tc.remaining}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestHostLoadUnknownIsNeverAdmitted(t *testing.T) {
	paths := map[string]string{
		"missing file": filepath.Join(t.TempDir(), "absent"),
		"empty":        fakeLoadavg(t, "\n"),
		"not a number": fakeLoadavg(t, "busy 0.1 0.1\n"),
		"NaN":          fakeLoadavg(t, "NaN 0.1 0.1\n"),
		"infinite":     fakeLoadavg(t, "-Inf 0.1 0.1\n"),
		"negative":     fakeLoadavg(t, "-1.0 0.1 0.1\n"),
		"hexadecimal":  fakeLoadavg(t, "0x0p0 0.1 0.1 1/512 4242\n"),
		"one number":   fakeLoadavg(t, "0.00\n"),
		"bad third":    fakeLoadavg(t, "0.00 0.01 busy 1/512 4242\n"),
		"out of range": fakeLoadavg(t, strings.Repeat("9", 400)+".0 0.1 0.1\n"),
	}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			r, err := HostLoad{Path: path, Cores: 4}.Read()
			for _, optional := range []bool{false, true} {
				res := Decide(r, err, 1, optional)
				if res.Verdict != verdictDegraded || res.Exit != exitDegraded || res.known {
					t.Fatalf("optional=%v: %+v", optional, res)
				}
				if !strings.HasPrefix(res.Reason, "host load read failed: ") {
					t.Fatalf("reason = %q", res.Reason)
				}
			}
		})
	}
}

func TestDecideHostLoadDeferHasNoReset(t *testing.T) {
	res := Decide(Reading{Resource: ResourceHostLoad, Limit: 10, Remaining: 0}, nil, 1, true)
	if res.Verdict != verdictDefer || res.Exit != exitDefer || res.Reason != "remaining 0 < need 1" {
		t.Fatalf("%+v", res)
	}
}

func TestParseHostLoadConfig(t *testing.T) {
	good := map[string]float64{
		"host_load:\n":                           0,
		"host_load:\n  max_load_per_core: 1.5\n": 1.5,
		"---\nhost_load:\n":                      0,
	}
	for in, want := range good {
		got, err := ParseHostLoadConfig([]byte(in))
		if err != nil || got.MaxLoadPerCore != want {
			t.Errorf("%q: got %+v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{
		"",
		"# only a comment\n",
		"host_load:\n---\nhost_load:\n  max_load_per_core: 1\n",
		"host_load:\n---\nhost_load: [\n",
		"host_load:\n  max_load_per_core: 0\n",
		"host_load:\n  max_load_per_core: -1\n",
		"host_load:\n  max_load_per_core: .nan\n",
		"host_load:\n  max_load_per_core: .inf\n",
		"host_load:\n  max_load_per_cpu: 2\n",
		"host_load: [\n",
	} {
		if got, err := ParseHostLoadConfig([]byte(in)); err == nil {
			t.Errorf("%q: accepted as %+v", in, got)
		}
	}
}
