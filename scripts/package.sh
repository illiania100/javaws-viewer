#!/usr/bin/env bash
# Build release binaries (if missing) and nfpm packages into dist/packages/.
#
# Usage:
#   VERSION=1.2.3 ./scripts/package.sh
#   VERSION=v1.2.3-rc1 ./scripts/package.sh
#
# VERSION is taken from the environment; when unset, packages are
# versioned 0.0.0~dev. Requires: go, nfpm
# (go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.1).
set -euo pipefail

cd "$(dirname "$0")/.."

if ! command -v nfpm >/dev/null 2>&1; then
	echo "error: nfpm not found in PATH" >&2
	echo "install with: go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.1" >&2
	exit 1
fi

# --- version -------------------------------------------------------------
RAW="${VERSION:-}"
RAW="${RAW#v}"
RAW="${RAW%%+*}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}"
DATE="${DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
case "$RAW" in
	""|dev*)
		PKG_VERSION="0.0.0"
		PRERELEASE="dev"
		BIN_VERSION="${RAW:-dev}"
		;;
	*-*)
		PKG_VERSION="${RAW%%-*}"
		PRERELEASE="${RAW#*-}"
		BIN_VERSION="$RAW"
		;;
	*)
		PKG_VERSION="$RAW"
		PRERELEASE=""
		BIN_VERSION="$RAW"
		;;
esac
LDFLAGS="-s -w -X main.version=${BIN_VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}"
export VERSION_PKG="$PKG_VERSION" PRERELEASE

# --- binaries ------------------------------------------------------------
build_binary() {
	goarch="$1"
	out="dist/javawsviewer-${goarch}"
	if [ -s "$out" ]; then
		return
	fi
	mkdir -p dist
	echo "building ${out} ..."
	if [ "$goarch" = "arm" ]; then
		CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" GOARM=7 \
			go build -trimpath -ldflags "$LDFLAGS" -o "$out" ./cmd/javawsviewer
	else
		CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" \
			go build -trimpath -ldflags "$LDFLAGS" -o "$out" ./cmd/javawsviewer
	fi
}

# --- architecture labels per packager ------------------------------------
# nfpm keeps an unrecognized arch string as-is, so pass each format's
# native label directly.
deb_arch() {
	case "$1" in
		amd64) echo amd64 ;;
		arm64) echo arm64 ;;
		arm) echo armhf ;;
		386) echo i386 ;;
		mipsle) echo mipsel ;;
		mips) echo mips ;;
		riscv64) echo riscv64 ;;
	esac
}
rpm_arch() {
	case "$1" in
		amd64) echo x86_64 ;;
		arm64) echo aarch64 ;;
		arm) echo armv7hl ;;
		386) echo i386 ;;
		mipsle) echo mipsel ;;
		mips) echo mips ;;
		riscv64) echo riscv64 ;;
	esac
}
apk_arch() {
	case "$1" in
		amd64) echo x86_64 ;;
		arm64) echo aarch64 ;;
		arm) echo armv7 ;;
		386) echo x86 ;;
		riscv64) echo riscv64 ;;
		*) return 1 ;;
	esac
}
ipk_arch() {
	case "$1" in
		amd64) echo x86_64 ;;
		arm64) echo aarch64_cortex-a53 ;;
		arm) echo arm_cortex-a7 ;;
		386) echo i386 ;;
		mipsle) echo mipsel_24kc ;;
		mips) echo mips_24kc ;;
		riscv64) echo riscv64_generic ;;
	esac
}

# --- packaging -----------------------------------------------------------
mkdir -p dist/packages dist/pkg-staging

for goarch in amd64 arm64 arm 386 mipsle mips riscv64; do
	build_binary "$goarch"
	cp "dist/javawsviewer-${goarch}" dist/pkg-staging/javawsviewer
	chmod 0755 dist/pkg-staging/javawsviewer

	ARCH="$(deb_arch "$goarch")" VERSION="$VERSION_PKG" \
		nfpm package --config packaging/nfpm.yaml --packager deb --target dist/packages/
	ARCH="$(rpm_arch "$goarch")" VERSION="$VERSION_PKG" \
		nfpm package --config packaging/nfpm.yaml --packager rpm --target dist/packages/
	if label="$(apk_arch "$goarch")"; then
		ARCH="$label" VERSION="$VERSION_PKG" \
			nfpm package --config packaging/nfpm.yaml --packager apk --target dist/packages/
	fi
	ARCH="$(ipk_arch "$goarch")" VERSION="$VERSION_PKG" \
		nfpm package --config packaging/nfpm-ipk.yaml --packager ipk --target dist/packages/
done

rm -rf dist/pkg-staging
echo "packages written to dist/packages/:"
ls dist/packages
