#!/bin/sh
# Runs the integration tests against the Unbound packaged in Ubuntu 24.04. Needs Go and Docker.
set -eu
cd "$(dirname "$0")/.."

out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
# The service runs as its own user in the container and has to reach its binary.
chmod 755 "$out"

CGO_ENABLED=0 GOOS=linux go build -o "$out/unbound-manager" .
CGO_ENABLED=0 GOOS=linux go test -c -tags=integration -o "$out/integration.test" ./integration
docker build -t unbound-manager-integration integration
docker run --rm --network none -v "$out:/it:ro" unbound-manager-integration \
    /it/integration.test -test.v -test.timeout=5m
