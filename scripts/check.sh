#!/usr/bin/env bash
#
# check.sh — format, fix, vet, lint, test, and cross-build for every supported target.
#
# Rewrites files in place (goimports, go fix), so commit or stash first if you want
# to review those edits separately. Exits non-zero if anything fails.
#
# Usage:
#   scripts/check.sh          # everything
#   SKIP_LINT=1 scripts/check.sh

set -euo pipefail

cd "$(dirname "$0")/.."

# GOOS/GOARCH pairs. Lint runs once per GOOS.
targets=(
	darwin/amd64 darwin/arm64
	linux/amd64 linux/386 linux/arm linux/arm64 linux/riscv64
	windows/amd64 windows/arm64
	freebsd/amd64 openbsd/amd64
)
lint_goos=(darwin linux windows freebsd openbsd)

echo "== goimports"
goimports -w .

echo "== go fix"
go fix ./...

echo "== go test -race"
CGO_ENABLED=1 go test -race ./... # the race detector needs cgo

export CGO_ENABLED=0

echo "== go test"
go test ./...

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export tmp

build() {
	export GOOS=${1%/*} GOARCH=${1#*/}
	mkdir -p "$tmp/$GOOS-$GOARCH"
	# Building the test binaries catches tests that only compile on some targets.
	if go build ./... && go vet ./... && go vet -tags blehw . && go vet -tags qemu ./internal/qemutest && go test -c -o "$tmp/$GOOS-$GOARCH/" ./... >/dev/null; then
		echo "== build $1 ok"
	else
		echo "== build $1 FAILED"
		return 1
	fi
}
export -f build
printf '%s\n' "${targets[@]}" | xargs -P 4 -I{} bash -c 'build {}'

if [[ -z "${SKIP_LINT:-}" ]]; then
	for goos in "${lint_goos[@]}"; do
		echo "== golangci-lint $goos"
		GOOS=$goos golangci-lint run --build-tags blehw,qemu ./...
	done
fi

echo "OK"
