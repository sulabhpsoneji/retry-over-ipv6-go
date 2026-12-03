# Retry-over-IPv6 Go Test Harness

An experimental Go client, server, and integration test harness for evaluating Retry-over-IPv6 behavior.

## Purpose

This project explores how an HTTP client responds to a Retry-Over-IPv6 signal received over IPv4.

It distinguishes between:

- An IPv6 retry being attempted and observed.
- An HTTP response being received over IPv6.
- Successful HTTP recovery over IPv6.

## Components

- `client/`: Experimental Go HTTP retry client.
- `server/`: Local IPv4 and IPv6 test server.
- `integration/`: Automated end-to-end tests.

## Implemented Test Scenarios

| IPv4 response | IPv6 response | Expected result |
|---|---|---|
| 503 + Retry-Over-IPv6: ?1 | 200 | SUCCESS |
| 503 + Retry-Over-IPv6: ?1 | 502 | HTTP_FAILURE |

The integration tests verify:

- Exactly one client IPv4 request.
- Exactly one client IPv6 retry.
- Correct decoding and forwarding of a quoted recovery token.
- Recovery-header receipt by the IPv6 server.
- Correct distinction between retry observation and HTTP recovery.

## Running Tests

Run all tests:

```sh
go test ./... -count=1
```

Run integration tests:

```sh
go test ./integration -v -count=1
```

Run with Go's race detector:

```sh
go test -race ./... -count=1
```

## Status

Experimental implementation for interoperability testing.

This project does not claim full conformance with the Retry-over-IPv6 Internet-Draft.


## Network Behavior

The experimental client uses separate IPv4-only (`tcp4`) and
IPv6-only (`tcp6`) HTTP transports.

Environment-configured HTTP proxies are disabled to ensure
that test requests connect directly to the destination.

The client currently uses:

- A 5-second connection timeout.
- A 10-second overall HTTP request timeout.

These settings support controlled address-family testing
and are not intended as general-purpose HTTP client defaults.
