# Builds self-contained static archives (libi2pd.a, libi2pd_ffi.a, libboost_program_options.a,
# libssl.a, libcrypto.a, libz.a) that network/i2p links against via cgo.
#
#   make fetch-deps                # download & verify OpenSSL, Boost, zlib sources once
#   make lib                       # build for the host
#   make lib GOOS=windows          # cross-compile Windows amd64 (MinGW)
#   make lib GOOS=linux GOARCH=arm64 # cross-compile Linux arm64
#   make android                   # build all Android ABIs (needs Android NDK)
#   make all                       # build host-crossable desktop targets
#   make doctor                    # inspect toolchain availability
#   make clean                     # remove build artifacts and lib/
#
# Output lands in lib/<goos>_<goarch>/*.a. lib/ and build/ are gitignored.

I2PD_SRC := i2pd

GOOS   ?= $(shell go env GOOS)
GOARCH ?= $(shell go env GOARCH)

PLATFORM := $(GOOS)_$(GOARCH)

TARGETS         := linux_amd64 linux_arm64 windows_amd64
ANDROID_TARGETS := android_arm64 android_arm android_amd64 android_386

ANDROID_API ?= 29
ANDROID_NDK_DIR ?= $(firstword $(wildcard \
    $(ANDROID_NDK_HOME) $(ANDROID_NDK_ROOT) $(ANDROID_NDK) \
    $(ANDROID_HOME)/ndk/* $(ANDROID_SDK_ROOT)/ndk/* \
    /opt/android-ndk $(HOME)/Android/Sdk/ndk/* $(HOME)/Android/sdk/ndk/*))

.PHONY: fetch-deps ensure-deps lib all android stamp doctor clean check-submodules

check-submodules:
	@test -f "$(I2PD_SRC)/build/CMakeLists.txt" || { \
	    echo "make: $(I2PD_SRC)/build/CMakeLists.txt not found."; \
	    echo "      run: git submodule update --init --recursive"; \
	    exit 1; \
	}

fetch-deps:
	@bash scripts/fetch_deps.sh

ensure-deps:
	@test -d build/src/openssl-3.5.8 && test -d build/src/boost-1.92.0 && test -d build/src/zlib-1.3.1 || bash scripts/fetch_deps.sh

lib: check-submodules ensure-deps
	@ANDROID_API="$(ANDROID_API)" ANDROID_NDK_DIR="$(ANDROID_NDK_DIR)" \
	    bash scripts/build_target.sh "$(GOOS)" "$(GOARCH)"
	@$(MAKE) --no-print-directory stamp

stamp:
	@GOOS= GOARCH= CGO_ENABLED= GOFLAGS= go run ./tools/stamp

all:
	@for target in $(TARGETS); do \
	    goos=$${target%_*}; goarch=$${target#*_}; \
	    $(MAKE) lib GOOS=$$goos GOARCH=$$goarch || exit 1; \
	done

android:
	@for target in $(ANDROID_TARGETS); do \
	    goos=$${target%_*}; goarch=$${target#*_}; \
	    $(MAKE) lib GOOS=$$goos GOARCH=$$goarch || exit 1; \
	done

doctor:
	@echo "target:        $(PLATFORM)"
	@echo "host g++:      $$(command -v g++ >/dev/null && g++ --version | head -n 1 || echo MISSING)"
	@echo "mingw g++:     $$(command -v x86_64-w64-mingw32-g++ >/dev/null && x86_64-w64-mingw32-g++ --version | head -n 1 || echo MISSING)"
	@echo "aarch64 g++:   $$(command -v aarch64-linux-gnu-g++ >/dev/null && aarch64-linux-gnu-g++ --version | head -n 1 || echo MISSING)"
	@echo "cmake:         $$(command -v cmake >/dev/null && cmake --version | head -n 1 || echo MISSING)"
	@echo "ninja:         $$(command -v ninja >/dev/null && echo ok || echo 'not found (will use make)')"
	@echo "perl:          $$(command -v perl >/dev/null && echo ok || echo MISSING)"
	@echo "android ndk:   $(if $(ANDROID_NDK_DIR),$(ANDROID_NDK_DIR),none found)"
	@echo "submodule:     $$(test -f $(I2PD_SRC)/build/CMakeLists.txt && echo ok || echo MISSING)"
	@echo "deps cached:   $$(test -d build/src/openssl-3.5.8 && test -d build/src/boost-1.92.0 && test -d build/src/zlib-1.3.1 && echo ok || echo 'run make fetch-deps')"

clean:
	rm -rf build lib
