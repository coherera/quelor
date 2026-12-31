package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOptionsMaxBody(t *testing.T) {
	h := New(nil, Options{MaxBody: 64})
	payload := `{"resource":"` + strings.Repeat("x", 200) + `","http_status":503}`
	req := httptest.NewRequest(http.MethodPost, "/v1/observe", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}
