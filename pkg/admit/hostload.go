package admit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ResourceHostLoad is this machine's load average measured against its cores.
// One unit is one point of load, roughly one busy process.
const ResourceHostLoad = "host_load"

// DefaultLoadavgPath is where Linux reports the load average.
const DefaultLoadavgPath = "/proc/loadavg"

// DefaultMaxLoadPerCore is the limit used when none is configured.
const DefaultMaxLoadPerCore = 2.5

// HostLoad reads the host_load resource. Zero fields take their defaults:
// DefaultLoadavgPath, runtime.NumCPU and DefaultMaxLoadPerCore.
type HostLoad struct {
	Path           string
	Cores          int
	MaxLoadPerCore float64
}

// ParseHostLoadConfig reads max_load_per_core from the host_load section of a
// YAML config. A missing value keeps the default. An empty file, an unknown
// field and anything after the first YAML document are errors.
func ParseHostLoadConfig(b []byte) (HostLoad, error) {
	var cfg struct {
		HostLoad struct {
			MaxLoadPerCore *float64 `yaml:"max_load_per_core"`
		} `yaml:"host_load"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return HostLoad{}, errors.New("the file is empty")
		}
		return HostLoad{}, err
	}
	var rest yaml.Node
	if err := dec.Decode(&rest); !errors.Is(err, io.EOF) {
		return HostLoad{}, errors.New("only one YAML document is allowed")
	}
	limit := cfg.HostLoad.MaxLoadPerCore
	if limit == nil {
		return HostLoad{}, nil
	}
	if !(*limit > 0) || math.IsInf(*limit, 0) {
		return HostLoad{}, errors.New("host_load: max_load_per_core must be a number above 0")
	}
	return HostLoad{MaxLoadPerCore: *limit}, nil
}

// loadavgLine matches a line that starts with the 1, 5 and 15 minute averages.
var loadavgLine = regexp.MustCompile(`^([0-9]+\.[0-9]+) [0-9]+\.[0-9]+ [0-9]+\.[0-9]+(\s|$)`)

// Read compares the 1-minute load average with the limit for this machine.
// Remaining is the whole units of load left below the limit, never negative.
// Any error means the load is unknown.
func (h HostLoad) Read() (Reading, error) {
	out := Reading{Resource: ResourceHostLoad}
	path := h.Path
	if path == "" {
		path = DefaultLoadavgPath
	}
	cores := h.Cores
	if cores <= 0 {
		cores = runtime.NumCPU()
	}
	perCore := h.MaxLoadPerCore
	if perCore == 0 {
		perCore = DefaultMaxLoadPerCore
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	line, _, _ := strings.Cut(string(b), "\n")
	match := loadavgLine.FindStringSubmatch(line)
	if match == nil {
		return out, fmt.Errorf("%s: %.40q is not a load average", path, line)
	}
	load, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return out, fmt.Errorf("%s: %w", path, err)
	}
	limit := perCore * float64(cores)
	out.Limit = wholeUnits(limit)
	out.Remaining = wholeUnits(limit - load)
	return out, nil
}

// wholeUnits rounds down to a count that fits in an int64.
func wholeUnits(v float64) int64 {
	return int64(math.Floor(min(max(v, 0), 1<<53)))
}
