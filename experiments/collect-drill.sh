#!/usr/bin/env bash

set -u

hosts=(
  pacific.ipv6forum.com
  ipv6forum.com
  caribbean.ipv6forum.com
  whynoipv6.com
  www.peachymango.org
)

timestamp=$(date -u +"%Y%m%dT%H%M%SZ")
output="experiments/results/${timestamp}"

mkdir -p "$output"

echo "UTC timestamp: $timestamp"
echo "Results directory: $output"

for host in "${hosts[@]}"; do
  echo "================================"
  echo "Testing: $host"

  {
    echo "UTC: $(date -u)"
    echo "Host: $host"

    echo "=== DNS A ==="
    dig +short A "$host"

    echo "=== DNS AAAA ==="
    dig +short AAAA "$host"

    echo "=== IPv4 ==="
    curl --noproxy '*' -4 --http1.1 \
      --max-time 12 -sS -D - -o /dev/null \
      -w 'HTTP_CODE=%{http_code} TIME=%{time_total}s\n' \
      "https://$host/"

    echo "=== IPv6 ==="
    curl --noproxy '*' -6 --http1.1 \
      --max-time 12 -sS -D - -o /dev/null \
      -w 'HTTP_CODE=%{http_code} TIME=%{time_total}s\n' \
      "https://$host/"

  } > "$output/${host}-network.txt" 2>&1

  {
    echo "UTC: $(date -u)"
    echo "=== Go Retry-over-IPv6 Client ==="
    go run ./client "https://$host/"
  } > "$output/${host}-client.txt" 2>&1

  echo "Completed: $host"
done

echo "================================"
echo "Collection finished."
echo "Results saved to: $output"
