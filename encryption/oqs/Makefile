# Builds minimal static liboqs.a (HQC-5 + MAYO-5 only, no OpenSSL) that
# encryption/oqs links against via cgo.
#
#   make lib                   # build for the host
#   make lib GOOS=windows      # cross-compile Windows (MinGW)
#   make android               # build every Android ABI (needs NDK)
#   make all                   # build all non-mobile targets
#   make doctor                # inspect toolchain availability
#   make clean                 # remove build artifacts and lib/
#
# Output lands in lib/<goos>_<goarch>/{liboqs.a,include/oqs/...}. lib/ is gitignored.

OQS_SRC := liboqs
OQS_ALGS := KEM_hqc_5;SIG_mayo_5

GOOS   ?= $(shell go env GOOS)
GOARCH ?= $(shell go env GOARCH)

PLATFORM  := $(GOOS)_$(GOARCH)
BUILD_DIR := build/$(PLATFORM)
OUT_DIR   := lib/$(PLATFORM)

TARGETS         := linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64
ANDROID_TARGETS := android_arm64 android_arm android_amd64 android_386

ANDROID_API ?= 21
ANDROID_NDK_DIR ?= $(firstword $(wildcard \
    $(ANDROID_NDK_HOME) $(ANDROID_NDK_ROOT) $(ANDROID_NDK) \
    $(ANDROID_HOME)/ndk/* $(ANDROID_SDK_ROOT)/ndk/* \
    /opt/android-ndk $(HOME)/Android/Sdk/ndk/* $(HOME)/Android/sdk/ndk/*))

ANDROID_ABI_arm64 := arm64-v8a
ANDROID_ABI_arm   := armeabi-v7a
ANDROID_ABI_amd64 := x86_64
ANDROID_ABI_386   := x86

CMAKE_COMMON := \
    -DCMAKE_BUILD_TYPE=Release \
    -DBUILD_SHARED_LIBS=OFF \
    -DOQS_USE_OPENSSL=OFF \
    -DOQS_BUILD_ONLY_LIB=ON \
    -DOQS_DIST_BUILD=ON \
    -DOQS_MINIMAL_BUILD="$(OQS_ALGS)"

# Pick Ninja if present; fall back to Unix Makefiles (e.g. minimal BSD boxes).
CMAKE_GEN := $(shell command -v ninja >/dev/null 2>&1 && echo "-GNinja" || echo "")

CMAKE_TARGET_FLAGS :=

ifeq ($(PLATFORM),windows_amd64)
ifneq ($(OS),Windows_NT)
WINDOWS_CROSS_CC ?= x86_64-w64-mingw32-gcc
CMAKE_TARGET_FLAGS := \
    -DCMAKE_SYSTEM_NAME=Windows \
    -DCMAKE_SYSTEM_PROCESSOR=AMD64 \
    -DCMAKE_C_COMPILER=$(WINDOWS_CROSS_CC) \
    -DCMAKE_ASM_COMPILER=$(WINDOWS_CROSS_CC) \
    -DCMAKE_RC_COMPILER=x86_64-w64-mingw32-windres
endif
endif

ifeq ($(PLATFORM),linux_arm64)
ifneq ($(shell uname -m),aarch64)
LINUX_CROSS_CC ?= aarch64-linux-gnu-gcc
CMAKE_TARGET_FLAGS := \
    -DCMAKE_SYSTEM_NAME=Linux \
    -DCMAKE_SYSTEM_PROCESSOR=aarch64 \
    -DCMAKE_C_COMPILER=$(LINUX_CROSS_CC) \
    -DCMAKE_ASM_COMPILER=$(LINUX_CROSS_CC)
endif
endif

ifeq ($(GOOS),darwin)
ifeq ($(shell uname -s),Darwin)
DARWIN_ARCH := $(if $(filter arm64,$(GOARCH)),arm64,x86_64)
CMAKE_TARGET_FLAGS := -DCMAKE_OSX_ARCHITECTURES=$(DARWIN_ARCH)
endif
endif

ifeq ($(GOOS),android)
CMAKE_TARGET_FLAGS := \
    -DCMAKE_TOOLCHAIN_FILE=$(ANDROID_NDK_DIR)/build/cmake/android.toolchain.cmake \
    -DANDROID_ABI=$(ANDROID_ABI_$(GOARCH)) \
    -DANDROID_PLATFORM=android-$(ANDROID_API)
endif

.PHONY: lib all android stamp doctor clean check-submodules check-cross check-android

check-submodules:
	@test -f "$(OQS_SRC)/CMakeLists.txt" || { \
	    echo "make: $(OQS_SRC)/CMakeLists.txt not found."; \
	    echo "      run: git submodule update --init --recursive"; \
	    exit 1; \
	}

check-android:
ifeq ($(GOOS),android)
ifeq ($(ANDROID_NDK_DIR),)
	$(error no Android NDK found; set ANDROID_NDK_HOME to your NDK directory)
endif
endif

check-cross:
ifdef WINDOWS_CROSS_CC
	@command -v $(WINDOWS_CROSS_CC) >/dev/null || { \
	    echo "make: $(WINDOWS_CROSS_CC) not found (install mingw-w64-gcc)."; \
	    exit 1; \
	}
endif
ifdef LINUX_CROSS_CC
	@command -v $(LINUX_CROSS_CC) >/dev/null || { \
	    echo "make: $(LINUX_CROSS_CC) not found (install aarch64-linux-gnu-gcc)."; \
	    exit 1; \
	}
endif

lib: check-submodules check-android check-cross
	@echo ">> building liboqs.a for $(PLATFORM) ($(OQS_ALGS))"
	@rm -rf "$(BUILD_DIR)" "$(OUT_DIR)"
	@mkdir -p "$(OUT_DIR)"
	cmake $(CMAKE_GEN) -S "$(OQS_SRC)" -B "$(BUILD_DIR)" \
	    $(CMAKE_COMMON) \
	    $(CMAKE_TARGET_FLAGS) \
	    -DCMAKE_INSTALL_PREFIX="$(CURDIR)/$(OUT_DIR)"
	cmake --build "$(BUILD_DIR)"
	cmake --install "$(BUILD_DIR)"
	@# Normalize archive location: some distros install to lib64/ instead of lib/.
	@if [ -f "$(OUT_DIR)/lib64/liboqs.a" ] && [ ! -f "$(OUT_DIR)/lib/liboqs.a" ]; then \
	    mkdir -p "$(OUT_DIR)/lib"; \
	    mv "$(OUT_DIR)/lib64/liboqs.a" "$(OUT_DIR)/lib/liboqs.a"; \
	fi
	@mv "$(OUT_DIR)/lib/liboqs.a" "$(OUT_DIR)/liboqs.a"
	@rm -rf "$(OUT_DIR)/lib" "$(OUT_DIR)/lib64"
	@echo ">> wrote $(OUT_DIR)/liboqs.a"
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
	@echo "target:      $(PLATFORM)"
	@echo "cmake:       $$(command -v cmake >/dev/null && cmake --version | head -n 1 || echo MISSING)"
	@echo "ninja:       $$(command -v ninja >/dev/null && echo ok || echo 'not found (will use make)')"
	@echo "submodule:   $$(test -f $(OQS_SRC)/CMakeLists.txt && echo ok || echo MISSING)"
	@echo "android ndk: $(if $(ANDROID_NDK_DIR),$(ANDROID_NDK_DIR),none found)"

clean:
	rm -rf build lib
