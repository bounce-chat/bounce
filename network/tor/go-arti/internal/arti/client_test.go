package arti

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/proxy"
)

// TestOpenCreatesNoLocalListeners verifies that opening an Arti client binds
// zero local TCP listening sockets (no loopback SOCKS5 proxy).
func TestOpenCreatesNoLocalListeners(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("listening-socket check inspects /proc on Linux")
	}

	before := processTCPListenInodes(t)

	client, err := Open(Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer client.Close()

	after := processTCPListenInodes(t)
	for inode := range after {
		if !before[inode] {
			t.Fatalf("arti.Open created unexpected TCP listening socket (inode %s)", inode)
		}
	}
}

// processTCPListenInodes returns the socket inodes currently held by this
// process that are in TCP_LISTEN state (0A in /proc/net/tcp{,6}).
func processTCPListenInodes(t *testing.T) map[string]bool {
	t.Helper()

	listenInodes := make(map[string]bool)
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 {
				continue
			}
			// Column 3 is connection state; 0A is TCP_LISTEN.
			if fields[3] == "0A" {
				listenInodes[fields[9]] = true
			}
		}
	}

	owned := make(map[string]bool)
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("read /proc/self/fd: %v", err)
	}
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err != nil {
			continue
		}
		if strings.HasPrefix(target, "socket:[") && strings.HasSuffix(target, "]") {
			inode := target[len("socket:[") : len(target)-1]
			if listenInodes[inode] {
				owned[inode] = true
			}
		}
	}
	return owned
}

func TestDialContextValidationAndCancellation(t *testing.T) {
	client, err := Open(Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer client.Close()

	if _, err := client.DialContext(context.Background(), "udp", "example.onion:80"); err == nil {
		t.Fatal("expected error for unsupported udp network")
	}
	for _, bad := range []string{"no-port", ":80", "example.onion:0", "example.onion:70000", "example.onion:abc"} {
		if _, err := client.DialContext(context.Background(), "tcp", bad); err == nil {
			t.Fatalf("expected error for invalid address %q", bad)
		}
	}

	// Pre-cancelled context must fail immediately with context.Canceled.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.DialContext(cancelledCtx, "tcp", "example.onion:80")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Dialer returns a proxy.ContextDialer backed by FFI (no SOCKS listener).
	d, err := client.Dialer()
	if err != nil {
		t.Fatalf("Dialer: %v", err)
	}
	ctxDialer, ok := d.(proxy.ContextDialer)
	if !ok {
		t.Fatalf("expected proxy.ContextDialer, got %T", d)
	}
	_, err = ctxDialer.DialContext(cancelledCtx, "tcp", "example.onion:80")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Dialer.DialContext expected context.Canceled, got %v", err)
	}
}

func TestClosedHandlesReportNetErrClosed(t *testing.T) {
	conn := &artiConn{
		localAddr:  streamAddr("tor"),
		remoteAddr: streamAddr("example.onion:80"),
	}
	if _, err := conn.Read(make([]byte, 8)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Read on closed conn: got %v, want net.ErrClosed", err)
	}
	if _, err := conn.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Write on closed conn: got %v, want net.ErrClosed", err)
	}
	if err := conn.SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("SetDeadline on closed conn: got %v, want net.ErrClosed", err)
	}
	if err := conn.SetReadDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("SetReadDeadline on closed conn: got %v, want net.ErrClosed", err)
	}
	if err := conn.SetWriteDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("SetWriteDeadline on closed conn: got %v, want net.ErrClosed", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("Close on closed conn: %v", err)
	}

	onion := &artiOnion{}
	if _, err := onion.Accept("abc", 80); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept on closed onion: got %v, want net.ErrClosed", err)
	}
	if err := onion.Close(); err != nil {
		t.Fatalf("Close on closed onion: %v", err)
	}
}

func TestCancelTokenLifecycle(t *testing.T) {
	tok := newCancelToken()
	tok.cancel()
	tok.cancel()
	tok.free()
	tok.free()
	tok.cancel()
}

func TestRelDeadlineNanos(t *testing.T) {
	if got := relDeadlineNanos(time.Time{}); got != -1 {
		t.Fatalf("zero time = %d, want -1", got)
	}
	if got := relDeadlineNanos(time.Now().Add(-time.Second)); got != 0 {
		t.Fatalf("past time = %d, want 0", got)
	}
	if got := relDeadlineNanos(time.Now().Add(time.Second)); got <= 0 {
		t.Fatalf("future time = %d, want > 0", got)
	}
}

func TestCloseIsIdempotentAndRejectsLaterOperations(t *testing.T) {
	client, err := Open(Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := client.DialContext(context.Background(), "tcp", "example.onion:"+strconv.Itoa(80)); err == nil {
		t.Fatal("expected error dialing on closed client")
	}
}
