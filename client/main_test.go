package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestShouldRetryOverIPv6(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		header     string
		wantRetry  bool
	}{
		{"valid true", 503, "?1", true},
		{"true with extension", 503, "?1;ext=1", true},
		{"false", 503, "?0", false},
		{"malformed", 503, "invalid", false},
		{"wrong status", 200, "?1", false},
		{"missing signal", 503, "", false},
		{"true with whitespace", 503, " ?1 ", true},
		{"true with boolean parameter", 503, "?1;test=?1", true},
		{"false with parameter", 503, "?0;test=1", false},
		{"integer instead of boolean", 503, "1", false},
		{"string instead of boolean", 503, `"true"`, false},
		{"malformed parameter", 503, "?1;test=", false},
		{"trailing garbage", 503, "?1 garbage", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{
				StatusCode: tt.statusCode,
				Header:     make(http.Header),
			}
			if tt.header != "" {
				resp.Header.Set("Retry-Over-IPv6", tt.header)
			}

			got := shouldRetryOverIPv6(resp)
			if got != tt.wantRetry {
				t.Errorf(
					"shouldRetryOverIPv6() = %t, want %t for %q",
					got, tt.wantRetry, tt.header,
				)
			}
		})
	}
}

func TestShouldRetryOverIPv6MultipleHeaders(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Header:     make(http.Header),
	}

	resp.Header.Add("Retry-Over-IPv6", "?1")
	resp.Header.Add("Retry-Over-IPv6", "?0")

	if shouldRetryOverIPv6(resp) {
		t.Fatal("duplicate Retry-Over-IPv6 headers must not trigger retry")
	}
}

func TestRecoveryHeaderWithoutToken(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			receivedHeader = r.Header.Get("Retry-Over-IPv6-Recovery")
			w.WriteHeader(http.StatusOK)
		},
	))
	defer server.Close()

	client := server.Client()

	resp, _, attached, err := doRequest(
		client,
		server.URL,
		true,
		"",
	)

	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if !attached {
		t.Fatal("expected recovery header to be attached without a token")
	}

	if receivedHeader != "recovered" {
		t.Errorf(
			"recovery header = %q, want %q",
			receivedHeader,
			"recovered",
		)
	}

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

func TestInitialRequestHasNoRecoveryHeader(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Retry-Over-IPv6-Recovery"); got != "" {
				t.Errorf(
					"initial request unexpectedly contained recovery header: %q",
					got,
				)
			}

			w.WriteHeader(http.StatusServiceUnavailable)
		},
	))
	defer server.Close()

	resp, _, attached, err := doRequest(
		server.Client(),
		server.URL,
		false,
		"",
	)
	if err != nil {
		t.Fatalf("initial request failed: %v", err)
	}

	if attached {
		t.Fatal("initial request incorrectly reported recovery header attached")
	}

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", resp.StatusCode)
	}
}

func TestRecoveryTokenEscaping(t *testing.T) {
	token := `abc"def\ghi`

	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			receivedHeader = r.Header.Get("Retry-Over-IPv6-Recovery")
			w.WriteHeader(http.StatusOK)
		},
	))
	defer server.Close()

	_, _, attached, err := doRequest(
		server.Client(),
		server.URL,
		true,
		token,
	)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if !attached {
		t.Fatal("expected recovery header to be attached")
	}

	expected := `recovered; token="abc\"def\\ghi"`

	if receivedHeader != expected {
		t.Errorf(
			"recovery header = %q, want %q",
			receivedHeader,
			expected,
		)
	}
}

func TestRecoveryHeaderWithQuotedToken(t *testing.T) {
	rawToken := `"local-test-token-123"`

	decodedToken, err := parseRecoveryToken(rawToken)
	if err != nil {
		t.Fatalf("failed to decode token: %v", err)
	}

	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			receivedHeader = r.Header.Get("Retry-Over-IPv6-Recovery")
			w.WriteHeader(http.StatusOK)
		},
	))
	defer server.Close()

	_, _, attached, err := doRequest(
		server.Client(),
		server.URL,
		true,
		decodedToken,
	)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if !attached {
		t.Fatal("recovery header was not attached")
	}

	expected := `recovered; token="local-test-token-123"`

	if receivedHeader != expected {
		t.Errorf(
			"recovery header = %q, want %q",
			receivedHeader,
			expected,
		)
	}
}

func TestParseRecoveryToken(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{"simple token", `"abc123"`, "abc123", false},
		{"escaped quote", `"abc\"def"`, `abc"def`, false},
		{"escaped backslash", `"abc\\def"`, `abc\def`, false},
		{"empty quoted token", `""`, "", false},
		{"missing token", "", "", false},
		{"unquoted token", "abc123", "", true},
		{"missing closing quote", `"abc123`, "", true},
		{"invalid control character", "\"abc\n123\"", "", true},
		{"incomplete escape", `"abc\"`, "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRecoveryToken(tt.input)

			if (err != nil) != tt.wantErr {
				t.Fatalf(
					"parseRecoveryToken(%q) error = %v, wantErr %t",
					tt.input, err, tt.wantErr,
				)
			}

			if !tt.wantErr && got != tt.want {
				t.Errorf(
					"parseRecoveryToken(%q) = %q, want %q",
					tt.input, got, tt.want,
				)
			}
		})
	}
}

func TestClientDoesNotFollowRedirect(t *testing.T) {
	redirected := false

	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirected" {
				redirected = true
				w.WriteHeader(http.StatusOK)
				return
			}

			http.Redirect(
				w,
				r,
				"/redirected",
				http.StatusFound,
			)
		},
	))
	defer server.Close()

	client := newClient("tcp4")

	resp, _, _, err := doRequest(
		client,
		server.URL,
		false,
		"",
	)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.StatusCode != http.StatusFound {
		t.Fatalf(
			"status = %d, want 302",
			resp.StatusCode,
		)
	}

	if redirected {
		t.Fatal("client unexpectedly followed the redirect")
	}
}
