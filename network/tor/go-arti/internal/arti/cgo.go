package arti

// cgo bindings for the static Arti library built from rust/arti-ffi.
//
// The link flags point at the archives under lib/<goos>_<goarch>/ at the
// repository root, two levels up from this package.
// Run `make lib` to (re)build one for the host; see the README for the
// cross-compilation matrix.
//
// Windows must be built for the *-pc-windows-gnu targets: cgo links with
// MinGW, so an MSVC-target .lib will not resolve here.
//
// The `!android` and `!ios` exclusions are load-bearing rather than tidiness:
// Go sets the `linux` build tag for GOOS=android and the `darwin` tag for
// GOOS=ios, so without them an Android build would silently link the glibc
// archive, and an iOS build the macOS one.

/*
#cgo CFLAGS: -I${SRCDIR}

#cgo linux,amd64,!android  LDFLAGS: -L${SRCDIR}/../../lib/linux_amd64
#cgo linux,arm64,!android  LDFLAGS: -L${SRCDIR}/../../lib/linux_arm64
#cgo darwin,amd64,!ios     LDFLAGS: -L${SRCDIR}/../../lib/darwin_amd64
#cgo darwin,arm64,!ios     LDFLAGS: -L${SRCDIR}/../../lib/darwin_arm64
#cgo windows,amd64         LDFLAGS: -L${SRCDIR}/../../lib/windows_amd64
#cgo openbsd,amd64         LDFLAGS: -L${SRCDIR}/../../lib/openbsd_amd64
#cgo freebsd,amd64         LDFLAGS: -L${SRCDIR}/../../lib/freebsd_amd64
#cgo android,arm64         LDFLAGS: -L${SRCDIR}/../../lib/android_arm64
#cgo android,arm           LDFLAGS: -L${SRCDIR}/../../lib/android_arm
#cgo android,amd64         LDFLAGS: -L${SRCDIR}/../../lib/android_amd64
#cgo android,386           LDFLAGS: -L${SRCDIR}/../../lib/android_386
#cgo ios,arm64             LDFLAGS: -L${SRCDIR}/../../lib/ios_arm64

#cgo linux,!android LDFLAGS: -larti_ffi -lm -ldl -lpthread
// Bionic folds libpthread and librt into libc, and has no -lpthread to link.
#cgo android        LDFLAGS: -larti_ffi -lm -ldl -llog
// This list is what `rustc --print native-static-libs` reports for
// x86_64-unknown-openbsd, minus -lc which the compiler driver adds itself.
// It is longer than the Linux one for two reasons worth knowing:
//
//   * -lc++abi provides the unwinder. OpenBSD's toolchain is LLVM, so the
//     _Unwind_* symbols Rust's panic machinery needs come from libc++abi
//     rather than libgcc. Omitting it fails the link with ~11k undefined
//     references to _Unwind_Resume alone.
//   * -lexecinfo backs std's backtrace support, and -lutil and -lcompiler_rt
//     are pulled in by std as well.
//
// There is deliberately no -ldl: OpenBSD has no libdl, because dlopen and
// friends live in libc, and asking for it fails the link outright.
#cgo openbsd        LDFLAGS: -larti_ffi -lpthread -lc++abi -lm -lutil -lexecinfo -lcompiler_rt
// FreeBSD's list, from the same command for x86_64-unknown-freebsd and again
// minus -lc. Almost none of the OpenBSD line transfers, so it is derived
// rather than copied:
//
//   * -lgcc_s provides the unwinder here. FreeBSD pairs libc++ with libcxxrt
//     and ships no libc++abi at all, so the OpenBSD spelling does not just
//     misname the library - it names one that does not exist.
//   * -lgeom, -lkvm, -lmemstat, -lprocstat and -ldevstat come from sysinfo,
//     which arrives via tor-memquota to read total system memory. sysinfo asks
//     for none of them on OpenBSD, which is why that line is so much shorter.
//   * no -lcompiler_rt, which OpenBSD does need: rustc does not ask for it
//     here.
//
// There is no -ldl, matching OpenBSD, because dlopen lives in libc. FreeBSD
// does ship a stub libdl.so for portability, so unlike OpenBSD asking for it
// would link rather than fail - it is simply pointless, which is why the libdl
// guard in internal/buildcheck stays OpenBSD-only.
#cgo freebsd        LDFLAGS: -larti_ffi -lgeom -lrt -lutil -lexecinfo -lkvm -lmemstat -lprocstat -ldevstat -lpthread -lgcc_s -lm
// macOS's list, from the same command for x86_64-apple-darwin, minus -lSystem,
// -lc and -lm, which the compiler driver adds itself:
//
//   * -framework IOKit is sysinfo again, the dependency behind FreeBSD's extra
//     libraries: its Apple backend reads CPU and platform details out of the
//     IORegistry. Without it the link fails with undefined _IOServiceMatching,
//     _IORegistryEntryCreateCFProperty and the rest of that family.
//   * -liconv is on rustc's list, so it is here, although nothing currently
//     fails to resolve without it.
//
// -framework Security is not on rustc's list. It is kept from before the list
// was derived rather than removed on the strength of one architecture's output.
#cgo darwin,!ios    LDFLAGS: -larti_ffi -framework IOKit -framework CoreFoundation -framework Security -liconv
#cgo ios            LDFLAGS: -larti_ffi -framework CoreFoundation -framework Security
#cgo windows        LDFLAGS: -larti_ffi -lws2_32 -luserenv -lbcrypt -lntdll -ladvapi32 -lcrypt32 -lsecur32

#include <stdlib.h>
#include "arti_ffi.h"
*/
import "C"

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"
)

// artiClient is a handle on the Rust-side client.
//
// The handle is guarded because it outlives a single goroutine: calls run
// concurrently while Close eventually frees it. Every call holds the read lock
// for its duration, and Close signals Shutdown (under the read lock) before
// acquiring the write lock to free the handle, so blocked calls wake up and
// release their read lock before free runs.
type artiClient struct {
	mu     sync.RWMutex
	handle *C.arti_client_t
}

// errClosed is returned once the client has been released.
var errClosed = errors.New("tor client is closed")

// providerVersion returns the Arti version this binary was linked against.
func providerVersion() string {
	return C.GoString(C.arti_version())
}

// newArtiClient creates a client from the JSON configuration blob.
func newArtiClient(configJSON string) (*artiClient, error) {
	cfg := C.CString(configJSON)
	defer C.free(unsafe.Pointer(cfg))

	var cerr *C.char
	handle := C.arti_client_new(cfg, &cerr)
	if handle == nil {
		return nil, takeErr(cerr, "failed to create tor client")
	}
	c := &artiClient{handle: handle}
	// A caller that drops the client without closing it should not leak the
	// Rust-side client and its runtime threads.
	runtime.SetFinalizer(c, func(c *artiClient) { c.free() })
	return c, nil
}

// start brings up the background tasks. It does not block.
func (c *artiClient) start() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return errClosed
	}
	var cerr *C.char
	if C.arti_client_start(c.handle, &cerr) != 0 {
		return takeErr(cerr, "failed to start tor")
	}
	return nil
}

// Shutdown asks the client to stop, unblocking dials, accepts, and streams.
func (c *artiClient) Shutdown() {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return
	}
	C.arti_client_shutdown(c.handle)
}

// free releases the handle. It is idempotent.
func (c *artiClient) free() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handle != nil {
		C.arti_client_free(c.handle)
		c.handle = nil
	}
	runtime.SetFinalizer(c, nil)
}

// Version returns the Arti version string.
func (c *artiClient) Version() string { return providerVersion() }

// BootstrapStatus queries the current bootstrap snapshot.
func (c *artiClient) BootstrapStatus() (bootstrapStatus, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var status bootstrapStatus
	if c.handle == nil {
		return status, errClosed
	}
	raw := takeString(C.arti_bootstrap_status(c.handle))
	if raw == "" {
		return status, errors.New("no bootstrap status available")
	}
	if err := json.Unmarshal([]byte(raw), &status); err != nil {
		return status, fmt.Errorf("malformed bootstrap status: %w", err)
	}
	return status, nil
}

// SetNetworkEnabled enables or disables Tor network activity.
func (c *artiClient) SetNetworkEnabled(enabled bool) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return errClosed
	}
	var flag C.int
	if enabled {
		flag = 1
	}
	var cerr *C.char
	if C.arti_set_network_enabled(c.handle, flag, &cerr) != 0 {
		return takeErr(cerr, "failed to change network state")
	}
	return nil
}

// NetworkEnabled reports whether Tor network activity is enabled.
func (c *artiClient) NetworkEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return false
	}
	return C.arti_network_enabled(c.handle) == 1
}

// Connect opens an outbound Tor stream directly over FFI.
func (c *artiClient) Connect(host string, port uint16, address string, cancel *cancelToken) (*artiConn, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return nil, errClosed
	}

	chost := C.CString(host)
	defer C.free(unsafe.Pointer(chost))

	var cancelHandle *C.arti_cancel_t
	if cancel != nil {
		cancel.mu.RLock()
		defer cancel.mu.RUnlock()
		cancelHandle = cancel.handle
	}

	var cerr *C.char
	stream := C.arti_client_connect(c.handle, chost, C.uint16_t(port), cancelHandle, &cerr)
	if stream == nil {
		return nil, takeErr(cerr, "failed to connect through tor")
	}
	return newArtiConn(stream, streamAddr("tor"), streamAddr(address)), nil
}

// OnionListen launches an onion service and returns its metadata and listener.
func (c *artiClient) OnionListen(req onionAddRequest) (onionAddResponse, *artiOnion, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var resp onionAddResponse
	if c.handle == nil {
		return resp, nil, errClosed
	}

	encoded, err := json.Marshal(req)
	if err != nil {
		return resp, nil, fmt.Errorf("cannot encode onion request: %w", err)
	}
	creq := C.CString(string(encoded))
	defer C.free(unsafe.Pointer(creq))

	var cresp *C.char
	var cerr *C.char
	handle := C.arti_onion_listen(c.handle, creq, &cresp, &cerr)
	if handle == nil {
		takeString(cresp)
		return resp, nil, takeErr(cerr, "failed to create onion service")
	}
	raw := takeString(cresp)
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		C.arti_onion_free(handle)
		return resp, nil, fmt.Errorf("malformed onion response: %w", err)
	}
	return resp, newArtiOnion(handle), nil
}

// NextEvent waits up to timeout for the next asynchronous event.
func (c *artiClient) NextEvent(timeout time.Duration) (*artiEvent, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return nil, errClosed
	}
	ms := timeout.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	raw := takeString(C.arti_next_event(c.handle, C.int(ms)))
	if raw == "" {
		return nil, nil
	}
	var ev artiEvent
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return nil, fmt.Errorf("malformed event: %w", err)
	}
	return &ev, nil
}

// cancelToken wraps a one-shot Rust cancellation token so context.AfterFunc
// can wake an in-flight dial without racing free.
type cancelToken struct {
	mu     sync.RWMutex
	handle *C.arti_cancel_t
}

func newCancelToken() *cancelToken {
	return &cancelToken{handle: C.arti_cancel_new()}
}

func (t *cancelToken) cancel() {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.handle != nil {
		C.arti_cancel_trigger(t.handle)
	}
}

func (t *cancelToken) free() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.handle != nil {
		C.arti_cancel_free(t.handle)
		t.handle = nil
	}
}

// artiOnion wraps a Rust-side OnionListener handle.
type artiOnion struct {
	mu        sync.RWMutex
	handle    *C.arti_onion_t
	closeOnce sync.Once
}

func newArtiOnion(handle *C.arti_onion_t) *artiOnion {
	o := &artiOnion{handle: handle}
	runtime.SetFinalizer(o, func(o *artiOnion) { o.Close() })
	return o
}

// Accept waits for the next inbound stream on the onion service.
func (o *artiOnion) Accept(serviceID string, fallbackPort int) (net.Conn, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.handle == nil {
		return nil, &net.OpError{
			Op:   "accept",
			Net:  "tcp",
			Addr: onionAddr{id: serviceID, port: fallbackPort},
			Err:  net.ErrClosed,
		}
	}

	var port C.uint16_t
	var closed C.int
	var cerr *C.char
	stream := C.arti_onion_accept(o.handle, &port, &closed, &cerr)
	if stream == nil {
		if closed != 0 {
			return nil, &net.OpError{
				Op:   "accept",
				Net:  "tcp",
				Addr: onionAddr{id: serviceID, port: fallbackPort},
				Err:  net.ErrClosed,
			}
		}
		return nil, &net.OpError{
			Op:   "accept",
			Net:  "tcp",
			Addr: onionAddr{id: serviceID, port: fallbackPort},
			Err:  takeErr(cerr, "failed to accept onion stream"),
		}
	}

	return newArtiConn(stream, onionAddr{id: serviceID, port: int(port)}, streamAddr("tor")), nil
}

// Close stops publishing, wakes any blocked Accept, and releases the handle.
func (o *artiOnion) Close() error {
	o.closeOnce.Do(func() {
		o.mu.RLock()
		if o.handle != nil {
			C.arti_onion_close(o.handle)
		}
		o.mu.RUnlock()

		o.mu.Lock()
		if o.handle != nil {
			C.arti_onion_free(o.handle)
			o.handle = nil
		}
		runtime.SetFinalizer(o, nil)
		o.mu.Unlock()
	})
	return nil
}

// artiConn implements net.Conn over an in-process Rust Arti stream handle.
type artiConn struct {
	mu         sync.RWMutex
	handle     *C.arti_stream_t
	closeOnce  sync.Once
	localAddr  net.Addr
	remoteAddr net.Addr
}

func newArtiConn(handle *C.arti_stream_t, localAddr, remoteAddr net.Addr) *artiConn {
	c := &artiConn{
		handle:     handle,
		localAddr:  localAddr,
		remoteAddr: remoteAddr,
	}
	runtime.SetFinalizer(c, func(c *artiConn) { c.Close() })
	return c
}

func (c *artiConn) opErr(op string, err error) error {
	return &net.OpError{
		Op:     op,
		Net:    "tcp",
		Source: c.localAddr,
		Addr:   c.remoteAddr,
		Err:    err,
	}
}

func (c *artiConn) Read(p []byte) (int, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return 0, c.opErr("read", net.ErrClosed)
	}

	bufPtr := (*C.uchar)(unsafe.Pointer(&emptyMessage[0]))
	if len(p) > 0 {
		bufPtr = (*C.uchar)(unsafe.Pointer(&p[0]))
	}

	var outN C.size_t
	var cerr *C.char
	rc := C.arti_stream_read(c.handle, bufPtr, C.size_t(len(p)), &outN, &cerr)
	n := int(outN)
	switch rc {
	case C.ARTI_IO_OK:
		if len(p) > 0 && n == 0 {
			return 0, io.EOF
		}
		return n, nil
	case C.ARTI_IO_TIMEOUT:
		return n, c.opErr("read", os.ErrDeadlineExceeded)
	case C.ARTI_IO_CLOSED:
		return n, c.opErr("read", net.ErrClosed)
	default:
		return n, c.opErr("read", takeErr(cerr, "stream read failed"))
	}
}

func (c *artiConn) Write(p []byte) (int, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return 0, c.opErr("write", net.ErrClosed)
	}

	bufPtr := (*C.uchar)(unsafe.Pointer(&emptyMessage[0]))
	if len(p) > 0 {
		bufPtr = (*C.uchar)(unsafe.Pointer(&p[0]))
	}

	var outN C.size_t
	var cerr *C.char
	rc := C.arti_stream_write(c.handle, bufPtr, C.size_t(len(p)), &outN, &cerr)
	n := int(outN)
	switch rc {
	case C.ARTI_IO_OK:
		return n, nil
	case C.ARTI_IO_TIMEOUT:
		return n, c.opErr("write", os.ErrDeadlineExceeded)
	case C.ARTI_IO_CLOSED:
		return n, c.opErr("write", net.ErrClosed)
	default:
		return n, c.opErr("write", takeErr(cerr, "stream write failed"))
	}
}

func (c *artiConn) Close() error {
	c.closeOnce.Do(func() {
		c.mu.RLock()
		if c.handle != nil {
			C.arti_stream_close(c.handle)
		}
		c.mu.RUnlock()

		c.mu.Lock()
		if c.handle != nil {
			C.arti_stream_free(c.handle)
			c.handle = nil
		}
		runtime.SetFinalizer(c, nil)
		c.mu.Unlock()
	})
	return nil
}

func (c *artiConn) LocalAddr() net.Addr  { return c.localAddr }
func (c *artiConn) RemoteAddr() net.Addr { return c.remoteAddr }

func (c *artiConn) SetDeadline(t time.Time) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return c.opErr("set", net.ErrClosed)
	}
	ns := relDeadlineNanos(t)
	C.arti_stream_set_read_deadline(c.handle, ns)
	C.arti_stream_set_write_deadline(c.handle, ns)
	return nil
}

func (c *artiConn) SetReadDeadline(t time.Time) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return c.opErr("set", net.ErrClosed)
	}
	C.arti_stream_set_read_deadline(c.handle, relDeadlineNanos(t))
	return nil
}

func (c *artiConn) SetWriteDeadline(t time.Time) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.handle == nil {
		return c.opErr("set", net.ErrClosed)
	}
	C.arti_stream_set_write_deadline(c.handle, relDeadlineNanos(t))
	return nil
}

func relDeadlineNanos(t time.Time) C.int64_t {
	if t.IsZero() {
		return -1
	}
	d := time.Until(t)
	if d <= 0 {
		return 0
	}
	return C.int64_t(d.Nanoseconds())
}

// streamAddr is a net.Addr for an in-process Tor stream endpoint.
type streamAddr string

func (streamAddr) Network() string  { return "tcp" }
func (a streamAddr) String() string { return string(a) }

// takeString converts an owned C string to Go and frees it.
func takeString(s *C.char) string {
	if s == nil {
		return ""
	}
	defer C.arti_string_free(s)
	return C.GoString(s)
}

// takeErr builds an error from an owned C string, falling back to fallback if
// the library did not supply a message.
func takeErr(cerr *C.char, fallback string) error {
	if msg := takeString(cerr); msg != "" {
		return errors.New(msg)
	}
	return errors.New(fallback)
}

// publicFromExpanded derives the public key for an expanded secret key.
func publicFromExpanded(secret []byte) (ed25519.PublicKey, error) {
	out := make([]byte, PublicKeySize)
	rc := C.arti_public_key(
		(*C.uchar)(unsafe.Pointer(&secret[0])),
		C.size_t(len(secret)),
		(*C.uchar)(unsafe.Pointer(&out[0])),
	)
	if rc != 0 {
		return nil, errors.New("arti: not a valid ed25519 secret key")
	}
	return ed25519.PublicKey(out), nil
}

// signExpanded signs a message with an expanded secret key.
func signExpanded(secret, message []byte) ([]byte, error) {
	// from_raw_parts needs a non-null pointer even for an empty message.
	msgPtr := (*C.uchar)(nil)
	if len(message) > 0 {
		msgPtr = (*C.uchar)(unsafe.Pointer(&message[0]))
	} else {
		msgPtr = (*C.uchar)(unsafe.Pointer(&emptyMessage[0]))
	}

	out := make([]byte, SignatureSize)
	rc := C.arti_sign(
		(*C.uchar)(unsafe.Pointer(&secret[0])),
		C.size_t(len(secret)),
		msgPtr,
		C.size_t(len(message)),
		(*C.uchar)(unsafe.Pointer(&out[0])),
	)
	if rc != 0 {
		return nil, errors.New("arti: not a valid ed25519 secret key")
	}
	return out, nil
}

// emptyMessage backs the pointer handed across for a zero-length buffer.
var emptyMessage = [1]byte{}

// enableLogging installs Arti's log subscriber at the given filter.
func enableLogging(directives string) error {
	cdir := C.CString(directives)
	defer C.free(unsafe.Pointer(cdir))

	if C.arti_log_enable(cdir) != 0 {
		return errors.New("arti: a log subscriber is already installed")
	}
	return nil
}

// nextLogRecord waits up to timeout for the next log record.
func nextLogRecord(timeout time.Duration) (*LogRecord, error) {
	ms := timeout.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	raw := takeString(C.arti_next_log(C.int(ms)))
	if raw == "" {
		return nil, nil
	}
	var record LogRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return nil, fmt.Errorf("arti: malformed log record: %w", err)
	}
	return &record, nil
}
