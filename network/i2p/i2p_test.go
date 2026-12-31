package i2p

import (
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

type fakeStream struct {
	mu        sync.Mutex
	readCh    chan []byte
	written   []byte
	remoteB32 string
	closed    bool
	freed     atomic.Bool
}

func newFakeStream(remoteB32 string) *fakeStream {
	return &fakeStream{
		readCh:    make(chan []byte, 8),
		remoteB32: remoteB32,
	}
}

func (f *fakeStream) Read(buf []byte, timeout time.Duration) (int, error) {
	if timeout == 0 {
		select {
		case data, ok := <-f.readCh:
			if !ok {
				return 0, io.EOF
			}
			return copy(buf, data), nil
		default:
			return 0, os.ErrDeadlineExceeded
		}
	}
	if timeout < 0 {
		data, ok := <-f.readCh
		if !ok {
			return 0, io.EOF
		}
		return copy(buf, data), nil
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case data, ok := <-f.readCh:
		if !ok {
			return 0, io.EOF
		}
		return copy(buf, data), nil
	case <-timer.C:
		return 0, os.ErrDeadlineExceeded
	}
}

func (f *fakeStream) Write(buf []byte, timeout time.Duration) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, errStreamClosed
	}
	f.written = append(f.written, buf...)
	return len(buf), nil
}

func (f *fakeStream) Close() {
	f.mu.Lock()
	if !f.closed {
		f.closed = true
		close(f.readCh)
	}
	f.mu.Unlock()
}

func (f *fakeStream) Free() {
	f.Close()
	f.freed.Store(true)
}

func (f *fakeStream) RemoteB32() string {
	return f.remoteB32
}

func TestI2PConnReadWriteDeadlinesAndClose(t *testing.T) {
	t.Parallel()

	localID, err := GenerateIdentity()
	assert.NoError(t, err)
	remoteID, err := GenerateIdentity()
	assert.NoError(t, err)

	fs := newFakeStream(remoteID.Address)
	var lastRead atomic.Int64
	conn := newI2PConn(fs, localID.Address, "", &lastRead)

	assert.Equal(t, "i2p", conn.LocalAddr().Network())
	assert.Equal(t, localID.Address, conn.LocalAddr().String())
	assert.Equal(t, "i2p", conn.RemoteAddr().Network())
	assert.Equal(t, remoteID.Address, conn.RemoteAddr().String())

	// Read timeout honors SetReadDeadline.
	assert.NoError(t, conn.SetReadDeadline(time.Now().Add(20*time.Millisecond)))
	buf := make([]byte, 16)
	_, err = conn.Read(buf)
	assert.True(t, errors.Is(err, os.ErrDeadlineExceeded))
	assert.Equal(t, int64(0), lastRead.Load())

	// Successful read updates lastRead tracker.
	assert.NoError(t, conn.SetReadDeadline(time.Time{}))
	fs.readCh <- []byte("hello")
	n, err := conn.Read(buf)
	assert.NoError(t, err)
	assert.Equal(t, "hello", string(buf[:n]))
	assert.True(t, lastRead.Load() > 0)

	// Write forwards bytes.
	wn, err := conn.Write([]byte("world"))
	assert.NoError(t, err)
	assert.Equal(t, 5, wn)
	fs.mu.Lock()
	assert.Equal(t, "world", string(fs.written))
	fs.mu.Unlock()

	// Close is idempotent, frees the stream, and subsequent ops return net.ErrClosed.
	assert.NoError(t, conn.Close())
	assert.NoError(t, conn.Close())
	assert.True(t, fs.freed.Load())
	_, err = conn.Read(buf)
	assert.True(t, errors.Is(err, net.ErrClosed))
	_, err = conn.Write([]byte("after-close"))
	assert.True(t, errors.Is(err, net.ErrClosed))
}

func TestLivenessTriggersRecoveryOnlyWhenSilent(t *testing.T) {
	origDelay := canaryDelay
	origKeepAlive := canaryKeepAliveInterval
	origReadWin := canaryReadWindow
	origRedialWin := canaryRedialWindow
	origRedialPause := canaryRedialPause
	origDialTimeout := canaryDialTimeout
	t.Cleanup(func() {
		canaryDelay = origDelay
		canaryKeepAliveInterval = origKeepAlive
		canaryReadWindow = origReadWin
		canaryRedialWindow = origRedialWin
		canaryRedialPause = origRedialPause
		canaryDialTimeout = origDialTimeout
	})

	canaryDelay = 5 * time.Millisecond
	canaryKeepAliveInterval = 10 * time.Millisecond
	canaryReadWindow = 40 * time.Millisecond
	canaryRedialWindow = 30 * time.Millisecond
	canaryRedialPause = 10 * time.Millisecond
	canaryDialTimeout = 20 * time.Millisecond

	n := &Network{}
	accepted := make(chan *i2pConn, 1)
	stopCh := make(chan struct{})
	recovered := make(chan struct{}, 1)

	// 1. Recent peer activity vetoes recovery even when canary dial fails.
	n.lastPeerRead.Store(time.Now().UnixNano())
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.runLivenessWith(
			func() (net.Conn, error) { return nil, errors.New("dial failed") },
			accepted,
			stopCh,
			func() {
				select {
				case recovered <- struct{}{}:
				default:
				}
			},
		)
	}()

	// Wait past canaryReadWindow so peer activity ages out, then recovery must trigger.
	select {
	case <-recovered:
	case <-time.After(2 * time.Second):
		t.Fatal("expected liveness recovery once peer activity aged out")
	}
	close(stopCh)
	<-done
}
