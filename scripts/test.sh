#!/bin/sh
# Run the capability's tests with the Go version it is built with.  Nothing
# here talks to WhatsApp or needs an account: the link is a stand-in, the
# store is the real encrypted one in a temporary directory.
#
#   scripts/test.sh                       vet and run every test
#   scripts/test.sh ./internal/rules/     run one package (arguments go to "go test")
set -eu

root="$(cd "$(dirname "$0")/.." && pwd)"
image="${WA_GO_IMAGE:-golang:1.27-alpine}"

if [ "$#" -eq 0 ]; then
    set -- ./...
fi

# The repository is mounted read-only; Go's caches live in two volumes so a
# second run is quick.  Remove them with:
#   docker volume rm selu-wa-gomod selu-wa-gobuild
docker run --rm \
    -v "$root:/repo:ro" \
    -v selu-wa-gomod:/go/pkg/mod \
    -v selu-wa-gobuild:/root/.cache/go-build \
    -w /repo/capabilities/whatsapp/container \
    -e CGO_ENABLED=0 \
    -e GOFLAGS=-mod=readonly \
    "$image" \
    sh -c 'test -z "$(gofmt -l .)" || { echo "not gofmt-ed:"; gofmt -l .; exit 1; }; go vet ./... && go test -count=1 "$@"' sh "$@"
