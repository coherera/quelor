package resource

import (
	"path/filepath"
	"testing"
	"time"
)

func TestGitHubSecondaryExampleManifest(t *testing.T) {
	ms, err := LoadManifestFile(filepath.Join("..", "..", "examples", "manifests", "github-secondary.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	type spec struct {
		model    CapacityModel
		capacity int64
		window   Duration
	}
	want := map[string]spec{
		"github_concurrent":  {ModelLease, 100, 0},
		"github_rest_points": {ModelGCRA, 900, Duration(time.Minute)},
	}
	if len(ms) != len(want) {
		t.Fatalf("got %d resources, want %d", len(ms), len(want))
	}
	for _, m := range ms {
		w, ok := want[m.ID]
		if !ok || (spec{m.CapacityModel, m.Capacity, m.Window}) != w {
			t.Fatalf("unexpected GitHub secondary resource: %+v", m)
		}
		delete(want, m.ID)
	}
}
