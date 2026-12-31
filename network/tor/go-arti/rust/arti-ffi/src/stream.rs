//! In-process bidirectional streams and cancellation tokens across the FFI
//! boundary.
//!
//! Both outbound connections (`TorClient::connect`) and accepted onion-service
//! connections (`StreamRequest::accept`) produce an `arti_client::DataStream`.
//! Wrapping that stream here avoids binding any localhost TCP socket for
//! SOCKS5 or onion reverse-proxying: bytes cross directly through FFI into
//! Go's `net.Conn` implementation.

use std::ffi::c_int;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use arti_client::DataStream;
use futures::io::{AsyncRead, AsyncReadExt as _, AsyncWrite, AsyncWriteExt as _};
use tokio::runtime::Runtime;
use tokio::sync::{watch, Mutex};
use tokio::time::Instant;

/// Stream I/O succeeded (`out_n == 0` on read means EOF).
pub const IO_OK: c_int = 0;
/// Stream I/O failed with an error message in `err_out`.
pub const IO_ERR: c_int = -1;
/// Stream I/O timed out because its read or write deadline expired.
pub const IO_TIMEOUT: c_int = -2;
/// Stream I/O was aborted because the stream or client was closed.
pub const IO_CLOSED: c_int = -3;

/// Maximum time a background close task spends flushing a Tor `END` cell
/// before dropping the stream unconditionally.
const CLOSE_FLUSH_TIMEOUT: Duration = Duration::from_secs(2);

/// Failure reasons for stream and listener operations.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum IoError {
    /// The stream, listener, or owning client was closed.
    Closed,
    /// The configured deadline elapsed before the operation completed.
    Timeout,
    /// Any other I/O or protocol error.
    Other(String),
}

/// A one-shot cancellation handle shared across the FFI boundary.
///
/// Go hooks `context.AfterFunc(ctx, tok.cancel)` onto a `CancelToken` so
/// cancelling a `DialContext` immediately aborts the in-flight Arti connect
/// future instead of waiting for a fixed timeout.
pub struct CancelToken {
    tx: watch::Sender<bool>,
}

impl CancelToken {
    /// Create a fresh, untriggered token.
    pub fn new() -> Self {
        let (tx, _rx) = watch::channel(false);
        Self { tx }
    }

    /// Trigger cancellation, waking every task watching this token.
    pub fn cancel(&self) {
        self.tx.send_replace(true);
    }

    /// Report whether cancellation has already been triggered.
    pub fn is_cancelled(&self) -> bool {
        *self.tx.borrow()
    }

    /// Subscribe to cancellation notifications.
    pub fn subscribe(&self) -> watch::Receiver<bool> {
        self.tx.subscribe()
    }
}

impl Default for CancelToken {
    fn default() -> Self {
        Self::new()
    }
}

/// Resolve once a `watch::Receiver<bool>` observes `true` (or its sender drops).
pub(crate) async fn await_signal(rx: &mut watch::Receiver<bool>) {
    loop {
        if *rx.borrow_and_update() {
            return;
        }
        if rx.changed().await.is_err() {
            return;
        }
    }
}

/// Resolve once the watched deadline has elapsed, re-arming automatically if
/// Go updates, extends, or clears the deadline while an operation is blocked.
async fn await_deadline(rx: &mut watch::Receiver<Option<Instant>>) {
    loop {
        let current = *rx.borrow_and_update();
        match current {
            None => {
                if rx.changed().await.is_err() {
                    std::future::pending::<()>().await;
                }
            }
            Some(at) => {
                if Instant::now() >= at {
                    return;
                }
                tokio::select! {
                    _ = tokio::time::sleep_until(at) => return,
                    res = rx.changed() => {
                        if res.is_err() {
                            std::future::pending::<()>().await;
                        }
                    }
                }
            }
        }
    }
}

/// Convert a relative deadline in nanoseconds into an `Option<Instant>`.
///
/// Negative values clear the deadline; zero expires immediately; positive
/// values expire that many nanoseconds from now (overflowing saturates to
/// "no deadline").
fn deadline_from_rel_ns(rel_ns: i64) -> Option<Instant> {
    if rel_ns < 0 {
        None
    } else if rel_ns == 0 {
        Some(Instant::now())
    } else {
        Instant::now().checked_add(Duration::from_nanos(rel_ns as u64))
    }
}

/// An in-process bidirectional Tor stream backing Go's `net.Conn`.
///
/// The read and write halves sit behind independent async mutexes so Go can
/// `Read` and `Write` concurrently from separate goroutines without
/// contending. Holding an `Arc<Runtime>` keeps the Tokio runtime alive even
/// if Go frees the `Client` before every connection has finished tearing down.
pub struct Stream {
    runtime: Arc<Runtime>,
    reader: Arc<Mutex<Option<Box<dyn AsyncRead + Unpin + Send>>>>,
    writer: Arc<Mutex<Option<Box<dyn AsyncWrite + Unpin + Send>>>>,
    read_eof: AtomicBool,
    closed_tx: watch::Sender<bool>,
    client_shutdown: watch::Receiver<bool>,
    read_deadline_tx: watch::Sender<Option<Instant>>,
    write_deadline_tx: watch::Sender<Option<Instant>>,
}

impl Stream {
    /// Wrap an Arti [`DataStream`] split into independent read and write halves.
    pub fn from_data_stream(
        runtime: Arc<Runtime>,
        stream: DataStream,
        client_shutdown: watch::Receiver<bool>,
    ) -> Self {
        let (reader, writer) = stream.split();
        Self::from_io(runtime, Box::new(reader), Box::new(writer), client_shutdown)
    }

    /// Wrap arbitrary async read and write halves.
    pub fn from_io(
        runtime: Arc<Runtime>,
        reader: Box<dyn AsyncRead + Unpin + Send>,
        writer: Box<dyn AsyncWrite + Unpin + Send>,
        client_shutdown: watch::Receiver<bool>,
    ) -> Self {
        let (closed_tx, _) = watch::channel(false);
        let (read_deadline_tx, _) = watch::channel(None);
        let (write_deadline_tx, _) = watch::channel(None);
        Self {
            runtime,
            reader: Arc::new(Mutex::new(Some(reader))),
            writer: Arc::new(Mutex::new(Some(writer))),
            read_eof: AtomicBool::new(false),
            closed_tx,
            client_shutdown,
            read_deadline_tx,
            write_deadline_tx,
        }
    }

    fn is_closed(&self) -> bool {
        *self.closed_tx.borrow() || *self.client_shutdown.borrow()
    }

    /// Read up to `buf.len()` bytes from the stream.
    ///
    /// Returns `Ok(0)` on EOF (when `buf` is non-empty) or when `buf` is empty.
    pub fn read(&self, buf: &mut [u8]) -> Result<usize, IoError> {
        if self.is_closed() {
            return Err(IoError::Closed);
        }
        if let Some(at) = *self.read_deadline_tx.borrow() {
            if Instant::now() >= at {
                return Err(IoError::Timeout);
            }
        }
        if buf.is_empty() || self.read_eof.load(Ordering::Acquire) {
            return Ok(0);
        }

        let mut closed_rx = self.closed_tx.subscribe();
        let mut shutdown_rx = self.client_shutdown.clone();
        let mut deadline_rx = self.read_deadline_tx.subscribe();

        self.runtime.block_on(async {
            let mut guard = tokio::select! {
                biased;
                _ = await_signal(&mut closed_rx) => return Err(IoError::Closed),
                _ = await_signal(&mut shutdown_rx) => return Err(IoError::Closed),
                _ = await_deadline(&mut deadline_rx) => return Err(IoError::Timeout),
                g = self.reader.lock() => g,
            };

            if self.read_eof.load(Ordering::Acquire) {
                return Ok(0);
            }
            let Some(reader) = guard.as_mut() else {
                return Err(IoError::Closed);
            };

            tokio::select! {
                biased;
                _ = await_signal(&mut closed_rx) => Err(IoError::Closed),
                _ = await_signal(&mut shutdown_rx) => Err(IoError::Closed),
                _ = await_deadline(&mut deadline_rx) => Err(IoError::Timeout),
                res = reader.read(buf) => match res {
                    Ok(0) => {
                        self.read_eof.store(true, Ordering::Release);
                        Ok(0)
                    }
                    Ok(n) => Ok(n),
                    Err(e) => Err(IoError::Other(e.to_string())),
                },
            }
        })
    }

    /// Write all of `buf` and flush so small messages leave the cell buffer
    /// immediately rather than waiting for a full Tor relay cell.
    ///
    /// On failure, returns `(bytes_written, error)` so Go can satisfy
    /// `io.Writer`'s partial-write contract.
    pub fn write(&self, buf: &[u8]) -> Result<usize, (usize, IoError)> {
        if self.is_closed() {
            return Err((0, IoError::Closed));
        }
        if let Some(at) = *self.write_deadline_tx.borrow() {
            if Instant::now() >= at {
                return Err((0, IoError::Timeout));
            }
        }
        if buf.is_empty() {
            return Ok(0);
        }

        let mut closed_rx = self.closed_tx.subscribe();
        let mut shutdown_rx = self.client_shutdown.clone();
        let mut deadline_rx = self.write_deadline_tx.subscribe();

        self.runtime.block_on(async {
            let mut guard = tokio::select! {
                biased;
                _ = await_signal(&mut closed_rx) => return Err((0, IoError::Closed)),
                _ = await_signal(&mut shutdown_rx) => return Err((0, IoError::Closed)),
                _ = await_deadline(&mut deadline_rx) => return Err((0, IoError::Timeout)),
                g = self.writer.lock() => g,
            };

            let Some(writer) = guard.as_mut() else {
                return Err((0, IoError::Closed));
            };

            let mut written = 0;
            while written < buf.len() {
                let n = tokio::select! {
                    biased;
                    _ = await_signal(&mut closed_rx) => return Err((written, IoError::Closed)),
                    _ = await_signal(&mut shutdown_rx) => return Err((written, IoError::Closed)),
                    _ = await_deadline(&mut deadline_rx) => return Err((written, IoError::Timeout)),
                    res = writer.write(&buf[written..]) => match res {
                        Ok(0) => return Err((written, IoError::Other("short write".to_string()))),
                        Ok(n) => n,
                        Err(e) => return Err((written, IoError::Other(e.to_string()))),
                    },
                };
                written += n;
            }

            tokio::select! {
                biased;
                _ = await_signal(&mut closed_rx) => Err((written, IoError::Closed)),
                _ = await_signal(&mut shutdown_rx) => Err((written, IoError::Closed)),
                _ = await_deadline(&mut deadline_rx) => Err((written, IoError::Timeout)),
                res = writer.flush() => match res {
                    Ok(()) => Ok(written),
                    Err(e) => Err((written, IoError::Other(e.to_string()))),
                },
            }
        })
    }

    /// Update the read deadline (see [`deadline_from_rel_ns`]).
    pub fn set_read_deadline(&self, rel_ns: i64) {
        self.read_deadline_tx
            .send_replace(deadline_from_rel_ns(rel_ns));
    }

    /// Update the write deadline (see [`deadline_from_rel_ns`]).
    pub fn set_write_deadline(&self, rel_ns: i64) {
        self.write_deadline_tx
            .send_replace(deadline_from_rel_ns(rel_ns));
    }

    /// Close the stream, immediately waking any blocked `read` or `write` and
    /// tearing down both halves asynchronously so Arti sends an `END` cell.
    pub fn close(&self) {
        let already_closed = self.closed_tx.send_replace(true);
        if already_closed {
            return;
        }
        let reader = Arc::clone(&self.reader);
        let writer = Arc::clone(&self.writer);
        self.runtime.spawn(async move {
            // Drop the reader first so incoming cells are no longer buffered,
            // then flush/close the writer so the peer sees a clean END.
            let r = reader.lock().await.take();
            drop(r);
            let w = writer.lock().await.take();
            if let Some(mut w) = w {
                let _ = tokio::time::timeout(CLOSE_FLUSH_TIMEOUT, w.close()).await;
            }
        });
    }
}

#[cfg(test)]
mod test {
    use super::*;
    use tokio_util::compat::{TokioAsyncReadCompatExt as _, TokioAsyncWriteCompatExt as _};

    fn test_runtime() -> Arc<Runtime> {
        Arc::new(
            tokio::runtime::Builder::new_multi_thread()
                .worker_threads(2)
                .enable_all()
                .build()
                .expect("runtime"),
        )
    }

    fn duplex_pair(
        runtime: &Arc<Runtime>,
        buf_size: usize,
        shutdown_rx: watch::Receiver<bool>,
    ) -> (Arc<Stream>, Arc<Stream>) {
        let (a, b) = tokio::io::duplex(buf_size);
        let (ar, aw) = tokio::io::split(a);
        let (br, bw) = tokio::io::split(b);
        let sa = Arc::new(Stream::from_io(
            Arc::clone(runtime),
            Box::new(ar.compat()),
            Box::new(aw.compat_write()),
            shutdown_rx.clone(),
        ));
        let sb = Arc::new(Stream::from_io(
            Arc::clone(runtime),
            Box::new(br.compat()),
            Box::new(bw.compat_write()),
            shutdown_rx,
        ));
        (sa, sb)
    }

    #[test]
    fn round_trip_and_eof() {
        let rt = test_runtime();
        let (_shutdown_tx, shutdown_rx) = watch::channel(false);
        let (a, b) = duplex_pair(&rt, 4096, shutdown_rx);

        assert_eq!(a.write(b"hello tor").unwrap(), 9);
        let mut buf = [0u8; 32];
        let n = b.read(&mut buf).unwrap();
        assert_eq!(&buf[..n], b"hello tor");

        a.close();
        // Peer observes clean EOF, and subsequent reads stay EOF.
        assert_eq!(b.read(&mut buf).unwrap(), 0);
        assert_eq!(b.read(&mut buf).unwrap(), 0);
    }

    #[test]
    fn concurrent_read_and_write_do_not_contend() {
        let rt = test_runtime();
        let (_shutdown_tx, shutdown_rx) = watch::channel(false);
        let (a, b) = duplex_pair(&rt, 1024, shutdown_rx);

        let a_reader = Arc::clone(&a);
        let read_thread = std::thread::spawn(move || {
            let mut buf = [0u8; 16];
            let n = a_reader.read(&mut buf).unwrap();
            buf[..n].to_vec()
        });

        // Give the reader a moment to block inside a.read().
        std::thread::sleep(Duration::from_millis(20));

        // Writing on `a` while `a.read()` is blocked must succeed immediately.
        assert_eq!(a.write(b"ping").unwrap(), 4);
        let mut got = [0u8; 16];
        let n = b.read(&mut got).unwrap();
        assert_eq!(&got[..n], b"ping");

        assert_eq!(b.write(b"pong").unwrap(), 4);
        assert_eq!(read_thread.join().unwrap(), b"pong");
    }

    #[test]
    fn read_deadline_expires_and_can_be_cleared() {
        let rt = test_runtime();
        let (_shutdown_tx, shutdown_rx) = watch::channel(false);
        let (a, b) = duplex_pair(&rt, 1024, shutdown_rx);

        // Short deadline expires.
        b.set_read_deadline(Duration::from_millis(30).as_nanos() as i64);
        let mut buf = [0u8; 16];
        assert_eq!(b.read(&mut buf), Err(IoError::Timeout));
        // Still expired on a follow-up read until cleared.
        assert_eq!(b.read(&mut buf), Err(IoError::Timeout));

        // Clearing the deadline allows reading data that arrives afterward.
        b.set_read_deadline(-1);
        assert_eq!(a.write(b"after").unwrap(), 5);
        let n = b.read(&mut buf).unwrap();
        assert_eq!(&buf[..n], b"after");
    }

    #[test]
    fn shortening_deadline_wakes_blocked_read() {
        let rt = test_runtime();
        let (_shutdown_tx, shutdown_rx) = watch::channel(false);
        let (_a, b) = duplex_pair(&rt, 1024, shutdown_rx);

        let b_reader = Arc::clone(&b);
        let handle = std::thread::spawn(move || {
            let mut buf = [0u8; 16];
            b_reader.read(&mut buf)
        });

        std::thread::sleep(Duration::from_millis(25));
        // Past/immediate deadline must wake the already-blocked read right away.
        b.set_read_deadline(0);
        assert_eq!(handle.join().unwrap(), Err(IoError::Timeout));
    }

    #[test]
    fn close_and_client_shutdown_unblock_blocked_reads() {
        let rt = test_runtime();
        let (shutdown_tx, shutdown_rx) = watch::channel(false);
        let (_a, b) = duplex_pair(&rt, 1024, shutdown_rx.clone());

        let b_reader = Arc::clone(&b);
        let h1 = std::thread::spawn(move || {
            let mut buf = [0u8; 16];
            b_reader.read(&mut buf)
        });
        std::thread::sleep(Duration::from_millis(20));
        b.close();
        assert_eq!(h1.join().unwrap(), Err(IoError::Closed));

        // Second pair wakes on client-wide shutdown.
        let (_c, d) = duplex_pair(&rt, 1024, shutdown_rx);
        let d_reader = Arc::clone(&d);
        let h2 = std::thread::spawn(move || {
            let mut buf = [0u8; 16];
            d_reader.read(&mut buf)
        });
        std::thread::sleep(Duration::from_millis(20));
        shutdown_tx.send_replace(true);
        assert_eq!(h2.join().unwrap(), Err(IoError::Closed));
    }
}
