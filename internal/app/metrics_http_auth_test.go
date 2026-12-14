package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestWithMetricsAuthAcceptsHeaderAndWarnsOnceForQueryToken(t *testing.T) {
	metricsTokenInQueryWarning = sync.Once{}
	t.Cleanup(func() { metricsTokenInQueryWarning = sync.Once{} })

	handler := withMetricsAuth("s3cret-token", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	serve := func(target, authorization string) int {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		recorder := httptest.NewRecorder()
		handler(recorder, request)
		return recorder.Code
	}

	out := captureStdoutForTest(t, func() {
		if code := serve("/metrics", "Bearer s3cret-token"); code != http.StatusNoContent {
			t.Errorf("header token: status %d, want %d", code, http.StatusNoContent)
		}
	})
	if strings.Contains(out, "Warning: a metrics client") {
		t.Fatalf("header token should not warn, got %q", out)
	}

	out = captureStdoutForTest(t, func() {
		for i := 0; i < 3; i++ {
			if code := serve("/metrics?token=s3cret-token", ""); code != http.StatusNoContent {
				t.Errorf("query token: status %d, want %d", code, http.StatusNoContent)
			}
		}
	})
	if got := strings.Count(out, "Warning: a metrics client"); got != 1 {
		t.Fatalf("query token warning printed %d times, want 1: %q", got, out)
	}
	if strings.Contains(out, "s3cret-token") {
		t.Fatalf("warning must not print the token: %q", out)
	}

	for _, tc := range []struct{ target, authorization string }{
		{"/metrics", ""},
		{"/metrics?token=wrong", ""},
		{"/metrics", "Bearer wrong"},
	} {
		if code := serve(tc.target, tc.authorization); code != http.StatusUnauthorized {
			t.Errorf("%s %q: status %d, want %d", tc.target, tc.authorization, code, http.StatusUnauthorized)
		}
	}
}
