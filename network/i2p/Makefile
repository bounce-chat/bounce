# Builds static libi2pd.a (core router ONLY — no libi2pdclient, no daemon, no local proxies)
# and libi2pd_ffi.a (minimal C FFI shim) that network/i2p links against via cgo.
#
#   make lib       # build for the host (linux/amd64 or linux/arm64)
#   make doctor    # inspect toolchain availability
#   make clean     # remove build artifacts and lib/
#
# Output lands in lib/<goos>_<goarch>/{libi2pd.a,libi2pd_ffi.a}. lib/ and build/ are gitignored.

I2PD_SRC := i2pd
FFI_SRC  := ffi

GOOS   ?= $(shell go env GOOS)
GOARCH ?= $(shell go env GOARCH)

PLATFORM  := $(GOOS)_$(GOARCH)
BUILD_DIR := build/$(PLATFORM)
OUT_DIR   := lib/$(PLATFORM)

CXX ?= g++
AR  ?= ar

CMAKE_GEN := $(shell command -v ninja >/dev/null 2>&1 && echo "-GNinja" || echo "")

# Build ONLY libi2pd as a static archive (-DBUILD_SHARED_LIBS=OFF) with -fPIC.
# libi2pdclient (HTTP/SOCKS/SAM/BOB/I2CP/tunnels) and daemon (webconsole/UPnP) are NOT built.
CMAKE_FLAGS := \
    -DCMAKE_BUILD_TYPE=Release \
    -DBUILD_SHARED_LIBS=OFF \
    -DWITH_LIBRARY=ON \
    -DWITH_BINARY=OFF \
    -DWITH_STATIC=OFF \
    -DWITH_UPNP=OFF \
    -DWITH_TORRENTS=OFF \
    -DBUILD_TESTING=OFF

# Match libi2pd's C++ standard (C++23 when supported, else C++20) and OpenSSL 3+ deprecation suppression.
FFI_CXXFLAGS := -O2 -fPIC -std=c++23 -DOPENSSL_SUPPRESS_DEPRECATED -DBOOST_ATOMIC_DYN_LINK -DBOOST_PROGRAM_OPTIONS_DYN_LINK -Wall -Wextra -Wno-unused-parameter

.PHONY: lib stamp doctor clean check-submodules

check-submodules:
	@test -f "$(I2PD_SRC)/build/CMakeLists.txt" || { \
	    echo "make: $(I2PD_SRC)/build/CMakeLists.txt not found."; \
	    echo "      run: git submodule update --init --recursive"; \
	    exit 1; \
	}

lib: check-submodules
	@echo ">> building libi2pd.a and libi2pd_ffi.a for $(PLATFORM)"
	@mkdir -p "$(BUILD_DIR)" "$(OUT_DIR)"
	cmake $(CMAKE_GEN) -S "$(I2PD_SRC)/build" -B "$(BUILD_DIR)/i2pd" $(CMAKE_FLAGS)
	cmake --build "$(BUILD_DIR)/i2pd" --target libi2pd
	@cp "$(BUILD_DIR)/i2pd/libi2pd.a" "$(OUT_DIR)/libi2pd.a"
	$(CXX) $(FFI_CXXFLAGS) -I"$(I2PD_SRC)/libi2pd" -I"$(FFI_SRC)" \
	    -c "$(FFI_SRC)/i2pd_ffi.cpp" -o "$(BUILD_DIR)/i2pd_ffi.o"
	$(AR) rcs "$(OUT_DIR)/libi2pd_ffi.a" "$(BUILD_DIR)/i2pd_ffi.o"
	@echo ">> wrote $(OUT_DIR)/libi2pd.a and $(OUT_DIR)/libi2pd_ffi.a"
	@$(MAKE) --no-print-directory stamp

stamp:
	@GOOS= GOARCH= CGO_ENABLED= GOFLAGS= go run ./tools/stamp

doctor:
	@echo "target:    $(PLATFORM)"
	@echo "cxx:       $$(command -v $(CXX) >/dev/null && $(CXX) --version | head -n 1 || echo MISSING)"
	@echo "cmake:     $$(command -v cmake >/dev/null && cmake --version | head -n 1 || echo MISSING)"
	@echo "ninja:     $$(command -v ninja >/dev/null && echo ok || echo 'not found (will use make)')"
	@echo "openssl:   $$(pkg-config --modversion openssl 2>/dev/null || echo MISSING)"
	@echo "zlib:      $$(pkg-config --modversion zlib 2>/dev/null || echo MISSING)"
	@echo "boost:     $$(grep -m1 BOOST_LIB_VERSION /usr/include/boost/version.hpp 2>/dev/null || echo MISSING)"
	@echo "submodule: $$(test -f $(I2PD_SRC)/build/CMakeLists.txt && echo ok || echo MISSING)"

clean:
	rm -rf build lib
