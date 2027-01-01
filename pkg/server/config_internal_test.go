package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHolderTokensFileOverridesMapInternal(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "holders.yaml")
	if err := os.WriteFile(p, []byte("alice: file-token\nbob: file-bob\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		HolderTokens:     map[string]string{"alice": "map-token", "carol": "map-carol"},
		HolderTokensFile: p,
	}
	got, err := cfg.holderTokens()
	if err != nil {
		t.Fatal(err)
	}
	if got["alice"] != "file-token" {
		t.Fatalf("file did not override map: %v", got)
	}
	if got["carol"] != "map-carol" {
		t.Fatalf("map entry missing: %v", got)
	}
	if got["bob"] != "file-bob" {
		t.Fatalf("file entry missing: %v", got)
	}
}

func TestHolderTokensFileMissingInternal(t *testing.T) {
	cfg := Config{HolderTokensFile: filepath.Join(t.TempDir(), "does-not-exist.yaml")}
	if _, err := cfg.holderTokens(); err == nil {
		t.Fatal("expected an error for a missing holder_tokens_file")
	}
}

func TestHolderTokensFileBadYAMLInternal(t *testing.T) {
	p := filepath.Join(t.TempDir(), "holders.yaml")
	if err := os.WriteFile(p, []byte("alice: [unclosed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{HolderTokensFile: p}
	if _, err := cfg.holderTokens(); err == nil {
		t.Fatal("expected an error for invalid holder_tokens_file YAML")
	}
}

func TestHolderTokensEnvUnsetInternal(t *testing.T) {
	const name = "QUELOR_TEST_HOLDER_TOKENS_UNSET"
	os.Unsetenv(name)
	cfg := Config{HolderTokensEnv: name}
	if _, err := cfg.holderTokens(); err == nil {
		t.Fatal("expected an error for an unset holder_tokens_env")
	}
}

func TestHolderTokensEnvNoEntriesInternal(t *testing.T) {
	const name = "QUELOR_TEST_HOLDER_TOKENS_EMPTY"
	t.Setenv(name, "{}")
	cfg := Config{HolderTokensEnv: name}
	if _, err := cfg.holderTokens(); err == nil {
		t.Fatal("expected an error for a holder_tokens_env with no entries")
	}
}

func TestHolderTokensSourcesFailClosedInternal(t *testing.T) {
	const name = "QUELOR_TEST_HOLDER_TOKENS"
	const secret = "s3cret-value"
	for label, tc := range map[string]struct{ file, env string }{
		"empty file":            {file: "# nothing here\n"},
		"file, empty token":     {file: "alice: " + secret + "\nbob: \"\"\n"},
		"file, not a map":       {file: "- " + secret + "\n"},
		"file, one bare string": {file: secret + "\n"},
		"env, empty token":      {env: "alice:" + secret + ",bob:"},
		"env, no separator":     {env: "alice:a," + secret},
		"env, broken JSON":      {env: `{"alice":"` + secret + `"`},
		"env, JSON empty token": {env: `{"alice":""}`},
	} {
		t.Run(label, func(t *testing.T) {
			var cfg Config
			if tc.file != "" {
				cfg.HolderTokensFile = filepath.Join(t.TempDir(), "holders.yaml")
				if err := os.WriteFile(cfg.HolderTokensFile, []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				cfg.HolderTokensEnv = name
				t.Setenv(name, tc.env)
			}
			_, err := cfg.Build()
			if err == nil {
				t.Fatal("Build accepted a token source it cannot use")
			}
			if strings.Contains(err.Error(), secret[:6]) {
				t.Fatalf("the error quotes a token: %v", err)
			}
			if !cfg.AuthEnabled() {
				t.Fatal("AuthEnabled is false although a token source is configured")
			}
		})
	}
}

func TestHolderTokensEnvOverridesFileInternal(t *testing.T) {
	const name = "QUELOR_TEST_HOLDER_TOKENS"
	p := filepath.Join(t.TempDir(), "holders.yaml")
	if err := os.WriteFile(p, []byte("alice: file-alice\nbob: file-bob\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"alice:env:with:colons", `{"alice":"env:with:colons"}`} {
		t.Setenv(name, env)
		got, err := Config{HolderTokensFile: p, HolderTokensEnv: name}.holderTokens()
		if err != nil {
			t.Fatal(err)
		}
		if got["alice"] != "env:with:colons" || got["bob"] != "file-bob" {
			t.Fatalf("env %q: wrong precedence", env)
		}
	}
}

// An empty token in the config file must not turn authentication off.
func TestHolderTokensEmptyMapEntryKeepsAuthInternal(t *testing.T) {
	got, err := Config{HolderTokens: map[string]string{"alice": ""}}.holderTokens()
	if err != nil || len(got) != 1 {
		t.Fatalf("got %d entries, err %v; want the entry kept", len(got), err)
	}
}
