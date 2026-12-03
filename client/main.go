package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/micahhausler/sfv"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"
)

type requestResult struct {
	RemoteAddr string
	Duration   time.Duration
	Body       string
}

type dnsInfo struct {
	NativeIPv6 []netip.Addr
	MappedIPv6 []netip.Addr
	IPv4       []netip.Addr
}

type unavailableUntilResult struct {
	Raw    string
	Status string
	Time   time.Time
}

type experimentSummary struct {
	RetrySignal              bool
	RecoveryToken            string
	UnavailableUntil         string
	UnavailableUntilStatus   string
	UnavailableUntilParsed   string
	RetryAfter               string
	NativeAAAA               bool
	MappedIPv6Seen           bool
	IPv6Candidate            string
	IPv6Attempted            bool
	RecoveryHeaderAttached   bool
	IPv6HTTPResponseReceived bool
	Recovered                bool
	Classification           string
}

func newClient(network string) *http.Client {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()

	// Connect directly to the target for address-family testing.
	// Do not allow environment proxies to alter the network path.
	transport.Proxy = nil

	transport.DialContext = func(
		ctx context.Context,
		_ string,
		addr string,
	) (net.Conn, error) {
		return dialer.DialContext(ctx, network, addr)
	}

	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.Protocols.SetHTTP2(true)

	return &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,

		// Preserve the original HTTP response.
		// Redirects are not followed automatically.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func classifyUnavailableUntil(value string) (string, time.Time) {
	if strings.TrimSpace(value) == "" {
		return "NOT_PROVIDED", time.Time{}
	}

	t, err := http.ParseTime(value)
	if err != nil {
		return "INVALID_UNAVAILABLE_UNTIL", time.Time{}
	}

	if t.After(time.Now().UTC()) {
		return "OUTAGE_ACTIVE", t
	}

	return "OUTAGE_EXPIRED", t
}

func parseRecoveryToken(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}

	if len(raw) < 2 || raw[0] != '"' ||
		raw[len(raw)-1] != '"' {
		return "", fmt.Errorf("invalid quoted token")
	}

	var decoded strings.Builder

	for i := 1; i < len(raw)-1; i++ {
		c := raw[i]

		if c == '\\' {
			i++
			if i >= len(raw)-1 {
				return "", fmt.Errorf("incomplete quoted-pair")
			}

			c = raw[i]
			if !(c == '\t' || c == ' ' ||
				(c >= 0x21 && c <= 0x7e) ||
				c >= 0x80) {
				return "", fmt.Errorf("invalid quoted-pair")
			}
		} else if !(c == '\t' || c == ' ' ||
			c == '!' ||
			(c >= '#' && c <= '[') ||
			(c >= ']' && c <= '~') ||
			c >= 0x80) {
			return "", fmt.Errorf("invalid quoted-string character")
		}

		decoded.WriteByte(c)
	}

	return decoded.String(), nil
}

func doRequest(
	client *http.Client,
	targetURL string,
	isRecovery bool,
	recoveryToken string,
) (*http.Response, requestResult, bool, error) {

	req, err := http.NewRequest(http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, requestResult{}, false, err
	}

	recoveryHeaderAttached := false

	if isRecovery {
		headerValue := "recovered"

		if recoveryToken != "" {
			escapedToken := strings.NewReplacer(
				`\`, `\\`,
				`"`, `\"`,
			).Replace(recoveryToken)

			headerValue = fmt.Sprintf(
				`recovered; token="%s"`,
				escapedToken,
			)
		}

		req.Header.Set("Retry-Over-IPv6-Recovery", headerValue)
		recoveryHeaderAttached = true
	}

	var remoteAddr string

	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			remoteAddr = info.Conn.RemoteAddr().String()
		},
	}

	req = req.WithContext(
		httptrace.WithClientTrace(req.Context(), trace),
	)

	start := time.Now()

	resp, err := client.Do(req)
	duration := time.Since(start)

	if err != nil {
		return nil, requestResult{
			RemoteAddr: remoteAddr,
			Duration:   duration,
		}, recoveryHeaderAttached, err
	}

	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp, requestResult{
			RemoteAddr: remoteAddr,
			Duration:   duration,
		}, recoveryHeaderAttached, err
	}

	return resp, requestResult{
		RemoteAddr: remoteAddr,
		Duration:   duration,
		Body:       string(bodyBytes),
	}, recoveryHeaderAttached, nil
}

func shouldRetryOverIPv6(resp *http.Response) bool {
	if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		return false
	}

	values := resp.Header.Values("Retry-Over-IPv6")
	if len(values) == 0 {
		return false
	}

	item, err := sfv.ParseItem(values...)
	if err != nil {
		return false
	}

	value, ok := item.Value.(sfv.Bool)
	return ok && bool(value)
}

func inspectDNS(
	ctx context.Context,
	targetURL string,
) (dnsInfo, error) {

	u, err := url.Parse(targetURL)
	if err != nil {
		return dnsInfo{}, err
	}

	host := u.Hostname()
	if host == "" {
		return dnsInfo{}, fmt.Errorf("target has no hostname")
	}

	addrs, err := net.DefaultResolver.LookupNetIP(
		ctx,
		"ip",
		host,
	)
	if err != nil {
		return dnsInfo{}, err
	}

	var info dnsInfo

	for _, addr := range addrs {
		switch {
		case addr.Is4():
			info.IPv4 = append(info.IPv4, addr)

		case addr.Is4In6():
			info.MappedIPv6 = append(
				info.MappedIPv6,
				addr,
			)

		case addr.Is6():
			info.NativeIPv6 = append(
				info.NativeIPv6,
				addr,
			)
		}
	}

	return info, nil
}

func printDNSInfo(info dnsInfo) {
	fmt.Println()
	fmt.Println("DNS inspection")
	fmt.Println("--------------")

	if len(info.IPv4) == 0 {
		fmt.Println("IPv4 addresses: none")
	} else {
		fmt.Println("IPv4 addresses:")

		for _, addr := range info.IPv4 {
			fmt.Printf("  %s\n", addr)
		}
	}

	if len(info.NativeIPv6) == 0 {
		fmt.Println("Native IPv6 addresses: none")
	} else {
		fmt.Println("Native IPv6 addresses:")

		for _, addr := range info.NativeIPv6 {
			fmt.Printf("  %s\n", addr)
		}
	}

	if len(info.MappedIPv6) == 0 {
		fmt.Println("IPv4-mapped IPv6 addresses: none")
	} else {
		fmt.Println("IPv4-mapped IPv6 addresses:")

		for _, addr := range info.MappedIPv6 {
			fmt.Printf(
				"  %s [NOT native IPv6]\n",
				addr,
			)
		}
	}
}

func parseUnavailableUntil(
	value string,
	now time.Time,
) unavailableUntilResult {

	value = strings.TrimSpace(value)

	if value == "" {
		return unavailableUntilResult{
			Status: "NOT_PROVIDED",
		}
	}

	parsed, err := http.ParseTime(value)
	if err != nil {
		return unavailableUntilResult{
			Raw:    value,
			Status: "INVALID_UNAVAILABLE_UNTIL",
		}
	}

	parsed = parsed.UTC()

	status := "OUTAGE_EXPIRED"

	if parsed.After(now.UTC()) {
		status = "OUTAGE_ACTIVE"
	}

	return unavailableUntilResult{
		Raw:    value,
		Status: status,
		Time:   parsed,
	}
}

func classifyIPv6Error(err error) string {
	if err == nil {
		return "SUCCESS"
	}

	var dnsErr *net.DNSError

	if errors.As(err, &dnsErr) {
		if dnsErr.IsNotFound {
			return "NO_AAAA"
		}

		return "DNS_FAILURE"
	}

	var urlErr *url.Error

	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}

	var opErr *net.OpError

	if errors.As(err, &opErr) {
		msg := strings.ToLower(opErr.Error())

		switch {
		case strings.Contains(
			msg,
			"no route to host",
		):
			return "NO_IPV6_ROUTE"

		case strings.Contains(
			msg,
			"network is unreachable",
		):
			return "NO_IPV6_ROUTE"

		case strings.Contains(
			msg,
			"connection refused",
		):
			return "IPV6_CONNECT_FAILURE"

		case strings.Contains(
			msg,
			"timeout",
		):
			return "IPV6_CONNECT_FAILURE"
		}

		return "IPV6_CONNECT_FAILURE"
	}

	msg := strings.ToLower(err.Error())

	if strings.Contains(msg, "tls") ||
		strings.Contains(msg, "certificate") ||
		strings.Contains(msg, "x509") {

		return "TLS_FAILURE"
	}

	return "UNKNOWN_FAILURE"
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}

	return "no"
}

func printOutageMetadata(result unavailableUntilResult) {
	fmt.Println()
	fmt.Println("IPv4 outage metadata")
	fmt.Println("--------------------")

	fmt.Printf(
		"IPv4-Unavailable-Until present: %s\n",
		yesNo(result.Raw != ""),
	)

	fmt.Printf(
		"Status: %s\n",
		result.Status,
	)

	if !result.Time.IsZero() {
		fmt.Printf(
			"Parsed restoration time: %s\n",
			result.Time.Format(http.TimeFormat),
		)
	}

	if result.Status == "OUTAGE_ACTIVE" {
		fmt.Println(
			"Interpretation: planned IPv4 outage window is currently active.",
		)
	}

	if result.Status == "OUTAGE_EXPIRED" {
		fmt.Println(
			"Interpretation: advertised IPv4 outage window has already expired.",
		)
	}

	if result.Status == "INVALID_UNAVAILABLE_UNTIL" {
		fmt.Printf(
			"Invalid value: %s\n",
			result.Raw,
		)
	}

	fmt.Println(
		"IPv6 retry policy: retry promptly; do not wait for this timestamp.",
	)
}

func printSummary(summary experimentSummary) {
	fmt.Println()
	fmt.Println("Experiment Summary")
	fmt.Println("------------------")

	fmt.Printf(
		"Retry signal: %s\n",
		yesNo(summary.RetrySignal),
	)

	if summary.RecoveryToken != "" {
		fmt.Println("Recovery token: present")
	} else {
		fmt.Println("Recovery token: absent")
	}

	if summary.UnavailableUntil != "" {
		fmt.Printf(
			"IPv4 unavailable until: %s\n",
			summary.UnavailableUntil,
		)
	} else {
		fmt.Println(
			"IPv4 unavailable until: not provided",
		)
	}

	fmt.Printf(
		"IPv4 outage metadata status: %s\n",
		summary.UnavailableUntilStatus,
	)

	if summary.UnavailableUntilParsed != "" {
		fmt.Printf(
			"Parsed IPv4 restoration time: %s\n",
			summary.UnavailableUntilParsed,
		)
	}

	if summary.RetryAfter != "" {
		fmt.Printf(
			"Retry-After: %s\n",
			summary.RetryAfter,
		)
	} else {
		fmt.Println(
			"Retry-After: not provided",
		)
	}

	fmt.Printf(
		"Native IPv6 address available: %s\n",
		yesNo(summary.NativeAAAA),
	)

	if summary.IPv6Candidate != "" {
		fmt.Printf(
			"IPv6 candidate: %s\n",
			summary.IPv6Candidate,
		)
	} else {
		fmt.Println("IPv6 candidate: none")
	}

	fmt.Printf(
		"IPv4-mapped IPv6 observed: %s\n",
		yesNo(summary.MappedIPv6Seen),
	)

	fmt.Printf(
		"IPv6 attempt made: %s\n",
		yesNo(summary.IPv6Attempted),
	)

	fmt.Printf(
		"Recovery header attached: %s\n",
		yesNo(summary.RecoveryHeaderAttached),
	)

	fmt.Printf(
		"IPv6 HTTP response received: %s\n",
		yesNo(summary.IPv6HTTPResponseReceived),
	)

	fmt.Printf(
		"Recovered over IPv6: %s\n",
		yesNo(summary.Recovered),
	)

	if summary.Classification != "" {
		fmt.Printf(
			"Classification: %s\n",
			summary.Classification,
		)
	}
}

func previewBody(body string) string {
	const maxLen = 300

	body = strings.TrimSpace(body)

	if len(body) <= maxLen {
		return body
	}

	return body[:maxLen] + "... [truncated]"
}

func main() {
	if len(os.Args) != 2 {
		fmt.Printf(
			"Usage: %s <url>\n",
			os.Args[0],
		)

		os.Exit(2)
	}

	targetURL := os.Args[1]

	fmt.Printf("Target: %s\n", targetURL)

	summary := experimentSummary{}

	//
	// DNS inspection.
	//
	dnsCtx, cancel := context.WithTimeout(
		context.Background(),
		5*time.Second,
	)

	defer cancel()

	dnsResult, err := inspectDNS(
		dnsCtx,
		targetURL,
	)

	if err != nil {
		fmt.Println()

		fmt.Printf(
			"DNS inspection failed: %v\n",
			err,
		)
	} else {
		printDNSInfo(dnsResult)

		summary.NativeAAAA =
			len(dnsResult.NativeIPv6) > 0

		summary.MappedIPv6Seen =
			len(dnsResult.MappedIPv6) > 0

		if len(dnsResult.NativeIPv6) > 0 {
			summary.IPv6Candidate =
				dnsResult.NativeIPv6[0].String()
		}
	}

	ipv4Client := newClient("tcp4")
	ipv6Client := newClient("tcp6")

	//
	// Initial IPv4 request.
	//
	resp4, result4, _, err := doRequest(
		ipv4Client,
		targetURL,
		false,
		"",
	)

	// The IPv4 response body has already been consumed and closed.
	// Discard idle IPv4 connections before considering an IPv6 retry.
	ipv4Client.CloseIdleConnections()

	if err != nil {
		fmt.Println()

		fmt.Printf(
			"IPv4 request failed: %v\n",
			err,
		)

		summary.Classification =
			"IPV4_REQUEST_FAILURE"

		printSummary(summary)
		return
	}

	rawToken := resp4.Header.Get("Retry-Over-IPv6-Token")

	decodedToken, err := parseRecoveryToken(rawToken)
	if err != nil {
		fmt.Printf("Invalid recovery token: %v\n", err)
		summary.RecoveryToken = ""
	} else {
		summary.RecoveryToken = decodedToken
	}

	summary.UnavailableUntil =
		resp4.Header.Get(
			"IPv4-Unavailable-Until",
		)

	status, parsedTime := classifyUnavailableUntil(summary.UnavailableUntil)

	fmt.Printf("IPv4 outage metadata status: %s\n", status)

	if !parsedTime.IsZero() {
		fmt.Printf(
			"Parsed IPv4 restoration time: %s\n",
			parsedTime.Format(http.TimeFormat),
		)
	}

	summary.RetryAfter =
		resp4.Header.Get("Retry-After")

	unavailableResult := parseUnavailableUntil(
		summary.UnavailableUntil,
		time.Now(),
	)

	summary.UnavailableUntilStatus =
		unavailableResult.Status

	if !unavailableResult.Time.IsZero() {
		summary.UnavailableUntilParsed =
			unavailableResult.Time.Format(
				http.TimeFormat,
			)
	}

	fmt.Println()
	fmt.Println("IPv4 attempt")
	fmt.Println("-------------")

	fmt.Printf(
		"Remote: %s\n",
		result4.RemoteAddr,
	)

	fmt.Printf(
		"Status: %s\n",
		resp4.Status,
	)

	fmt.Printf(
		"Duration: %s\n",
		result4.Duration,
	)

	fmt.Printf(
		"Retry-Over-IPv6: %s\n",
		resp4.Header.Get(
			"Retry-Over-IPv6",
		),
	)

	fmt.Printf(
		"Retry-Over-IPv6-Token: %s\n",
		summary.RecoveryToken,
	)

	fmt.Printf(
		"IPv4-Unavailable-Until: %s\n",
		summary.UnavailableUntil,
	)

	fmt.Printf(
		"Retry-After: %s\n",
		summary.RetryAfter,
	)

	fmt.Printf(
		"Body preview: %s\n",
		previewBody(result4.Body),
	)

	printOutageMetadata(
		unavailableResult,
	)

	summary.RetrySignal =
		shouldRetryOverIPv6(resp4)

	if !summary.RetrySignal {
		fmt.Println()
		fmt.Println(
			"No Retry-Over-IPv6 signal detected.",
		)

		summary.Classification =
			"NO_RETRY_SIGNAL"

		printSummary(summary)
		return
	}

	fmt.Println()
	fmt.Println(
		"Retry-Over-IPv6 signal detected.",
	)

	if !summary.NativeAAAA {
		fmt.Println(
			"No native IPv6 address was found for the target.",
		)

		if summary.MappedIPv6Seen {
			fmt.Println(
				"Only IPv4-mapped IPv6 addresses were observed; these do not count as native IPv6 recovery.",
			)

			summary.Classification =
				"IPV4_MAPPED_ONLY"
		} else {
			summary.Classification =
				"NO_AAAA"
		}

		printSummary(summary)
		return
	}

	fmt.Printf(
		"IPv6 candidate selected: %s\n",
		summary.IPv6Candidate,
	)

	fmt.Println(
		"Retrying over IPv6...",
	)

	summary.IPv6Attempted = true

	resp6, result6, recoveryHeaderAttached, err := doRequest(
		ipv6Client,
		targetURL,
		true,
		summary.RecoveryToken,
	)

	summary.RecoveryHeaderAttached =
		recoveryHeaderAttached

	if err != nil {
		classification :=
			classifyIPv6Error(err)

		summary.Classification =
			classification

		fmt.Println()
		fmt.Println("IPv6 recovery")
		fmt.Println("-------------")

		fmt.Printf(
			"Recovery header attached: %s\n",
			yesNo(
				summary.RecoveryHeaderAttached,
			),
		)

		fmt.Printf(
			"Classification: %s\n",
			classification,
		)

		fmt.Printf(
			"Error: %v\n",
			err,
		)

		switch classification {
		case "NO_AAAA":
			fmt.Println(
				"Result: hostname does not provide an IPv6 address.",
			)

		case "DNS_FAILURE":
			fmt.Println(
				"Result: DNS resolution failed while attempting IPv6 recovery.",
			)

		case "NO_IPV6_ROUTE":
			fmt.Println(
				"Result: IPv6 address exists, but this host has no usable IPv6 route.",
			)

		case "IPV6_CONNECT_FAILURE":
			fmt.Println(
				"Result: IPv6 connection could not be established.",
			)

		case "TLS_FAILURE":
			fmt.Println(
				"Result: IPv6 connection reached TLS, but TLS failed.",
			)

		default:
			fmt.Println(
				"Result: IPv6 recovery failed for an unclassified reason.",
			)
		}

		printSummary(summary)
		return
	}

	summary.IPv6HTTPResponseReceived = true

	fmt.Println()
	fmt.Println("IPv6 attempt")
	fmt.Println("------------")

	fmt.Printf(
		"Remote: %s\n",
		result6.RemoteAddr,
	)

	fmt.Printf(
		"Status: %s\n",
		resp6.Status,
	)

	fmt.Printf(
		"Duration: %s\n",
		result6.Duration,
	)

	fmt.Printf(
		"Recovery header attached: %s\n",
		yesNo(
			summary.RecoveryHeaderAttached,
		),
	)

	fmt.Printf(
		"Body: %s\n",
		result6.Body,
	)

	if resp6.StatusCode >= 200 &&
		resp6.StatusCode < 300 {

		summary.Recovered = true
		summary.Classification = "SUCCESS"

		fmt.Println()
		fmt.Println(
			"Result: recovered over IPv6",
		)
	} else {
		summary.Classification =
			"HTTP_FAILURE"

		fmt.Println()

		fmt.Printf(
			"Result: IPv6 server was reached, but returned HTTP %d.\n",
			resp6.StatusCode,
		)
	}

	printSummary(summary)
}
