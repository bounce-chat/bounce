//go:build (linux && !android) || android || darwin || windows || freebsd || openbsd

package i2p

// Static cgo bindings for embedded libi2pd + libi2pd_ffi.
//
// Run `cd network/i2p && make fetch-deps && make lib` to build the self-contained
// static archives under lib/<goos>_<goarch>/ for the host, `make lib GOOS=windows`
// for Windows MinGW, `make lib GOOS=linux GOARCH=arm64` for Linux ARM64, or
// `make android` for Android ABIs.
//
// The `!android` and `!ios` exclusions are load-bearing: Go sets the `linux`
// build tag for GOOS=android and `darwin` for GOOS=ios.

/*
#cgo CFLAGS: -I${SRCDIR}/ffi

#cgo linux,amd64,!android LDFLAGS: -L${SRCDIR}/lib/linux_amd64
#cgo linux,arm64,!android LDFLAGS: -L${SRCDIR}/lib/linux_arm64
#cgo darwin,amd64,!ios    LDFLAGS: -L${SRCDIR}/lib/darwin_amd64
#cgo darwin,arm64,!ios    LDFLAGS: -L${SRCDIR}/lib/darwin_arm64
#cgo windows,amd64        LDFLAGS: -L${SRCDIR}/lib/windows_amd64
#cgo android,arm64        LDFLAGS: -L${SRCDIR}/lib/android_arm64
#cgo android,arm          LDFLAGS: -L${SRCDIR}/lib/android_arm
#cgo android,amd64        LDFLAGS: -L${SRCDIR}/lib/android_amd64
#cgo android,386          LDFLAGS: -L${SRCDIR}/lib/android_386
#cgo freebsd,amd64        LDFLAGS: -L${SRCDIR}/lib/freebsd_amd64
#cgo openbsd,amd64        LDFLAGS: -L${SRCDIR}/lib/openbsd_amd64

#cgo linux,!android LDFLAGS: -li2pd_ffi -li2pd -lboost_program_options -lssl -lcrypto -lz -lstdc++ -lpthread -lm -ldl
#cgo android        LDFLAGS: -li2pd_ffi -li2pd -lboost_program_options -lssl -lcrypto -lz -lc++_static -lc++abi -lm -ldl -llog
#cgo darwin,!ios    LDFLAGS: -li2pd_ffi -li2pd -lboost_program_options -lssl -lcrypto -lz -lc++ -framework Security -framework CoreFoundation
#cgo windows        LDFLAGS: -li2pd_ffi -li2pd -lboost_program_options -lssl -lcrypto -lz -lstdc++ -lws2_32 -lwsock32 -liphlpapi -lcrypt32 -lbcrypt -lgdi32 -lole32 -luuid -lpthread
#cgo freebsd        LDFLAGS: -li2pd_ffi -li2pd -lboost_program_options -lssl -lcrypto -lz -lc++ -lpthread -lm
#cgo openbsd        LDFLAGS: -li2pd_ffi -li2pd -lboost_program_options -lssl -lcrypto -lz -lc++ -lc++abi -lpthread -lm

#include <stdlib.h>
#include "i2pd_ffi.h"
*/
import "C"

import (
	"errors"
	"io"
	"os"
	"time"
	"unsafe"
)

// Fingerprint returns the source hash stamped when libi2pd.a and libi2pd_ffi.a were built.
// Referencing libi2pdFingerprint keeps it in the package object so Go relinks on rebuild.
func Fingerprint() string {
	return libi2pdFingerprint
}

// ProviderVersion returns the compiled i2pd version string.
func ProviderVersion() string {
	return "i2pd " + C.GoString(C.i2pd_version())
}

// Supported reports whether the embedded i2pd FFI backend is compiled on this platform.
func Supported() bool {
	return true
}

type ffiConfig struct {
	DataDir            string
	CertsDir           string
	PrivateKeys        []byte
	LocalPort          uint16
	InboundLength      int
	OutboundLength     int
	InboundQuantity    int
	OutboundQuantity   int
	EnableIPv4         bool
	EnableIPv6         bool
	EnableRelay        bool
	RelayBandwidthKBps int
	RelayShareRatio    int
	MaxTransitTunnels  uint32
	LogLevel           string
}

type ffiStream struct {
	ptr *C.i2pd_stream_t
}

func takeCError(cErr *C.char, fallback string) error {
	if cErr != nil {
		msg := C.GoString(cErr)
		C.i2pd_free_string(cErr)
		if msg != "" {
			return errors.New(msg)
		}
	}
	return errors.New(fallback)
}

func ffiStart(cfg ffiConfig) error {
	cDataDir := C.CString(cfg.DataDir)
	defer C.free(unsafe.Pointer(cDataDir))

	cCertsDir := C.CString(cfg.CertsDir)
	defer C.free(unsafe.Pointer(cCertsDir))

	logLevel := cfg.LogLevel
	if logLevel == "" {
		logLevel = "warn"
	}
	cLogLevel := C.CString(logLevel)
	defer C.free(unsafe.Pointer(cLogLevel))

	var cKeys unsafe.Pointer
	var keyPtr *C.uint8_t
	if len(cfg.PrivateKeys) > 0 {
		cKeys = C.CBytes(cfg.PrivateKeys)
		defer func() {
			clear(unsafe.Slice((*byte)(cKeys), len(cfg.PrivateKeys)))
			C.free(cKeys)
		}()
		keyPtr = (*C.uint8_t)(cKeys)
	}

	cCfg := C.i2pd_config_t{
		data_dir:             cDataDir,
		certs_dir:            cCertsDir,
		private_keys:         keyPtr,
		private_keys_len:     C.size_t(len(cfg.PrivateKeys)),
		local_port:           C.uint16_t(cfg.LocalPort),
		inbound_length:       C.int(cfg.InboundLength),
		outbound_length:      C.int(cfg.OutboundLength),
		inbound_quantity:     C.int(cfg.InboundQuantity),
		outbound_quantity:    C.int(cfg.OutboundQuantity),
		enable_ipv4:          boolToCInt(cfg.EnableIPv4),
		enable_ipv6:          boolToCInt(cfg.EnableIPv6),
		enable_relay:         boolToCInt(cfg.EnableRelay),
		relay_bandwidth_kbps: C.int(cfg.RelayBandwidthKBps),
		relay_share_ratio:    C.int(cfg.RelayShareRatio),
		max_transit_tunnels:  C.uint32_t(cfg.MaxTransitTunnels),
		log_level:            cLogLevel,
	}

	var cErr *C.char
	rc := C.i2pd_start(&cCfg, &cErr)
	if rc != C.I2PD_OK {
		return takeCError(cErr, "i2pd_start failed")
	}
	return nil
}

func ffiStop() {
	C.i2pd_stop()
}

func ffiSetOnline(online bool) {
	C.i2pd_set_online(boolToCInt(online))
}

func ffiStatus() Stats {
	var s C.i2pd_status_t
	C.i2pd_get_status(&s)
	return Stats{
		RouterRunning:             s.router_running != 0,
		DestinationReady:          s.destination_ready != 0,
		NetworkStatus:             int(s.network_status),
		KnownRouters:              uint32(s.known_routers),
		ActivePeers:               uint32(s.active_peers),
		InboundTunnels:            uint32(s.inbound_tunnels),
		OutboundTunnels:           uint32(s.outbound_tunnels),
		TunnelCreationSuccessRate: int(s.tunnel_creation_success_rate),
		TotalReceivedBytes:        uint64(s.total_received_bytes),
		TotalSentBytes:            uint64(s.total_sent_bytes),
		InBandwidthBps:            uint32(s.in_bandwidth_bps),
		OutBandwidthBps:           uint32(s.out_bandwidth_bps),
	}
}

func ffiAccept(timeout time.Duration) (*ffiStream, error) {
	var out *C.i2pd_stream_t
	var cErr *C.char
	rc := C.i2pd_accept(durationToTimeoutMs(timeout), &out, &cErr)
	switch rc {
	case C.I2PD_OK:
		return &ffiStream{ptr: out}, nil
	case C.I2PD_ERR_TIMEOUT:
		return nil, os.ErrDeadlineExceeded
	case C.I2PD_ERR_CLOSED:
		return nil, errStreamClosed
	default:
		return nil, takeCError(cErr, "i2pd_accept failed")
	}
}

func ffiDial(b32 string, port uint16, timeout time.Duration) (*ffiStream, error) {
	cAddr := C.CString(b32)
	defer C.free(unsafe.Pointer(cAddr))

	var out *C.i2pd_stream_t
	var cErr *C.char
	rc := C.i2pd_dial(cAddr, C.uint16_t(port), durationToTimeoutMs(timeout), &out, &cErr)
	switch rc {
	case C.I2PD_OK:
		return &ffiStream{ptr: out}, nil
	case C.I2PD_ERR_TIMEOUT:
		return nil, os.ErrDeadlineExceeded
	case C.I2PD_ERR_CLOSED:
		return nil, errNetworkStopped
	default:
		return nil, takeCError(cErr, "i2pd_dial failed")
	}
}

func (s *ffiStream) Read(buf []byte, timeout time.Duration) (int, error) {
	if len(buf) == 0 {
		return 0, nil
	}
	var n C.size_t
	var cErr *C.char
	rc := C.i2pd_stream_read(s.ptr, (*C.uint8_t)(unsafe.Pointer(&buf[0])), C.size_t(len(buf)), durationToTimeoutMs(timeout), &n, &cErr)
	switch rc {
	case C.I2PD_OK:
		return int(n), nil
	case C.I2PD_ERR_EOF:
		return 0, io.EOF
	case C.I2PD_ERR_TIMEOUT:
		return 0, os.ErrDeadlineExceeded
	case C.I2PD_ERR_CLOSED:
		return 0, errStreamClosed
	default:
		return 0, takeCError(cErr, "i2pd_stream_read failed")
	}
}

func (s *ffiStream) Write(buf []byte, timeout time.Duration) (int, error) {
	if len(buf) == 0 {
		return 0, nil
	}
	var n C.size_t
	var cErr *C.char
	rc := C.i2pd_stream_write(s.ptr, (*C.uint8_t)(unsafe.Pointer(&buf[0])), C.size_t(len(buf)), durationToTimeoutMs(timeout), &n, &cErr)
	switch rc {
	case C.I2PD_OK:
		return int(n), nil
	case C.I2PD_ERR_TIMEOUT:
		return int(n), os.ErrDeadlineExceeded
	case C.I2PD_ERR_CLOSED:
		return int(n), errStreamClosed
	default:
		return int(n), takeCError(cErr, "i2pd_stream_write failed")
	}
}

func (s *ffiStream) Close() {
	if s != nil && s.ptr != nil {
		C.i2pd_stream_close(s.ptr)
	}
}

func (s *ffiStream) Free() {
	if s != nil && s.ptr != nil {
		C.i2pd_stream_free(s.ptr)
		s.ptr = nil
	}
}

func (s *ffiStream) RemoteB32() string {
	if s == nil || s.ptr == nil {
		return ""
	}
	var buf [64]C.char
	n := C.i2pd_stream_remote_b32(s.ptr, &buf[0], C.size_t(len(buf)))
	if n <= 0 {
		return ""
	}
	return C.GoStringN(&buf[0], n)
}

func ffiPopLog(timeout time.Duration) (string, bool) {
	var buf [4096]C.char
	n := C.i2pd_pop_log(&buf[0], C.size_t(len(buf)), durationToTimeoutMs(timeout))
	if n < 0 {
		return "", false
	}
	if n == 0 {
		return "", true
	}
	return C.GoStringN(&buf[0], n), true
}

func ffiValidatePrivateKeys(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errInvalidPrivateKey
	}
	var b32 [64]C.char
	var cErr *C.char
	rc := C.i2pd_validate_private_keys((*C.uint8_t)(unsafe.Pointer(&raw[0])), C.size_t(len(raw)), &b32[0], C.size_t(len(b32)), &cErr)
	if rc != C.I2PD_OK {
		return "", takeCError(cErr, "i2pd_validate_private_keys failed")
	}
	return C.GoString(&b32[0]), nil
}

func boolToCInt(v bool) C.int {
	if v {
		return 1
	}
	return 0
}

func durationToTimeoutMs(d time.Duration) C.int {
	if d < 0 {
		return -1
	}
	if d == 0 {
		return 0
	}
	ms := d.Milliseconds()
	if ms == 0 {
		return 1
	}
	if ms > 2_000_000_000 {
		return 2_000_000_000
	}
	return C.int(ms)
}
