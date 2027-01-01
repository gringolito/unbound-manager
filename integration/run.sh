#!/bin/sh
# Runs the integration tests against the Unbound packaged in Ubuntu 24.04 ("packaged", the default)
# or against the latest Unbound release ("latest"). Needs Go and Docker.
set -eu
cd "$(dirname "$0")/.."

target=${1:-packaged}
version=
case $target in
packaged) ;;
latest)
    # GitHub redirects to the release's page, which needs no API token and has no rate limit.
    release=$(curl -fsS --retry 3 -o /dev/null -w '%{redirect_url}' \
        https://github.com/NLnetLabs/unbound/releases/latest)
    version=${release##*/release-}
    if [ "$version" = "$release" ]; then
        echo "no Unbound release found at GitHub, got '$release'" >&2
        exit 1
    fi
    ;;
*)
    echo "usage: $0 [packaged|latest]" >&2
    exit 2
    ;;
esac

out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
# The service runs as its own user in the container and has to reach its binary.
chmod 755 "$out"

CGO_ENABLED=0 GOOS=linux go build -o "$out/unbound-manager" .
CGO_ENABLED=0 GOOS=linux go test -c -tags=integration -o "$out/integration.test" ./integration
# Run by ID, because a build in another checkout can move the tag.
docker build --target "$target" --build-arg "UNBOUND_VERSION=$version" \
    -t "unbound-manager-integration-$target" --iidfile "$out/image" integration
docker run --rm --network none -v "$out:/it:ro" "$(cat "$out/image")" \
    /it/integration.test -test.v -test.timeout=5m
