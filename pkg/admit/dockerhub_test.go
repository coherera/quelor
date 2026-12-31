package admit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	testDockerHubUser  = "leak-canary-user"
	testDockerHubToken = "dckr_pat_leak_canary_secret"
)

func dhTokenOK(token string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"` + token + `"}`))
	}
}

func dhRegistryOK(header map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for k, v := range header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(http.StatusOK)
	}
}

func dhReader(t *testing.T, token, registry http.HandlerFunc) *DockerHubReader {
	t.Helper()
	ts := httptest.NewServer(token)
	t.Cleanup(ts.Close)
	rs := httptest.NewServer(registry)
	t.Cleanup(rs.Close)
	return &DockerHubReader{AuthURL: ts.URL, RegistryURL: rs.URL, HTTP: ts.Client()}
}

const dhRefusedURL = "http://127.0.0.1:1"

func TestDockerHubReadAnonymous(t *testing.T) {
	var gotMethod, gotAuth, gotService, gotScope, gotBearer, gotAccept string
	r := dhReader(t,
		func(w http.ResponseWriter, req *http.Request) {
			gotMethod = req.Method
			gotAuth = req.Header.Get("Authorization")
			gotService = req.URL.Query().Get("service")
			gotScope = req.URL.Query().Get("scope")
			dhTokenOK("registry-token")(w, req)
		},
		func(w http.ResponseWriter, req *http.Request) {
			gotBearer = req.Header.Get("Authorization")
			gotAccept = req.Header.Get("Accept")
			if req.Method != http.MethodHead {
				t.Errorf("registry method = %s, want HEAD", req.Method)
			}
			dhRegistryOK(map[string]string{
				"ratelimit-limit":     "100;w=21600",
				"ratelimit-remaining": "73;w=21600",
			})(w, req)
		})

	got, err := r.Read(context.Background(), ResourceDockerHubPulls)
	if err != nil {
		t.Fatal(err)
	}
	if got.Resource != ResourceDockerHubPulls || got.Limit != 100 || got.Remaining != 73 {
		t.Fatalf("got %+v", got)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("token method = %s, want GET", gotMethod)
	}
	if gotAuth != "" {
		t.Errorf("anonymous read sent Authorization %q", gotAuth)
	}
	if gotService != dockerHubService || gotScope != dockerHubScope {
		t.Errorf("service=%q scope=%q", gotService, gotScope)
	}
	if gotBearer != "Bearer registry-token" {
		t.Errorf("registry Authorization = %q", gotBearer)
	}
	if !strings.Contains(gotAccept, "manifest") {
		t.Errorf("registry Accept = %q", gotAccept)
	}
}

func TestDockerHubReadAuthenticated(t *testing.T) {
	var gotUser, gotPass string
	var ok bool
	r := dhReader(t,
		func(w http.ResponseWriter, req *http.Request) {
			gotUser, gotPass, ok = req.BasicAuth()
			dhTokenOK("registry-token")(w, req)
		},
		dhRegistryOK(map[string]string{"ratelimit-remaining": "9"}))
	r.Username = "  " + testDockerHubUser + "  "
	r.Token = "  " + testDockerHubToken + "  "

	got, err := r.Read(context.Background(), ResourceDockerHubPulls)
	if err != nil {
		t.Fatal(err)
	}
	if got.Remaining != 9 {
		t.Fatalf("remaining = %d, want 9", got.Remaining)
	}
	if !ok || gotUser != testDockerHubUser || gotPass != testDockerHubToken {
		t.Fatalf("basic auth ok=%v user=%q", ok, gotUser)
	}
}

func TestDockerHubReadAccessTokenFallback(t *testing.T) {
	var gotBearer string
	r := dhReader(t,
		func(w http.ResponseWriter, req *http.Request) {
			_, _ = w.Write([]byte(`{"access_token":"fallback-token"}`))
		},
		func(w http.ResponseWriter, req *http.Request) {
			gotBearer = req.Header.Get("Authorization")
			dhRegistryOK(map[string]string{"ratelimit-remaining": "1"})(w, req)
		})

	if _, err := r.Read(context.Background(), ResourceDockerHubPulls); err != nil {
		t.Fatal(err)
	}
	if gotBearer != "Bearer fallback-token" {
		t.Fatalf("registry Authorization = %q", gotBearer)
	}
}

func TestDockerHubReadMissingLimitHeaderIsStillKnown(t *testing.T) {
	r := dhReader(t, dhTokenOK("tok"), dhRegistryOK(map[string]string{"ratelimit-remaining": "42"}))
	got, err := r.Read(context.Background(), ResourceDockerHubPulls)
	if err != nil {
		t.Fatal(err)
	}
	if got.Remaining != 42 || got.Limit != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestDockerHubReadInvalidLimitHeaderIsIgnored(t *testing.T) {
	r := dhReader(t, dhTokenOK("tok"), dhRegistryOK(map[string]string{
		"ratelimit-limit":     "not-a-number",
		"ratelimit-remaining": "42",
	}))
	got, err := r.Read(context.Background(), ResourceDockerHubPulls)
	if err != nil {
		t.Fatal(err)
	}
	if got.Remaining != 42 || got.Limit != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestDockerHubReadUnknownResource(t *testing.T) {
	r := dhReader(t, dhTokenOK("tok"), dhRegistryOK(nil))
	got, err := r.Read(context.Background(), "github_api")
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "unknown resource") {
		t.Fatalf("err = %v", err)
	}
	if got.Remaining != 0 {
		t.Fatalf("remaining = %d, want 0", got.Remaining)
	}
}

func TestDockerHubReadCredentialsMustBePaired(t *testing.T) {
	for _, tc := range []struct{ name, user, token string }{
		{"username only", testDockerHubUser, ""},
		{"token only", "", testDockerHubToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := dhReader(t, dhTokenOK("tok"), dhRegistryOK(map[string]string{"ratelimit-remaining": "9"}))
			r.Username, r.Token = tc.user, tc.token
			got, err := r.Read(context.Background(), ResourceDockerHubPulls)
			if err == nil {
				t.Fatal("want error")
			}
			if !strings.Contains(err.Error(), "require both username and token") {
				t.Fatalf("err = %v", err)
			}
			if got.Remaining != 0 {
				t.Fatalf("remaining = %d, want 0", got.Remaining)
			}
		})
	}
}

func dhFailureCases(t *testing.T) []struct {
	name    string
	reader  func() *DockerHubReader
	wantErr string
} {
	t.Helper()
	return []struct {
		name    string
		reader  func() *DockerHubReader
		wantErr string
	}{
		{"invalid auth URL", func() *DockerHubReader {
			r := dhReader(t, dhTokenOK("tok"), dhRegistryOK(nil))
			r.AuthURL = "://not-a-url"
			return r
		}, "token URL is invalid"},

		{"token request fails", func() *DockerHubReader {
			r := dhReader(t, dhTokenOK("tok"), dhRegistryOK(nil))
			r.AuthURL = dhRefusedURL
			return r
		}, "token request failed"},

		{"token unauthorized", func() *DockerHubReader {
			return dhReader(t, func(w http.ResponseWriter, req *http.Request) {
				user, pass, _ := req.BasicAuth()
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"details":"bad credentials for ` + user + `:` + pass + `"}`))
			}, dhRegistryOK(nil))
		}, "token request: http 401"},

		{"token body is not JSON", func() *DockerHubReader {
			return dhReader(t, func(w http.ResponseWriter, req *http.Request) {
				_, _ = w.Write([]byte("<html>not json</html>"))
			}, dhRegistryOK(nil))
		}, "token response is invalid"},

		{"token body has no token", func() *DockerHubReader {
			return dhReader(t, func(w http.ResponseWriter, req *http.Request) {
				_, _ = w.Write([]byte(`{"token":"","access_token":""}`))
			}, dhRegistryOK(nil))
		}, "did not contain a token"},

		{"invalid registry URL", func() *DockerHubReader {
			r := dhReader(t, dhTokenOK("tok"), dhRegistryOK(nil))
			r.RegistryURL = "://not-a-url"
			return r
		}, "registry request could not be created"},

		{"registry request fails", func() *DockerHubReader {
			r := dhReader(t, dhTokenOK("tok"), dhRegistryOK(nil))
			r.RegistryURL = dhRefusedURL
			return r
		}, "registry request failed"},

		{"registry refuses without counts", func() *DockerHubReader {
			return dhReader(t, dhTokenOK("tok"), func(w http.ResponseWriter, req *http.Request) {
				w.WriteHeader(http.StatusTooManyRequests)
			})
		}, "rate-limit request: http 429"},

		{"registry refuses with an unparsable count", func() *DockerHubReader {
			return dhReader(t, dhTokenOK("tok"), func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("ratelimit-remaining", "none left")
				w.WriteHeader(http.StatusTooManyRequests)
			})
		}, "rate-limit request: http 429"},

		{"registry refuses with a count left", func() *DockerHubReader {
			return dhReader(t, dhTokenOK("tok"), func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("ratelimit-remaining", "500;w=21600")
				w.WriteHeader(http.StatusTooManyRequests)
			})
		}, "rate-limit request: http 429"},

		{"registry forbids with counts", func() *DockerHubReader {
			return dhReader(t, dhTokenOK("tok"), func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("ratelimit-remaining", "0")
				w.WriteHeader(http.StatusForbidden)
			})
		}, "rate-limit request: http 403"},

		{"missing remaining header", func() *DockerHubReader {
			return dhReader(t, dhTokenOK("tok"), dhRegistryOK(map[string]string{"ratelimit-limit": "100"}))
		}, "missing ratelimit-remaining"},

		{"invalid remaining header", func() *DockerHubReader {
			return dhReader(t, dhTokenOK("tok"), dhRegistryOK(map[string]string{"ratelimit-remaining": "lots"}))
		}, "invalid ratelimit-remaining"},

		{"negative remaining header", func() *DockerHubReader {
			return dhReader(t, dhTokenOK("tok"), dhRegistryOK(map[string]string{"ratelimit-remaining": "-1"}))
		}, "invalid ratelimit-remaining"},
	}
}

func TestDockerHubReadUnknownReadingIsNeverCapacity(t *testing.T) {
	for _, tc := range dhFailureCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.reader().Read(context.Background(), ResourceDockerHubPulls)
			if err == nil {
				t.Fatal("want error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
			if got.Remaining != 0 || got.Limit != 0 {
				t.Fatalf("unknown reading reported capacity: %+v", got)
			}
		})
	}
}

func TestDockerHubReadNeverLeaksCredentials(t *testing.T) {
	for _, tc := range dhFailureCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.reader()
			r.Username = testDockerHubUser
			r.Token = testDockerHubToken

			_, err := r.Read(context.Background(), ResourceDockerHubPulls)
			if err == nil {
				t.Fatal("want error")
			}
			msg := err.Error()
			if strings.Contains(msg, testDockerHubToken) {
				t.Fatalf("error message leaked the token: %q", msg)
			}
			if strings.Contains(msg, testDockerHubUser) {
				t.Fatalf("error message leaked the username: %q", msg)
			}
		})
	}
}

func TestParseDockerHubLimit(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"100", 100, false},
		{"100;w=21600", 100, false},
		{" 73 ;w=21600", 73, false},
		{"0", 0, false},
		{"", 0, true},
		{"abc", 0, true},
		{"-1", 0, true},
		{"1.5", 0, true},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := parseDockerHubLimit(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %d", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

// A 429 that still reports the counts is Docker Hub stating the budget is
// spent. That is a known reading, so an optional demand can defer on it.
func TestDockerHubReadRefusalWithCountsIsKnown(t *testing.T) {
	r := dhReader(t, dhTokenOK("tok"), func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("ratelimit-limit", "100;w=21600")
		w.Header().Set("ratelimit-remaining", "0;w=21600")
		w.WriteHeader(http.StatusTooManyRequests)
	})

	got, err := r.Read(context.Background(), ResourceDockerHubPulls)
	if err != nil {
		t.Fatalf("429 with counts should be a known reading, got %v", err)
	}
	if got.Remaining != 0 || got.Limit != 100 {
		t.Fatalf("got %+v", got)
	}
	if !got.Reset.IsZero() {
		t.Fatalf("Docker Hub reports no reset, got %s", got.Reset)
	}

	res := Decide(got, nil, 1, true)
	if res.Verdict != "defer" || res.Exit != 42 {
		t.Fatalf("optional demand on a spent budget = %s/%d, want defer/42 (%s)", res.Verdict, res.Exit, res.Reason)
	}
	if res := Decide(got, nil, 1, false); res.Verdict != "degraded" || res.Exit != 43 {
		t.Fatalf("required demand on a spent budget = %s/%d, want degraded/43", res.Verdict, res.Exit)
	}
}
