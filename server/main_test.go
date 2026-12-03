package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIPv6RecoveryOutcomes(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		wantStatus int
	}{
		{
			name:       "successful HTTP recovery",
			path:       "/?ipv6_status=200",
			wantStatus: http.StatusOK,
		},
		{
			name:       "retry observed but HTTP recovery failed",
			path:       "/?ipv6_status=502",
			wantStatus: http.StatusBadGateway,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(
				http.MethodGet,
				tt.path,
				nil,
			)

			req.Header.Set(
				"Retry-Over-IPv6-Recovery",
				`recovered; token="local-test-token-123"`,
			)

			rec := httptest.NewRecorder()

			ipv6Handler(rec, req)

			resp := rec.Result()
			defer resp.Body.Close()

			if resp.StatusCode != tt.wantStatus {
				t.Fatalf(
					"HTTP status = %d, want %d",
					resp.StatusCode,
					tt.wantStatus,
				)
			}

			httpSuccess := resp.StatusCode >= 200 &&
				resp.StatusCode < 300

			wantSuccess := tt.wantStatus == http.StatusOK

			if httpSuccess != wantSuccess {
				t.Errorf(
					"HTTP recovery success = %t, want %t",
					httpSuccess,
					wantSuccess,
				)
			}
		})
	}
}
