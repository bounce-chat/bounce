#!/usr/bin/env bash
# Fetches and verifies the pinned static C/C++ dependencies (OpenSSL, Boost, zlib)
# into network/i2p/build/src/ so all subsequent per-target builds run completely offline.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
SRC_DIR="$ROOT_DIR/build/src"
mkdir -p "$SRC_DIR"

OPENSSL_VERSION="3.5.8"
BOOST_VERSION="1.92.0"
BOOST_SHA256="9bed76128d4e46755dbe818487788c6fceb6f72b378f4daa49b7e1e600d9088d"
ZLIB_VERSION="1.3.1"
ZLIB_SHA256="9a93b2b7dfdac77ceba5a558a580e74667dd6fede4585b91eefb60f03b72df23"

download() {
    local url="$1"
    local out="$2"
    if [[ ! -f "$out" ]]; then
        echo ">> downloading $url"
        curl -fsSL --retry 3 -o "${out}.tmp" "$url"
        mv "${out}.tmp" "$out"
    fi
}

verify_sha256() {
    local expected="$1"
    local file="$2"
    local actual=""
    if command -v sha256sum >/dev/null 2>&1; then
        actual="$(sha256sum "$file" | awk '{print $1}')"
    elif command -v shasum >/dev/null 2>&1; then
        actual="$(shasum -a 256 "$file" | awk '{print $1}')"
    elif command -v sha256 >/dev/null 2>&1; then
        actual="$(sha256 -q "$file")"
    else
        echo "fetch_deps.sh: no sha256 tool found (need sha256sum, shasum, or sha256)" >&2
        exit 1
    fi
    if [[ "$actual" != "$expected" ]]; then
        echo "fetch_deps.sh: checksum mismatch for $file (got $actual, want $expected)" >&2
        exit 1
    fi
    echo "$(basename "$file"): OK"
}

# 1. OpenSSL (verified against upstream .sha256 release file)
OPENSSL_TAR="$SRC_DIR/openssl-${OPENSSL_VERSION}.tar.gz"
OPENSSL_SHA="$SRC_DIR/openssl-${OPENSSL_VERSION}.tar.gz.sha256"
download "https://github.com/openssl/openssl/releases/download/openssl-${OPENSSL_VERSION}/openssl-${OPENSSL_VERSION}.tar.gz" "$OPENSSL_TAR"
download "https://github.com/openssl/openssl/releases/download/openssl-${OPENSSL_VERSION}/openssl-${OPENSSL_VERSION}.tar.gz.sha256" "$OPENSSL_SHA"
verify_sha256 "$(awk '{print $1}' "$OPENSSL_SHA")" "$OPENSSL_TAR"
if [[ ! -d "$SRC_DIR/openssl-${OPENSSL_VERSION}" ]]; then
    echo ">> extracting openssl-${OPENSSL_VERSION}"
    tar xzf "$OPENSSL_TAR" -C "$SRC_DIR"
fi

# 2. Boost CMake release archive (verified against pinned SHA-256)
BOOST_TAR="$SRC_DIR/boost-${BOOST_VERSION}-cmake.tar.xz"
download "https://github.com/boostorg/boost/releases/download/boost-${BOOST_VERSION}/boost-${BOOST_VERSION}-cmake.tar.xz" "$BOOST_TAR"
verify_sha256 "$BOOST_SHA256" "$BOOST_TAR"
if [[ ! -d "$SRC_DIR/boost-${BOOST_VERSION}" ]]; then
    echo ">> extracting boost-${BOOST_VERSION}"
    if command -v xz >/dev/null 2>&1; then
        xz -dc "$BOOST_TAR" | tar -xf - -C "$SRC_DIR"
    else
        tar xJf "$BOOST_TAR" -C "$SRC_DIR"
    fi
fi

# 3. zlib (verified against pinned SHA-256)
ZLIB_TAR="$SRC_DIR/zlib-${ZLIB_VERSION}.tar.gz"
download "https://github.com/madler/zlib/releases/download/v${ZLIB_VERSION}/zlib-${ZLIB_VERSION}.tar.gz" "$ZLIB_TAR"
verify_sha256 "$ZLIB_SHA256" "$ZLIB_TAR"
if [[ ! -d "$SRC_DIR/zlib-${ZLIB_VERSION}" ]]; then
    echo ">> extracting zlib-${ZLIB_VERSION}"
    tar xzf "$ZLIB_TAR" -C "$SRC_DIR"
fi

echo ">> dependencies ready in $SRC_DIR"
