package i2p

import (
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

var errStreamClosed = net.ErrClosed

// streamIO is the minimal FFI stream surface wrapped by i2pConn.
// Using an interface allows unit tests to exercise deadlines, closing, and tracking without a live i2pd router.
type streamIO interface {
	Read(buf []byte, timeout time.Duration) (int, error)
	Write(buf []byte, timeout time.Duration) (int, error)
	Close()
	Free()
	RemoteB32() string
}

type i2pAddr struct {
	address string
}

func (a *i2pAddr) Network() string { return networkNameI2P }
func (a *i2pAddr) String() string  { return a.address }

// i2pConn adapts an FFI i2pd stream to net.Conn with deadline support and safe concurrent teardown.
type i2pConn struct {
	ioMu   sync.RWMutex
	stream streamIO
	closed atomic.Bool

	deadlineMu    sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time

	localAddr  *i2pAddr
	remoteAddr *i2pAddr
	tracker    *atomic.Int64
}

var _ net.Conn = (*i2pConn)(nil)

func newI2PConn(stream streamIO, localAddress, remoteAddress string, tracker *atomic.Int64) *i2pConn {
	if remoteAddress == "" && stream != nil {
		remoteAddress = stream.RemoteB32()
	}
	return &i2pConn{
		stream:     stream,
		localAddr:  &i2pAddr{address: localAddress},
		remoteAddr: &i2pAddr{address: remoteAddress},
		tracker:    tracker,
	}
}

func (c *i2pConn) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	c.ioMu.RLock()
	if c.closed.Load() || c.stream == nil {
		c.ioMu.RUnlock()
		return 0, net.ErrClosed
	}

	timeout, expired := c.remainingReadTimeout()
	if expired {
		c.ioMu.RUnlock()
		return 0, os.ErrDeadlineExceeded
	}

	n, err := c.stream.Read(b, timeout)
	c.ioMu.RUnlock()

	if n > 0 && c.tracker != nil {
		c.tracker.Store(time.Now().UnixNano())
	}
	if errors.Is(err, errStreamClosed) {
		return n, net.ErrClosed
	}
	return n, err
}

func (c *i2pConn) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	c.ioMu.RLock()
	if c.closed.Load() || c.stream == nil {
		c.ioMu.RUnlock()
		return 0, net.ErrClosed
	}

	timeout, expired := c.remainingWriteTimeout()
	if expired {
		c.ioMu.RUnlock()
		return 0, os.ErrDeadlineExceeded
	}

	n, err := c.stream.Write(b, timeout)
	c.ioMu.RUnlock()

	if errors.Is(err, errStreamClosed) {
		return n, net.ErrClosed
	}
	return n, err
}

func (c *i2pConn) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}

	// Signal the underlying C++ stream to close first so any blocked Read/Write exits its condvar.
	c.ioMu.RLock()
	s := c.stream
	c.ioMu.RUnlock()
	if s != nil {
		s.Close()
	}

	// Acquire the write lock to guarantee no Read/Write is still using the FFI pointer before freeing it.
	c.ioMu.Lock()
	s = c.stream
	c.stream = nil
	c.ioMu.Unlock()
	if s != nil {
		s.Free()
	}
	return nil
}

func (c *i2pConn) LocalAddr() net.Addr  { return c.localAddr }
func (c *i2pConn) RemoteAddr() net.Addr { return c.remoteAddr }

func (c *i2pConn) SetDeadline(t time.Time) error {
	c.deadlineMu.Lock()
	c.readDeadline = t
	c.writeDeadline = t
	c.deadlineMu.Unlock()
	return nil
}

func (c *i2pConn) SetReadDeadline(t time.Time) error {
	c.deadlineMu.Lock()
	c.readDeadline = t
	c.deadlineMu.Unlock()
	return nil
}

func (c *i2pConn) SetWriteDeadline(t time.Time) error {
	c.deadlineMu.Lock()
	c.writeDeadline = t
	c.deadlineMu.Unlock()
	return nil
}

func (c *i2pConn) remainingReadTimeout() (time.Duration, bool) {
	c.deadlineMu.Lock()
	d := c.readDeadline
	c.deadlineMu.Unlock()
	if d.IsZero() {
		return -1, false
	}
	rem := time.Until(d)
	if rem <= 0 {
		return 0, true
	}
	return rem, false
}

func (c *i2pConn) remainingWriteTimeout() (time.Duration, bool) {
	c.deadlineMu.Lock()
	d := c.writeDeadline
	c.deadlineMu.Unlock()
	if d.IsZero() {
		return -1, false
	}
	rem := time.Until(d)
	if rem <= 0 {
		return 0, true
	}
	return rem, false
}
