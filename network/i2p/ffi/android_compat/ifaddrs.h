#pragma once

// Bounce targets Android API 29+, where Bionic ships <ifaddrs.h> natively (since API 24).
// libi2pd/util.cpp uses `#include "ifaddrs.h"` under `#ifdef ANDROID` for legacy API < 24 shims;
// forwarding via #include_next lets upstream libi2pd compile unmodified on NDK API 24+.
#include_next <ifaddrs.h>
