//! The C ABI consumed by the cgo bindings in `go-arti`.
//!
//! Conventions, uniform across the surface:
//!
//!   * Handles are opaque pointers (`*mut Client`, `*mut OnionHandle`,
//!     `*mut Stream`, `*mut CancelToken`); every one must be released with its
//!     matching `*_free` function.
//!   * Structured values cross as JSON `char*`; the caller frees them with
//!     [`arti_string_free`]. A NULL return means "nothing" (not an error)
//!     unless the function also has an `err_out`.
//!   * Fallible calls take `err_out`; on failure they return NULL/-1 and store
//!     an owned message there, which the caller frees with
//!     [`arti_string_free`].
//!   * Panics are trapped at the boundary and converted to errors: an embedded
//!     library has no business aborting its host process.

use std::ffi::{c_char, c_int, CStr, CString};
use std::panic::{catch_unwind, AssertUnwindSafe};
use std::sync::Arc;
use std::time::Duration;

use crate::client::Client;
use crate::onion::{AddRequest, OnionListener};
use crate::stream::{CancelToken, IoError, Stream, IO_CLOSED, IO_ERR, IO_OK, IO_TIMEOUT};

/// Opaque handle behind `arti_onion_t`.
pub struct OnionHandle(Arc<OnionListener>);

/// Allocate a C string, returning NULL if it cannot be represented.
fn to_c_string(s: &str) -> *mut c_char {
    match CString::new(s) {
        Ok(v) => v.into_raw(),
        Err(_) => std::ptr::null_mut(),
    }
}

/// Store an owned error message in `err_out`, if the caller supplied one.
///
/// # Safety
/// `err_out` must be null or point to a writable `*mut c_char`.
unsafe fn set_err(err_out: *mut *mut c_char, msg: &str) {
    if !err_out.is_null() {
        *err_out = to_c_string(msg);
    }
}

/// Borrow a handle, or return `$default` if it is NULL.
macro_rules! handle_or {
    ($ptr:expr, $ty:ty, $default:expr) => {
        match unsafe { ($ptr as *const $ty).as_ref() } {
            Some(v) => v,
            None => return $default,
        }
    };
}

/// Run `body`, converting a panic into an error message.
fn guard<T>(err_out: *mut *mut c_char, fallback: T, body: impl FnOnce() -> T) -> T {
    match catch_unwind(AssertUnwindSafe(body)) {
        Ok(v) => v,
        Err(_) => {
            unsafe { set_err(err_out, "internal error: arti panicked") };
            fallback
        }
    }
}

/// Read a required C string argument.
///
/// # Safety
/// `ptr` must be null or a NUL-terminated C string.
unsafe fn required_str<'a>(ptr: *const c_char, what: &str) -> Result<&'a str, String> {
    if ptr.is_null() {
        return Err(format!("{what} must not be null"));
    }
    CStr::from_ptr(ptr)
        .to_str()
        .map_err(|_| format!("{what} must be valid UTF-8"))
}

/// Return the version of Arti backing this library.
#[no_mangle]
pub extern "C" fn arti_version() -> *const c_char {
    // Static and NUL-terminated, so the caller never frees it.
    crate::ARTI_VERSION_C.as_ptr() as *const c_char
}

/// Create a client from a JSON configuration blob.
///
/// Returns NULL on failure, with a message in `err_out`.
///
/// # Safety
/// `config_json` must be a NUL-terminated C string; `err_out` must be null or
/// point to a writable `*mut c_char`.
#[no_mangle]
pub unsafe extern "C" fn arti_client_new(
    config_json: *const c_char,
    err_out: *mut *mut c_char,
) -> *mut Client {
    guard(err_out, std::ptr::null_mut(), || {
        let json = match required_str(config_json, "config") {
            Ok(v) => v,
            Err(e) => {
                set_err(err_out, &e);
                return std::ptr::null_mut();
            }
        };
        match Client::new(json) {
            Ok(c) => Box::into_raw(Box::new(c)),
            Err(e) => {
                set_err(err_out, &e);
                std::ptr::null_mut()
            }
        }
    })
}

/// Start the client's background tasks. Does not block or bind local sockets.
///
/// Returns 0 on success, -1 on failure.
///
/// # Safety
/// `client` must come from [`arti_client_new`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_client_start(
    client: *mut Client,
    err_out: *mut *mut c_char,
) -> c_int {
    guard(err_out, -1, || {
        let client = handle_or!(client, Client, {
            set_err(err_out, "client must not be null");
            -1
        });
        match client.start() {
            Ok(()) => 0,
            Err(e) => {
                set_err(err_out, &e);
                -1
            }
        }
    })
}

/// Block until the client is shut down.
///
/// # Safety
/// `client` must come from [`arti_client_new`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_client_wait(client: *mut Client) -> c_int {
    guard(std::ptr::null_mut(), -1, || {
        let client = handle_or!(client, Client, -1);
        client.wait();
        0
    })
}

/// Ask the client to stop, unblocking [`arti_client_wait`], dials, accepts,
/// and open streams.
///
/// # Safety
/// `client` must come from [`arti_client_new`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_client_shutdown(client: *mut Client) {
    guard(std::ptr::null_mut(), (), || {
        if let Some(client) = unsafe { (client as *const Client).as_ref() } {
            client.shutdown();
        }
    })
}

/// Release a client handle.
///
/// # Safety
/// `client` must come from [`arti_client_new`] and must not be used again.
#[no_mangle]
pub unsafe extern "C" fn arti_client_free(client: *mut Client) {
    if client.is_null() {
        return;
    }
    let _ = catch_unwind(AssertUnwindSafe(|| {
        let client = Box::from_raw(client);
        client.shutdown();
        drop(client);
    }));
}

/// Return the current bootstrap phase as JSON, or NULL.
///
/// # Safety
/// `client` must come from [`arti_client_new`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_bootstrap_status(client: *mut Client) -> *mut c_char {
    guard(std::ptr::null_mut(), std::ptr::null_mut(), || {
        let client = handle_or!(client, Client, std::ptr::null_mut());
        match serde_json::to_string(&client.bootstrap_status()) {
            Ok(s) => to_c_string(&s),
            Err(_) => std::ptr::null_mut(),
        }
    })
}

/// Enable (non-zero) or disable (zero) use of the Tor network.
///
/// Returns 0 on success, -1 on failure.
///
/// # Safety
/// `client` must come from [`arti_client_new`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_set_network_enabled(
    client: *mut Client,
    enabled: c_int,
    err_out: *mut *mut c_char,
) -> c_int {
    guard(err_out, -1, || {
        let client = handle_or!(client, Client, {
            set_err(err_out, "client must not be null");
            -1
        });
        match client.set_network_enabled(enabled != 0) {
            Ok(()) => 0,
            Err(e) => {
                set_err(err_out, &e);
                -1
            }
        }
    })
}

/// Return 1 if the network is enabled, 0 if not, -1 on a null handle.
///
/// # Safety
/// `client` must come from [`arti_client_new`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_network_enabled(client: *mut Client) -> c_int {
    guard(std::ptr::null_mut(), -1, || {
        let client = handle_or!(client, Client, -1);
        c_int::from(client.network_enabled())
    })
}

/// Create a one-shot cancellation token for blocking calls like
/// [`arti_client_connect`].
#[no_mangle]
pub extern "C" fn arti_cancel_new() -> *mut CancelToken {
    guard(std::ptr::null_mut(), std::ptr::null_mut(), || {
        Box::into_raw(Box::new(CancelToken::new()))
    })
}

/// Trigger a cancellation token. Idempotent.
///
/// # Safety
/// `cancel` must be null or come from [`arti_cancel_new`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_cancel_trigger(cancel: *mut CancelToken) {
    guard(std::ptr::null_mut(), (), || {
        if let Some(tok) = unsafe { (cancel as *const CancelToken).as_ref() } {
            tok.cancel();
        }
    })
}

/// Free a cancellation token.
///
/// # Safety
/// `cancel` must be null or come from [`arti_cancel_new`] and must not be used again.
#[no_mangle]
pub unsafe extern "C" fn arti_cancel_free(cancel: *mut CancelToken) {
    if cancel.is_null() {
        return;
    }
    let _ = catch_unwind(AssertUnwindSafe(|| {
        drop(Box::from_raw(cancel));
    }));
}

/// Open an outbound Tor stream directly to `host:port`.
///
/// Returns an owned stream handle on success, or NULL with a message in
/// `err_out`. `cancel` may be NULL.
///
/// # Safety
/// `client` must come from [`arti_client_new`]; `host` must be a NUL-terminated
/// UTF-8 string; `cancel` must be null or come from [`arti_cancel_new`].
#[no_mangle]
pub unsafe extern "C" fn arti_client_connect(
    client: *mut Client,
    host: *const c_char,
    port: u16,
    cancel: *mut CancelToken,
    err_out: *mut *mut c_char,
) -> *mut Stream {
    guard(err_out, std::ptr::null_mut(), || {
        let client = handle_or!(client, Client, {
            set_err(err_out, "client must not be null");
            std::ptr::null_mut()
        });
        let host = match required_str(host, "host") {
            Ok(v) => v,
            Err(e) => {
                set_err(err_out, &e);
                return std::ptr::null_mut();
            }
        };
        let cancel_ref = unsafe { (cancel as *const CancelToken).as_ref() };
        match client.connect(host, port, cancel_ref) {
            Ok(stream) => Box::into_raw(Box::new(stream)),
            Err(IoError::Closed) => {
                set_err(err_out, "tor client is closed");
                std::ptr::null_mut()
            }
            Err(IoError::Timeout) => {
                set_err(err_out, "dial timed out");
                std::ptr::null_mut()
            }
            Err(IoError::Other(msg)) => {
                set_err(err_out, &msg);
                std::ptr::null_mut()
            }
        }
    })
}

/// Launch an onion service and return an in-process listener handle.
///
/// Writes the JSON metadata response to `resp_out` (caller frees with
/// [`arti_string_free`]). Returns NULL on failure with a message in `err_out`.
///
/// # Safety
/// `client` must come from [`arti_client_new`]; `req_json` must be a
/// NUL-terminated C string; `resp_out` and `err_out` must be null or writable.
#[no_mangle]
pub unsafe extern "C" fn arti_onion_listen(
    client: *mut Client,
    req_json: *const c_char,
    resp_out: *mut *mut c_char,
    err_out: *mut *mut c_char,
) -> *mut OnionHandle {
    guard(err_out, std::ptr::null_mut(), || {
        let client = handle_or!(client, Client, {
            set_err(err_out, "client must not be null");
            std::ptr::null_mut()
        });
        let json = match required_str(req_json, "request") {
            Ok(v) => v,
            Err(e) => {
                set_err(err_out, &e);
                return std::ptr::null_mut();
            }
        };
        let req: AddRequest = match serde_json::from_str(json) {
            Ok(v) => v,
            Err(e) => {
                set_err(err_out, &format!("invalid request: {e}"));
                return std::ptr::null_mut();
            }
        };
        let (resp, listener) = match client.onion_listen(&req) {
            Ok(v) => v,
            Err(e) => {
                set_err(err_out, &e);
                return std::ptr::null_mut();
            }
        };
        let encoded = match serde_json::to_string(&resp) {
            Ok(s) => s,
            Err(e) => {
                listener.close();
                set_err(err_out, &format!("cannot encode response: {e}"));
                return std::ptr::null_mut();
            }
        };
        if !resp_out.is_null() {
            *resp_out = to_c_string(&encoded);
        }
        Box::into_raw(Box::new(OnionHandle(listener)))
    })
}

/// Block until an inbound connection arrives on `onion`, or `onion` closes.
///
/// On success returns an owned stream handle and writes the virtual port into
/// `port_out` (if non-null). When closed, sets `*closed_out = 1` (if non-null)
/// and returns NULL. On other errors, sets `err_out` and returns NULL.
///
/// # Safety
/// `onion` must come from [`arti_onion_listen`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_onion_accept(
    onion: *mut OnionHandle,
    port_out: *mut u16,
    closed_out: *mut c_int,
    err_out: *mut *mut c_char,
) -> *mut Stream {
    guard(err_out, std::ptr::null_mut(), || {
        if !closed_out.is_null() {
            *closed_out = 0;
        }
        let onion = handle_or!(onion, OnionHandle, {
            if !closed_out.is_null() {
                *closed_out = 1;
            }
            std::ptr::null_mut()
        });
        match onion.0.accept() {
            Ok((stream, port)) => {
                if !port_out.is_null() {
                    *port_out = port;
                }
                Box::into_raw(Box::new(stream))
            }
            Err(IoError::Closed) => {
                if !closed_out.is_null() {
                    *closed_out = 1;
                }
                std::ptr::null_mut()
            }
            Err(IoError::Timeout) => {
                set_err(err_out, "accept timed out");
                std::ptr::null_mut()
            }
            Err(IoError::Other(msg)) => {
                set_err(err_out, &msg);
                std::ptr::null_mut()
            }
        }
    })
}

/// Stop publishing `onion` and unblock any in-flight [`arti_onion_accept`].
///
/// # Safety
/// `onion` must be null or come from [`arti_onion_listen`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_onion_close(onion: *mut OnionHandle) {
    guard(std::ptr::null_mut(), (), || {
        if let Some(onion) = unsafe { (onion as *const OnionHandle).as_ref() } {
            onion.0.close();
        }
    })
}

/// Release an onion listener handle. Implies [`arti_onion_close`].
///
/// # Safety
/// `onion` must be null or come from [`arti_onion_listen`] and must not be used again.
#[no_mangle]
pub unsafe extern "C" fn arti_onion_free(onion: *mut OnionHandle) {
    if onion.is_null() {
        return;
    }
    let _ = catch_unwind(AssertUnwindSafe(|| {
        let onion = Box::from_raw(onion);
        onion.0.close();
        drop(onion);
    }));
}

/// Read up to `len` bytes from `stream` into `buf`.
///
/// Writes bytes read to `*out_n` (0 on EOF). Returns [`IO_OK`], [`IO_TIMEOUT`],
/// [`IO_CLOSED`], or [`IO_ERR`] (with a message in `err_out`).
///
/// # Safety
/// `stream` must come from [`arti_client_connect`] or [`arti_onion_accept`];
/// `buf` must point to `len` writable bytes when `len > 0`.
#[no_mangle]
pub unsafe extern "C" fn arti_stream_read(
    stream: *mut Stream,
    buf: *mut u8,
    len: usize,
    out_n: *mut usize,
    err_out: *mut *mut c_char,
) -> c_int {
    guard(err_out, IO_ERR, || {
        if !out_n.is_null() {
            *out_n = 0;
        }
        let stream = handle_or!(stream, Stream, IO_CLOSED);
        let slice = if len == 0 {
            &mut [][..]
        } else if buf.is_null() {
            set_err(err_out, "buffer must not be null");
            return IO_ERR;
        } else {
            unsafe { std::slice::from_raw_parts_mut(buf, len) }
        };
        match stream.read(slice) {
            Ok(n) => {
                if !out_n.is_null() {
                    *out_n = n;
                }
                IO_OK
            }
            Err(IoError::Timeout) => IO_TIMEOUT,
            Err(IoError::Closed) => IO_CLOSED,
            Err(IoError::Other(msg)) => {
                set_err(err_out, &msg);
                IO_ERR
            }
        }
    })
}

/// Write `len` bytes from `buf` to `stream` and flush.
///
/// Writes bytes transferred to `*out_n`. Returns [`IO_OK`], [`IO_TIMEOUT`],
/// [`IO_CLOSED`], or [`IO_ERR`] (with a message in `err_out`).
///
/// # Safety
/// `stream` must come from [`arti_client_connect`] or [`arti_onion_accept`];
/// `buf` must point to `len` readable bytes when `len > 0`.
#[no_mangle]
pub unsafe extern "C" fn arti_stream_write(
    stream: *mut Stream,
    buf: *const u8,
    len: usize,
    out_n: *mut usize,
    err_out: *mut *mut c_char,
) -> c_int {
    guard(err_out, IO_ERR, || {
        if !out_n.is_null() {
            *out_n = 0;
        }
        let stream = handle_or!(stream, Stream, IO_CLOSED);
        let slice = if len == 0 {
            &[][..]
        } else if buf.is_null() {
            set_err(err_out, "buffer must not be null");
            return IO_ERR;
        } else {
            unsafe { std::slice::from_raw_parts(buf, len) }
        };
        match stream.write(slice) {
            Ok(n) => {
                if !out_n.is_null() {
                    *out_n = n;
                }
                IO_OK
            }
            Err((n, err)) => {
                if !out_n.is_null() {
                    *out_n = n;
                }
                match err {
                    IoError::Timeout => IO_TIMEOUT,
                    IoError::Closed => IO_CLOSED,
                    IoError::Other(msg) => {
                        set_err(err_out, &msg);
                        IO_ERR
                    }
                }
            }
        }
    })
}

/// Set the read deadline relative to now, in nanoseconds (`< 0` clears,
/// `0` expires immediately, `> 0` expires `rel_ns` nanoseconds from now).
///
/// # Safety
/// `stream` must be null or a live handle.
#[no_mangle]
pub unsafe extern "C" fn arti_stream_set_read_deadline(stream: *mut Stream, rel_ns: i64) {
    guard(std::ptr::null_mut(), (), || {
        if let Some(stream) = unsafe { (stream as *const Stream).as_ref() } {
            stream.set_read_deadline(rel_ns);
        }
    })
}

/// Set the write deadline relative to now, in nanoseconds (`< 0` clears,
/// `0` expires immediately, `> 0` expires `rel_ns` nanoseconds from now).
///
/// # Safety
/// `stream` must be null or a live handle.
#[no_mangle]
pub unsafe extern "C" fn arti_stream_set_write_deadline(stream: *mut Stream, rel_ns: i64) {
    guard(std::ptr::null_mut(), (), || {
        if let Some(stream) = unsafe { (stream as *const Stream).as_ref() } {
            stream.set_write_deadline(rel_ns);
        }
    })
}

/// Close `stream` and unblock any in-flight reads or writes. Idempotent.
///
/// # Safety
/// `stream` must be null or a live handle.
#[no_mangle]
pub unsafe extern "C" fn arti_stream_close(stream: *mut Stream) {
    guard(std::ptr::null_mut(), (), || {
        if let Some(stream) = unsafe { (stream as *const Stream).as_ref() } {
            stream.close();
        }
    })
}

/// Release a stream handle. Implies [`arti_stream_close`].
///
/// # Safety
/// `stream` must be null or a live handle and must not be used again.
#[no_mangle]
pub unsafe extern "C" fn arti_stream_free(stream: *mut Stream) {
    if stream.is_null() {
        return;
    }
    let _ = catch_unwind(AssertUnwindSafe(|| {
        let stream = Box::from_raw(stream);
        stream.close();
        drop(stream);
    }));
}

/// Wait up to `timeout_ms` for the next asynchronous event.
///
/// Returns the event as JSON, or NULL if none arrived in time.
///
/// # Safety
/// `client` must come from [`arti_client_new`] and not yet be freed.
#[no_mangle]
pub unsafe extern "C" fn arti_next_event(client: *mut Client, timeout_ms: c_int) -> *mut c_char {
    guard(std::ptr::null_mut(), std::ptr::null_mut(), || {
        let client = handle_or!(client, Client, std::ptr::null_mut());
        let timeout = Duration::from_millis(timeout_ms.max(0) as u64);
        match client.next_event(timeout) {
            Some(ev) => match serde_json::to_string(&ev) {
                Ok(s) => to_c_string(&s),
                Err(_) => std::ptr::null_mut(),
            },
            None => std::ptr::null_mut(),
        }
    })
}

/// Start collecting Arti's log records, at the given `EnvFilter` directives.
///
/// Returns 0 if the subscriber was installed, -1 if one was already present -
/// including one belonging to the host application, which is left alone.
/// Records are then drained with [`arti_next_log`].
///
/// This is process-wide: `tracing` permits only one subscriber.
///
/// # Safety
/// `directives` must be a NUL-terminated C string.
#[no_mangle]
pub unsafe extern "C" fn arti_log_enable(directives: *const c_char) -> c_int {
    guard(std::ptr::null_mut(), -1, || {
        let directives = match required_str(directives, "log directives") {
            Ok(v) => v,
            Err(_) => return -1,
        };
        // Mirroring to stderr stays tied to LIBTOR_LOG; a caller asking for
        // records wants them delivered, not printed behind its back.
        if crate::logs::install(directives, false) {
            0
        } else {
            -1
        }
    })
}

/// Wait up to `timeout_ms` for the next log record, as JSON:
///
///   {"level":"INFO","target":"tor_dirmgr","message":"..."}
///
/// Returns NULL if none arrived in time.
#[no_mangle]
pub extern "C" fn arti_next_log(timeout_ms: c_int) -> *mut c_char {
    guard(std::ptr::null_mut(), std::ptr::null_mut(), || {
        let timeout = Duration::from_millis(timeout_ms.max(0) as u64);
        match crate::logs::next(timeout) {
            Some(record) => match serde_json::to_string(&record) {
                Ok(s) => to_c_string(&s),
                Err(_) => std::ptr::null_mut(),
            },
            None => std::ptr::null_mut(),
        }
    })
}

/// Derive the 32-byte public key from a 64-byte expanded secret key.
///
/// Writes into `out`, which must have room for 32 bytes. Returns 0 on success,
/// -1 on failure.
///
/// # Safety
/// `secret` must point to `secret_len` readable bytes, and `out` to 32
/// writable bytes.
#[no_mangle]
pub unsafe extern "C" fn arti_public_key(
    secret: *const u8,
    secret_len: usize,
    out: *mut u8,
) -> c_int {
    guard(std::ptr::null_mut(), -1, || {
        if secret.is_null() || out.is_null() {
            return -1;
        }
        let secret = unsafe { std::slice::from_raw_parts(secret, secret_len) };
        match crate::onion::public_key_of(secret) {
            Some(public) => {
                unsafe { std::ptr::copy_nonoverlapping(public.as_ptr(), out, public.len()) };
                0
            }
            None => -1,
        }
    })
}

/// Sign a message with a 64-byte expanded ed25519 secret key.
///
/// Writes the 64-byte signature into `out`. Returns 0 on success, -1 on
/// failure.
///
/// # Safety
/// `secret` and `message` must point to the given number of readable bytes,
/// and `out` to 64 writable bytes.
#[no_mangle]
pub unsafe extern "C" fn arti_sign(
    secret: *const u8,
    secret_len: usize,
    message: *const u8,
    message_len: usize,
    out: *mut u8,
) -> c_int {
    guard(std::ptr::null_mut(), -1, || {
        if secret.is_null() || out.is_null() {
            return -1;
        }
        let secret = unsafe { std::slice::from_raw_parts(secret, secret_len) };
        // A zero-length message is legitimate, but from_raw_parts still needs a
        // non-null, aligned pointer.
        let message = if message_len == 0 {
            &[][..]
        } else if message.is_null() {
            return -1;
        } else {
            unsafe { std::slice::from_raw_parts(message, message_len) }
        };
        match crate::onion::sign_with_expanded(secret, message) {
            Some(sig) => {
                unsafe { std::ptr::copy_nonoverlapping(sig.as_ptr(), out, sig.len()) };
                0
            }
            None => -1,
        }
    })
}

/// Free a string returned by this library.
///
/// # Safety
/// `s` must be null, or a pointer previously returned by one of the functions
/// in this module (but not [`arti_version`], whose result is static).
#[no_mangle]
pub unsafe extern "C" fn arti_string_free(s: *mut c_char) {
    if !s.is_null() {
        drop(CString::from_raw(s));
    }
}

#[cfg(test)]
mod test {
    use super::*;

    #[test]
    fn version_is_nul_terminated_and_named() {
        let v = unsafe { CStr::from_ptr(arti_version()) }.to_str().unwrap();
        assert!(v.starts_with("Arti "), "got {v:?}");
    }

    #[test]
    fn null_handles_are_rejected_not_dereferenced() {
        let mut err: *mut c_char = std::ptr::null_mut();
        let mut out_n: usize = 99;
        let mut closed: c_int = 0;
        let mut port: u16 = 0;
        let mut buf = [0u8; 8];
        unsafe {
            assert_eq!(arti_client_start(std::ptr::null_mut(), &mut err), -1);
            assert!(!err.is_null());
            arti_string_free(err);
            err = std::ptr::null_mut();

            assert!(arti_bootstrap_status(std::ptr::null_mut()).is_null());
            assert_eq!(arti_network_enabled(std::ptr::null_mut()), -1);
            assert_eq!(arti_client_wait(std::ptr::null_mut()), -1);

            let host = CString::new("example.onion").unwrap();
            assert!(arti_client_connect(
                std::ptr::null_mut(),
                host.as_ptr(),
                80,
                std::ptr::null_mut(),
                &mut err
            )
            .is_null());
            assert!(!err.is_null());
            arti_string_free(err);
            err = std::ptr::null_mut();

            assert!(
                arti_onion_accept(std::ptr::null_mut(), &mut port, &mut closed, &mut err).is_null()
            );
            assert_eq!(closed, 1);

            assert_eq!(
                arti_stream_read(
                    std::ptr::null_mut(),
                    buf.as_mut_ptr(),
                    buf.len(),
                    &mut out_n,
                    &mut err
                ),
                IO_CLOSED
            );
            assert_eq!(out_n, 0);

            assert_eq!(
                arti_stream_write(
                    std::ptr::null_mut(),
                    buf.as_ptr(),
                    buf.len(),
                    &mut out_n,
                    &mut err
                ),
                IO_CLOSED
            );

            // Must be no-ops rather than crashes.
            arti_cancel_trigger(std::ptr::null_mut());
            arti_cancel_free(std::ptr::null_mut());
            arti_onion_close(std::ptr::null_mut());
            arti_onion_free(std::ptr::null_mut());
            arti_stream_set_read_deadline(std::ptr::null_mut(), -1);
            arti_stream_set_write_deadline(std::ptr::null_mut(), -1);
            arti_stream_close(std::ptr::null_mut());
            arti_stream_free(std::ptr::null_mut());
            arti_client_free(std::ptr::null_mut());
            arti_string_free(std::ptr::null_mut());
        }
    }

    #[test]
    fn bad_config_reports_an_error() {
        let mut err: *mut c_char = std::ptr::null_mut();
        let cfg = CString::new("{}").unwrap();
        let handle = unsafe { arti_client_new(cfg.as_ptr(), &mut err) };
        assert!(handle.is_null());
        assert!(!err.is_null());
        let msg = unsafe { CStr::from_ptr(err) }.to_str().unwrap().to_string();
        assert!(msg.contains("data_directory"), "got {msg:?}");
        unsafe { arti_string_free(err) };
    }
}
