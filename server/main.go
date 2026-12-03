package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
)

const recoveryToken = "local-test-token-123"

func ipv4Handler(w http.ResponseWriter, r *http.Request) {
	log.Printf("IPv4 request: %s %s", r.Method, r.URL.Path)

	w.Header().Set("Retry-Over-IPv6", "?1")
	w.Header().Set(
		"Retry-Over-IPv6-Token",
		fmt.Sprintf(`"%s"`, recoveryToken),
	)
	w.Header().Set("Cache-Control", "no-store")

	w.WriteHeader(http.StatusServiceUnavailable)

	fmt.Fprintln(
		w,
		"IPv4 temporarily unavailable. Retry over IPv6.",
	)
}

func ipv6Handler(w http.ResponseWriter, r *http.Request) {
	log.Printf("IPv6 request: %s %s", r.Method, r.URL.Path)

	recoveryHeader := r.Header.Get(
		"Retry-Over-IPv6-Recovery",
	)

	log.Printf(
		"Retry-Over-IPv6-Recovery: %q",
		recoveryHeader,
	)

	if recoveryHeader == "" {
		log.Printf("Recovery header missing")

		http.Error(
			w,
			"missing Retry-Over-IPv6-Recovery header",
			http.StatusBadRequest,
		)

		return
	}

	expectedToken := fmt.Sprintf(
		`token="%s"`,
		recoveryToken,
	)

	if !strings.Contains(
		recoveryHeader,
		expectedToken,
	) {
		log.Printf(
			"Recovery token mismatch: expected %q",
			recoveryToken,
		)

		http.Error(
			w,
			"invalid recovery token",
			http.StatusBadRequest,
		)

		return
	}

	if !strings.Contains(
		recoveryHeader,
		"recovered",
	) {
		log.Printf(
			"Recovery status missing",
		)

		http.Error(
			w,
			"recovery status missing",
			http.StatusBadRequest,
		)

		return
	}

	log.Printf(
		"Recovery header validated successfully",
	)

	statusCode := http.StatusOK

	if r.URL.Query().Get("ipv6_status") == "502" {
		statusCode = http.StatusBadGateway
	}

	log.Printf(
		"IPv6 retry observed: recovery_marker_present=%t http_status=%d http_success=%t",
		recoveryHeader != "",
		statusCode,
		statusCode >= 200 && statusCode < 300,
	)

	w.WriteHeader(statusCode)

	if statusCode == http.StatusOK {
		fmt.Fprintln(w, "Success over IPv6. Recovery token validated.")
	} else {
		fmt.Fprintln(w, "IPv6 retry reached the server, but HTTP recovery failed.")
	}
}

func main() {
	ipv4Listener, err := net.Listen(
		"tcp4",
		"127.0.0.1:8080",
	)

	if err != nil {
		log.Fatalf(
			"IPv4 listen failed: %v",
			err,
		)
	}

	ipv6Listener, err := net.Listen(
		"tcp6",
		"[::1]:8080",
	)

	if err != nil {
		log.Fatalf(
			"IPv6 listen failed: %v",
			err,
		)
	}

	log.Println(
		"IPv4 server listening on 127.0.0.1:8080",
	)

	log.Println(
		"IPv6 server listening on [::1]:8080",
	)

	go func() {
		if err := http.Serve(
			ipv4Listener,
			http.HandlerFunc(ipv4Handler),
		); err != nil {
			log.Printf(
				"IPv4 server stopped: %v",
				err,
			)
		}
	}()

	if err := http.Serve(
		ipv6Listener,
		http.HandlerFunc(ipv6Handler),
	); err != nil {
		log.Fatalf(
			"IPv6 server stopped: %v",
			err,
		)
	}
}
