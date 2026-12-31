#!/usr/bin/env bash
# Builds self-contained static archives for network/i2p for a single GOOS/GOARCH target:
#   lib/<goos>_<goarch>/{libi2pd_ffi.a,libi2pd.a,libboost_program_options.a,libssl.a,libcrypto.a,libz.a}
#
# Runs completely offline once `scripts/fetch_deps.sh` has populated build/src/.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
GOOS="${1:?missing GOOS}"
GOARCH="${2:?missing GOARCH}"
PLATFORM="${GOOS}_${GOARCH}"

OPENSSL_VERSION="3.5.8"
BOOST_VERSION="1.92.0"
ZLIB_VERSION="1.3.1"

SRC_DIR="$ROOT_DIR/build/src"
WORK_DIR="$ROOT_DIR/build/$PLATFORM"
DEPS_PREFIX="$WORK_DIR/deps"
OUT_DIR="$ROOT_DIR/lib/$PLATFORM"

JOBS="${JOBS:-$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 4)}"
MAKE_BIN="make"
if command -v gmake >/dev/null 2>&1; then
    MAKE_BIN="gmake"
fi
CMAKE_GEN=""
if command -v ninja >/dev/null 2>&1; then
    CMAKE_GEN="-GNinja"
fi

for req in "$SRC_DIR/openssl-${OPENSSL_VERSION}" "$SRC_DIR/boost-${BOOST_VERSION}" "$SRC_DIR/zlib-${ZLIB_VERSION}"; do
    if [[ ! -d "$req" ]]; then
        echo "build_target.sh: missing $req — run 'make -C network/i2p fetch-deps' first" >&2
        exit 1
    fi
done

mkdir -p "$WORK_DIR" "$DEPS_PREFIX" "$OUT_DIR"

HOST_OS="$(uname -s)"
HOST_ARCH="$(uname -m)"

# Per-target toolchain variables
CC_BIN=""
CXX_BIN=""
AR_BIN=""
RANLIB_BIN=""
OPENSSL_TARGET=""
OPENSSL_CROSS_COMPILE=""
OPENSSL_EXTRA_FLAGS=()
CMAKE_TOOLCHAIN_ARGS=()
EXTRA_CXX_DEFINES=()
EXTRA_CXX_INCLUDES=()
CXX_STD="c++23"

case "$PLATFORM" in
    linux_amd64)
        CC_BIN="${CC:-gcc}"
        CXX_BIN="${CXX:-g++}"
        AR_BIN="${AR:-ar}"
        RANLIB_BIN="${RANLIB:-ranlib}"
        OPENSSL_TARGET="linux-x86_64"
        OPENSSL_EXTRA_FLAGS=(-fPIC)
        ;;

    linux_arm64)
        if [[ "$HOST_OS" == "Linux" && "$HOST_ARCH" == "aarch64" ]]; then
            CC_BIN="${CC:-gcc}"
            CXX_BIN="${CXX:-g++}"
            AR_BIN="${AR:-ar}"
            RANLIB_BIN="${RANLIB:-ranlib}"
        else
            CC_BIN="${LINUX_ARM64_CC:-aarch64-linux-gnu-gcc}"
            CXX_BIN="${LINUX_ARM64_CXX:-aarch64-linux-gnu-g++}"
            AR_BIN="${LINUX_ARM64_AR:-aarch64-linux-gnu-ar}"
            RANLIB_BIN="${LINUX_ARM64_RANLIB:-aarch64-linux-gnu-ranlib}"
            OPENSSL_CROSS_COMPILE="aarch64-linux-gnu-"
            CMAKE_TOOLCHAIN_ARGS+=(
                -DCMAKE_SYSTEM_NAME=Linux
                -DCMAKE_SYSTEM_PROCESSOR=aarch64
                -DCMAKE_C_COMPILER="$CC_BIN"
                -DCMAKE_CXX_COMPILER="$CXX_BIN"
                -DCMAKE_AR="$(command -v "$AR_BIN")"
                -DCMAKE_RANLIB="$(command -v "$RANLIB_BIN")"
                -DCMAKE_FIND_ROOT_PATH="$DEPS_PREFIX"
                -DCMAKE_FIND_ROOT_PATH_MODE_PROGRAM=NEVER
                -DCMAKE_FIND_ROOT_PATH_MODE_LIBRARY=ONLY
                -DCMAKE_FIND_ROOT_PATH_MODE_INCLUDE=ONLY
                -DCMAKE_FIND_ROOT_PATH_MODE_PACKAGE=ONLY
            )
        fi
        OPENSSL_TARGET="linux-aarch64"
        OPENSSL_EXTRA_FLAGS=(-fPIC)
        ;;

    windows_amd64)
        if [[ "$HOST_OS" == MINGW* || "$HOST_OS" == MSYS* ]]; then
            CC_BIN="${CC:-gcc}"
            CXX_BIN="${CXX:-g++}"
            AR_BIN="${AR:-ar}"
            RANLIB_BIN="${RANLIB:-ranlib}"
        else
            CC_BIN="${WINDOWS_CC:-x86_64-w64-mingw32-gcc}"
            CXX_BIN="${WINDOWS_CXX:-x86_64-w64-mingw32-g++}"
            AR_BIN="${WINDOWS_AR:-x86_64-w64-mingw32-ar}"
            RANLIB_BIN="${WINDOWS_RANLIB:-x86_64-w64-mingw32-ranlib}"
            OPENSSL_CROSS_COMPILE="x86_64-w64-mingw32-"
            CMAKE_TOOLCHAIN_ARGS+=(
                -DCMAKE_SYSTEM_NAME=Windows
                -DCMAKE_SYSTEM_PROCESSOR=AMD64
                -DCMAKE_C_COMPILER="$CC_BIN"
                -DCMAKE_CXX_COMPILER="$CXX_BIN"
                -DCMAKE_RC_COMPILER=x86_64-w64-mingw32-windres
                -DCMAKE_AR="$(command -v "$AR_BIN")"
                -DCMAKE_RANLIB="$(command -v "$RANLIB_BIN")"
                -DCMAKE_FIND_ROOT_PATH="$DEPS_PREFIX"
                -DCMAKE_FIND_ROOT_PATH_MODE_PROGRAM=NEVER
                -DCMAKE_FIND_ROOT_PATH_MODE_LIBRARY=ONLY
                -DCMAKE_FIND_ROOT_PATH_MODE_INCLUDE=ONLY
                -DCMAKE_FIND_ROOT_PATH_MODE_PACKAGE=ONLY
            )
        fi
        OPENSSL_TARGET="mingw64"
        EXTRA_CXX_DEFINES+=(-DWIN32_LEAN_AND_MEAN -D_WIN32_WINNT=0x0A00 -DNOMINMAX)
        ;;

    darwin_amd64|darwin_arm64)
        if [[ "$HOST_OS" != "Darwin" ]]; then
            echo "build_target.sh: $PLATFORM must be built natively on macOS" >&2
            exit 1
        fi
        DARWIN_ARCH="arm64"
        OPENSSL_TARGET="darwin64-arm64-cc"
        if [[ "$GOARCH" == "amd64" ]]; then
            DARWIN_ARCH="x86_64"
            OPENSSL_TARGET="darwin64-x86_64-cc"
        fi
        export MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-12.0}"
        CC_BIN="clang"
        CXX_BIN="clang++"
        AR_BIN="ar"
        RANLIB_BIN="ranlib"
        CXX_STD="c++20"
        CMAKE_TOOLCHAIN_ARGS+=(-DCMAKE_OSX_ARCHITECTURES="$DARWIN_ARCH" -DCMAKE_OSX_DEPLOYMENT_TARGET="$MACOSX_DEPLOYMENT_TARGET")
        ;;

    android_arm64|android_arm|android_amd64|android_386)
        ANDROID_API="${ANDROID_API:-29}"
        ANDROID_NDK_DIR="${ANDROID_NDK_DIR:-}"
        if [[ -z "$ANDROID_NDK_DIR" || ! -d "$ANDROID_NDK_DIR" ]]; then
            echo "build_target.sh: ANDROID_NDK_DIR not found; set ANDROID_NDK_HOME" >&2
            exit 1
        fi
        NDK_HOST_TAG="linux-x86_64"
        if [[ "$HOST_OS" == "Darwin" ]]; then
            NDK_HOST_TAG="darwin-x86_64"
        fi
        NDK_BIN="$ANDROID_NDK_DIR/toolchains/llvm/prebuilt/$NDK_HOST_TAG/bin"
        case "$GOARCH" in
            arm64) ANDROID_ABI="arm64-v8a";   NDK_TRIPLE="aarch64-linux-android";    OPENSSL_TARGET="android-arm64" ;;
            arm)   ANDROID_ABI="armeabi-v7a"; NDK_TRIPLE="armv7a-linux-androideabi"; OPENSSL_TARGET="android-arm" ;;
            amd64) ANDROID_ABI="x86_64";      NDK_TRIPLE="x86_64-linux-android";     OPENSSL_TARGET="android-x86_64" ;;
            386)   ANDROID_ABI="x86";         NDK_TRIPLE="i686-linux-android";       OPENSSL_TARGET="android-x86" ;;
        esac
        CC_BIN="$NDK_BIN/${NDK_TRIPLE}${ANDROID_API}-clang"
        CXX_BIN="$NDK_BIN/${NDK_TRIPLE}${ANDROID_API}-clang++"
        AR_BIN="$NDK_BIN/llvm-ar"
        RANLIB_BIN="$NDK_BIN/llvm-ranlib"
        export ANDROID_NDK_ROOT="$ANDROID_NDK_DIR"
        export PATH="$NDK_BIN:$PATH"
        OPENSSL_EXTRA_FLAGS=("-D__ANDROID_API__=${ANDROID_API}" -fPIC)
        CMAKE_TOOLCHAIN_ARGS+=(
            -DCMAKE_TOOLCHAIN_FILE="$ANDROID_NDK_DIR/build/cmake/android.toolchain.cmake"
            -DANDROID_ABI="$ANDROID_ABI"
            -DANDROID_PLATFORM="android-${ANDROID_API}"
            -DANDROID_STL=c++_static
            -DCMAKE_FIND_ROOT_PATH="$DEPS_PREFIX"
        )
        EXTRA_CXX_INCLUDES+=("-I$ROOT_DIR/ffi/android_compat")
        EXTRA_CXX_DEFINES+=(-DANDROID)
        ;;

    freebsd_amd64|openbsd_amd64)
        CC_BIN="${CC:-clang}"
        CXX_BIN="${CXX:-clang++}"
        AR_BIN="${AR:-ar}"
        RANLIB_BIN="${RANLIB:-ranlib}"
        OPENSSL_TARGET="BSD-x86_64"
        OPENSSL_EXTRA_FLAGS=(-fPIC)
        ;;

    *)
        echo "build_target.sh: unsupported target $PLATFORM" >&2
        exit 1
        ;;
esac

command -v "$CC_BIN" >/dev/null || { echo "missing compiler: $CC_BIN" >&2; exit 1; }
command -v "$CXX_BIN" >/dev/null || { echo "missing compiler: $CXX_BIN" >&2; exit 1; }

# ---------------------------------------------------------------------------
# 1. Static zlib -> $DEPS_PREFIX/lib/libz.a
# ---------------------------------------------------------------------------
if [[ ! -f "$DEPS_PREFIX/lib/libz.a" ]]; then
    echo ">> [$PLATFORM] building static zlib ${ZLIB_VERSION}"
    ZLIB_BUILD="$WORK_DIR/zlib-build"
    rm -rf "$ZLIB_BUILD"
    cmake $CMAKE_GEN -S "$SRC_DIR/zlib-${ZLIB_VERSION}" -B "$ZLIB_BUILD" \
        -DCMAKE_BUILD_TYPE=Release \
        -DBUILD_SHARED_LIBS=OFF \
        -DCMAKE_POSITION_INDEPENDENT_CODE=ON \
        -DZLIB_BUILD_EXAMPLES=OFF \
        -DCMAKE_INSTALL_PREFIX="$DEPS_PREFIX" \
        ${CMAKE_TOOLCHAIN_ARGS[@]+"${CMAKE_TOOLCHAIN_ARGS[@]}"}
    cmake --build "$ZLIB_BUILD" --target zlibstatic -j "$JOBS"
    mkdir -p "$DEPS_PREFIX/lib" "$DEPS_PREFIX/include"
    if [[ -f "$ZLIB_BUILD/libz.a" ]]; then
        cp "$ZLIB_BUILD/libz.a" "$DEPS_PREFIX/lib/libz.a"
    else
        cp "$ZLIB_BUILD/libzlibstatic.a" "$DEPS_PREFIX/lib/libz.a"
    fi
    cp "$SRC_DIR/zlib-${ZLIB_VERSION}/zlib.h" "$ZLIB_BUILD/zconf.h" "$DEPS_PREFIX/include/"
fi

# ---------------------------------------------------------------------------
# 2. Static OpenSSL -> $DEPS_PREFIX/lib/{libssl.a,libcrypto.a}
# ---------------------------------------------------------------------------
if [[ ! -f "$DEPS_PREFIX/lib/libssl.a" || ! -f "$DEPS_PREFIX/lib/libcrypto.a" ]]; then
    echo ">> [$PLATFORM] building static OpenSSL ${OPENSSL_VERSION} (${OPENSSL_TARGET})"
    SSL_BUILD="$WORK_DIR/openssl-build"
    rm -rf "$SSL_BUILD"
    mkdir -p "$SSL_BUILD"
    (
        cd "$SSL_BUILD"
        if [[ -n "$OPENSSL_CROSS_COMPILE" ]]; then
            export CROSS_COMPILE="$OPENSSL_CROSS_COMPILE"
        fi
        # no-autoload-config: embedded static binary must not read host /etc/ssl/openssl.cnf
        "$SRC_DIR/openssl-${OPENSSL_VERSION}/Configure" "$OPENSSL_TARGET" \
            --prefix="$DEPS_PREFIX" \
            --libdir=lib \
            --openssldir=/nonexistent \
            no-autoload-config no-shared no-module no-dso no-engine no-tests no-docs no-apps \
            ${OPENSSL_EXTRA_FLAGS[@]+"${OPENSSL_EXTRA_FLAGS[@]}"}
        "$MAKE_BIN" -j "$JOBS" build_libs
        "$MAKE_BIN" install_dev
    )
fi

# ---------------------------------------------------------------------------
# 3. Static Boost (program_options + header-only modules used by libi2pd)
# ---------------------------------------------------------------------------
BOOST_PO_LIB="$(ls "$DEPS_PREFIX"/lib/libboost_program_options*.a 2>/dev/null | head -n 1 || true)"
if [[ -z "$BOOST_PO_LIB" ]]; then
    echo ">> [$PLATFORM] building static Boost ${BOOST_VERSION} (program_options + headers)"
    BOOST_BUILD="$WORK_DIR/boost-build"
    rm -rf "$BOOST_BUILD"
    cmake $CMAKE_GEN -S "$SRC_DIR/boost-${BOOST_VERSION}" -B "$BOOST_BUILD" \
        -DCMAKE_BUILD_TYPE=Release \
        -DBUILD_SHARED_LIBS=OFF \
        -DCMAKE_POSITION_INDEPENDENT_CODE=ON \
        -DCMAKE_INSTALL_PREFIX="$DEPS_PREFIX" \
        -DBOOST_ENABLE_CMAKE=ON \
        -DBOOST_INSTALL_LAYOUT=system \
        -DBOOST_INCLUDE_LIBRARIES="program_options;atomic;asio;beast;intrusive;property_tree;unordered;algorithm;lexical_cast;endian" \
        ${CMAKE_TOOLCHAIN_ARGS[@]+"${CMAKE_TOOLCHAIN_ARGS[@]}"}
    cmake --build "$BOOST_BUILD" -j "$JOBS"
    cmake --install "$BOOST_BUILD"
    BOOST_PO_LIB="$(ls "$DEPS_PREFIX"/lib/libboost_program_options*.a | head -n 1)"
fi

BOOST_INC_DIR="$DEPS_PREFIX/include"
if [[ ! -d "$BOOST_INC_DIR/boost" ]]; then
    VERSIONED_BOOST_INC="$(ls -d "$DEPS_PREFIX"/include/boost-* 2>/dev/null | head -n 1 || true)"
    if [[ -n "$VERSIONED_BOOST_INC" ]]; then
        BOOST_INC_DIR="$VERSIONED_BOOST_INC"
    fi
fi

# ---------------------------------------------------------------------------
# 4. Static libi2pd.a (core router ONLY — no libi2pdclient, no daemon)
# ---------------------------------------------------------------------------
echo ">> [$PLATFORM] building static libi2pd.a"
I2PD_BUILD="$WORK_DIR/i2pd-build"
rm -rf "$I2PD_BUILD"

EXTRA_CMAKE_CXXFLAGS="-fPIC"
for d in ${EXTRA_CXX_DEFINES[@]+"${EXTRA_CXX_DEFINES[@]}"}; do
    EXTRA_CMAKE_CXXFLAGS+=" $d"
done
for inc in ${EXTRA_CXX_INCLUDES[@]+"${EXTRA_CXX_INCLUDES[@]}"}; do
    EXTRA_CMAKE_CXXFLAGS+=" $inc"
done

cmake $CMAKE_GEN -S "$ROOT_DIR/i2pd/build" -B "$I2PD_BUILD" \
    -DCMAKE_BUILD_TYPE=Release \
    -DBUILD_SHARED_LIBS=OFF \
    -DCMAKE_POSITION_INDEPENDENT_CODE=ON \
    -DWITH_LIBRARY=ON \
    -DWITH_BINARY=OFF \
    -DWITH_STATIC=ON \
    -DWITH_UPNP=OFF \
    -DWITH_TORRENTS=OFF \
    -DBUILD_TESTING=OFF \
    -DCMAKE_PREFIX_PATH="$DEPS_PREFIX" \
    -DOPENSSL_ROOT_DIR="$DEPS_PREFIX" \
    -DOPENSSL_USE_STATIC_LIBS=ON \
    -DZLIB_ROOT="$DEPS_PREFIX" \
    -DZLIB_INCLUDE_DIR="$DEPS_PREFIX/include" \
    -DZLIB_LIBRARY="$DEPS_PREFIX/lib/libz.a" \
    -DBoost_DIR="$DEPS_PREFIX/lib/cmake/Boost-${BOOST_VERSION}" \
    -DCMAKE_CXX_FLAGS="$EXTRA_CMAKE_CXXFLAGS" \
    ${CMAKE_TOOLCHAIN_ARGS[@]+"${CMAKE_TOOLCHAIN_ARGS[@]}"}

cmake --build "$I2PD_BUILD" --target libi2pd -j "$JOBS"

# ---------------------------------------------------------------------------
# 5. Static libi2pd_ffi.a
# ---------------------------------------------------------------------------
echo ">> [$PLATFORM] building static libi2pd_ffi.a"
FFI_FLAGS=(
    -O2 -fPIC "-std=${CXX_STD}"
    -DOPENSSL_SUPPRESS_DEPRECATED
    -Wall -Wextra -Wno-unused-parameter
    ${EXTRA_CXX_DEFINES[@]+"${EXTRA_CXX_DEFINES[@]}"}
    ${EXTRA_CXX_INCLUDES[@]+"${EXTRA_CXX_INCLUDES[@]}"}
    -I"$DEPS_PREFIX/include"
    -I"$BOOST_INC_DIR"
    -I"$ROOT_DIR/i2pd/libi2pd"
    -I"$ROOT_DIR/ffi"
)
if [[ "$PLATFORM" == "darwin_amd64" ]]; then
    FFI_FLAGS+=(-arch x86_64)
elif [[ "$PLATFORM" == "darwin_arm64" ]]; then
    FFI_FLAGS+=(-arch arm64)
fi

"$CXX_BIN" "${FFI_FLAGS[@]}" -c "$ROOT_DIR/ffi/i2pd_ffi.cpp" -o "$WORK_DIR/i2pd_ffi.o"
"$AR_BIN" rcs "$OUT_DIR/libi2pd_ffi.a" "$WORK_DIR/i2pd_ffi.o"
"$RANLIB_BIN" "$OUT_DIR/libi2pd_ffi.a"

# ---------------------------------------------------------------------------
# 6. Collect all self-contained static archives into lib/<platform>/
# ---------------------------------------------------------------------------
cp "$I2PD_BUILD/libi2pd.a" "$OUT_DIR/libi2pd.a"
cp "$BOOST_PO_LIB" "$OUT_DIR/libboost_program_options.a"
cp "$DEPS_PREFIX/lib/libssl.a" "$OUT_DIR/libssl.a"
cp "$DEPS_PREFIX/lib/libcrypto.a" "$OUT_DIR/libcrypto.a"
cp "$DEPS_PREFIX/lib/libz.a" "$OUT_DIR/libz.a"

# On Windows MinGW, copy static libstdc++.a and libwinpthread.a into OUT_DIR so
# -lstdc++ and -lpthread resolve statically without requiring libstdc++-6.dll or
# libwinpthread-1.dll beside bounce_engine.dll / Bounce.exe.
if [[ "$GOOS" == "windows" ]]; then
    LIBSTDCXX_A="$("$CXX_BIN" -print-file-name=libstdc++.a)"
    LIBWINPTHREAD_A="$("$CXX_BIN" -print-file-name=libwinpthread.a)"
    if [[ -f "$LIBSTDCXX_A" ]]; then
        cp "$LIBSTDCXX_A" "$OUT_DIR/libstdc++.a"
    fi
    if [[ -f "$LIBWINPTHREAD_A" ]]; then
        cp "$LIBWINPTHREAD_A" "$OUT_DIR/libpthread.a"
    fi
fi

echo ">> [$PLATFORM] wrote archives to $OUT_DIR:"
ls -lh "$OUT_DIR"/*.a
