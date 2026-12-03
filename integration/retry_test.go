package integration

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
)

func runDualStackScenario(
	t *testing.T,
	ipv6RecoveryStatus int,
	expectedClassification string,
) {
	// Start an IPv4 listener on an available port.
	ipv4Listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("IPv4 listener failed: %v", err)
	}
	defer ipv4Listener.Close()

	port := ipv4Listener.Addr().(*net.TCPAddr).Port

	// Start an IPv6 listener on the same port.
	ipv6Listener, err := net.Listen(
		"tcp6",
		fmt.Sprintf("[::1]:%d", port),
	)
	if err != nil {
		t.Fatalf("IPv6 listener failed: %v", err)
	}
	defer ipv6Listener.Close()

	// Track requests independently for each address family.
	var ipv4RequestCount atomic.Int32
	var ipv6RequestCount atomic.Int32

	// Record the recovery header received by the IPv6 server.
	var recoveryHeader atomic.Value
	recoveryHeader.Store("")

	// IPv4 returns the Retry-over-IPv6 signal and a quoted token.
	ipv4Server := &http.Server{
		Handler: http.HandlerFunc(func(
			w http.ResponseWriter,
			r *http.Request,
		) {
			ipv4RequestCount.Add(1)

			w.Header().Set("Retry-Over-IPv6", "?1")
			w.Header().Set(
				"Retry-Over-IPv6-Token",
				`"integration-token-123"`,
			)

			w.WriteHeader(http.StatusServiceUnavailable)
		}),
	}

	// IPv6 returns 200 for the connectivity check.
	// The actual recovery attempt uses the configured status.
	ipv6Server := &http.Server{
		Handler: http.HandlerFunc(func(
			w http.ResponseWriter,
			r *http.Request,
		) {
			ipv6RequestCount.Add(1)

			header := r.Header.Get("Retry-Over-IPv6-Recovery")
			recoveryHeader.Store(header)

			if header != "" {
				w.WriteHeader(ipv6RecoveryStatus)
				fmt.Fprintf(
					w,
					"IPv6 recovery response: %d\n",
					ipv6RecoveryStatus,
				)
				return
			}

			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, "IPv6 connectivity verified")
		}),
	}

	go func() {
		_ = ipv4Server.Serve(ipv4Listener)
	}()

	go func() {
		_ = ipv6Server.Serve(ipv6Listener)
	}()

	defer ipv4Server.Close()
	defer ipv6Server.Close()

	t.Logf("IPv4 server: 127.0.0.1:%d", port)
	t.Logf("IPv6 server: [::1]:%d", port)

	// -------------------------------------------------------
	// 1. Verify IPv4 connectivity and the retry signal.
	// -------------------------------------------------------

	ipv4URL := fmt.Sprintf("http://127.0.0.1:%d/", port)

	resp4, err := http.Get(ipv4URL)
	if err != nil {
		t.Fatalf("IPv4 HTTP request failed: %v", err)
	}

	_, _ = io.Copy(io.Discard, resp4.Body)
	resp4.Body.Close()

	if resp4.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf(
			"IPv4 status = %d, want 503",
			resp4.StatusCode,
		)
	}

	if got := resp4.Header.Get("Retry-Over-IPv6"); got != "?1" {
		t.Fatalf(
			"Retry-Over-IPv6 = %q, want ?1",
			got,
		)
	}

	t.Log("IPv4 503 + retry signal verified")

	if got := ipv4RequestCount.Load(); got != 1 {
		t.Fatalf(
			"initial IPv4 request count = %d, want 1",
			got,
		)
	}

	// -------------------------------------------------------
	// 2. Verify direct IPv6 connectivity.
	// -------------------------------------------------------

	ipv6URL := fmt.Sprintf("http://[::1]:%d/", port)

	resp6, err := http.Get(ipv6URL)
	if err != nil {
		t.Fatalf("IPv6 HTTP request failed: %v", err)
	}

	_, _ = io.Copy(io.Discard, resp6.Body)
	resp6.Body.Close()

	if resp6.StatusCode != http.StatusOK {
		t.Fatalf(
			"IPv6 connectivity status = %d, want 200",
			resp6.StatusCode,
		)
	}

	t.Log("IPv6 200 verified")

	if got := ipv6RequestCount.Load(); got != 1 {
		t.Fatalf(
			"initial IPv6 request count = %d, want 1",
			got,
		)
	}

	// -------------------------------------------------------
	// 3. Build and run the actual Go client.
	// -------------------------------------------------------

	clientBinary := t.TempDir() + "/retry-client"

	build := exec.Command(
		"go",
		"build",
		"-o",
		clientBinary,
		"../client",
	)

	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf(
			"client build failed: %v\n%s",
			err,
			output,
		)
	}

	targetURL := fmt.Sprintf("http://localhost:%d/", port)

	cmd := exec.Command(clientBinary, targetURL)

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf(
			"client execution failed: %v\n%s",
			err,
			output,
		)
	}

	result := string(output)

	// -------------------------------------------------------
	// 4. Verify the client's reported behavior.
	// -------------------------------------------------------

	if !strings.Contains(
		result,
		"Retry-Over-IPv6 signal detected.",
	) {
		t.Fatalf(
			"client did not detect retry signal:\n%s",
			result,
		)
	}

	if !strings.Contains(
		result,
		"Recovery header attached: yes",
	) {
		t.Fatalf(
			"client did not attach recovery header:\n%s",
			result,
		)
	}

	if !strings.Contains(
		result,
		"IPv6 HTTP response received: yes",
	) {
		t.Fatalf(
			"client did not record IPv6 HTTP response:\n%s",
			result,
		)
	}

	// HTTP 2xx counts as successful HTTP recovery.
	expectedRecovery := "Recovered over IPv6: no"

	if ipv6RecoveryStatus >= 200 && ipv6RecoveryStatus < 300 {
		expectedRecovery = "Recovered over IPv6: yes"
	}

	if !strings.Contains(result, expectedRecovery) {
		t.Fatalf(
			"client recovery status mismatch: expected %q\n%s",
			expectedRecovery,
			result,
		)
	}

	expected := "Classification: " + expectedClassification

	if !strings.Contains(result, expected) {
		t.Fatalf(
			"client classification mismatch: expected %q\n%s",
			expected,
			result,
		)
	}

	t.Log("Real client completed IPv4-to-IPv6 retry")

	// -------------------------------------------------------
	// 5. Verify the recovery header at the IPv6 server.
	// -------------------------------------------------------

	gotHeader := recoveryHeader.Load().(string)

	expectedHeader := `recovered; token="integration-token-123"`

	if gotHeader != expectedHeader {
		t.Fatalf(
			"IPv6 server received recovery header %q, want %q",
			gotHeader,
			expectedHeader,
		)
	}

	t.Logf(
		"IPv6 server verified recovery header: %s",
		gotHeader,
	)

	// -------------------------------------------------------
	// 6. Verify request counts.
	// -------------------------------------------------------

	// One direct IPv6 check + one actual client retry.
	if got := ipv6RequestCount.Load(); got != 2 {
		t.Fatalf(
			"IPv6 request count = %d, want 2",
			got,
		)
	}

	t.Log(
		"Verified exactly one additional IPv6 request from the real client",
	)

	// One direct IPv4 check + one actual client attempt.
	if got := ipv4RequestCount.Load(); got != 2 {
		t.Fatalf(
			"IPv4 request count = %d, want 2",
			got,
		)
	}

	t.Log(
		"Verified exactly one IPv4 request from the real client",
	)
}

// -----------------------------------------------------------
// Integration scenarios
// -----------------------------------------------------------

func TestRetryOverIPv6Integration(t *testing.T) {
	t.Run("IPv6_HTTP_200", func(t *testing.T) {
		runDualStackScenario(
			t,
			http.StatusOK,
			"SUCCESS",
		)
	})

	t.Run("IPv6_HTTP_502", func(t *testing.T) {
		runDualStackScenario(
			t,
			http.StatusBadGateway,
			"HTTP_FAILURE",
		)
	})
}
