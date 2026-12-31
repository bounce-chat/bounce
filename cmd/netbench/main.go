// Command netbench benchmarks Bounce's Tor and I2P chat.Network implementations
// head-to-head on startup time, peering latency, reliability, throughput, and bandwidth.
//
// Example usage:
//
//	# Host A (listener):
//	go run ./cmd/netbench -network=i2p -role=listener -cold
//
//	# Host B (dialer):
//	go run ./cmd/netbench -network=i2p -role=dialer -target=<52-char-b32> -dials=10 -payload-kb=1024 -hold=10m -json=i2p.json
//
//	# Idle bandwidth check (30 min):
//	go run ./cmd/netbench -network=i2p -role=idle -hold=30m -json=i2p-idle.json
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/i2p"
	"github.com/bounce-chat/bounce/network/tor"
	log "github.com/sirupsen/logrus"
)

const (
	opEcho = byte(1)
	opBulk = byte(2)
)

type dialTrial struct {
	Attempt   int     `json:"attempt"`
	OK        bool    `json:"ok"`
	DialMS    float64 `json:"dial_ms"`
	EchoRTTMS float64 `json:"echo_rtt_ms,omitempty"`
	Error     string  `json:"error,omitempty"`
}

type bandwidthSnapshot struct {
	AppRxBytes    uint64  `json:"app_rx_bytes"`
	AppTxBytes    uint64  `json:"app_tx_bytes"`
	RouterRxBytes uint64  `json:"router_rx_bytes,omitempty"`
	RouterTxBytes uint64  `json:"router_tx_bytes,omitempty"`
	NetDevRxBytes uint64  `json:"netdev_rx_bytes,omitempty"`
	NetDevTxBytes uint64  `json:"netdev_tx_bytes,omitempty"`
	DurationSec   float64 `json:"duration_sec"`
	RouterMBPerHr float64 `json:"router_mb_per_hr,omitempty"`
	NetDevMBPerHr float64 `json:"netdev_mb_per_hr,omitempty"`
}

type report struct {
	Network            string             `json:"network"`
	Role               string             `json:"role"`
	Address            string             `json:"address"`
	ColdStart          bool               `json:"cold_start"`
	StartedAt          time.Time          `json:"started_at"`
	TimeToOnlineMS     float64            `json:"time_to_online_ms"`
	Dials              []dialTrial        `json:"dials,omitempty"`
	DialSuccesses      int                `json:"dial_successes,omitempty"`
	DialP50MS          float64            `json:"dial_p50_ms,omitempty"`
	DialP95MS          float64            `json:"dial_p95_ms,omitempty"`
	DialMaxMS          float64            `json:"dial_max_ms,omitempty"`
	BulkPayloadKB      int                `json:"bulk_payload_kb,omitempty"`
	BulkDurationMS     float64            `json:"bulk_duration_ms,omitempty"`
	BulkThroughputKBps float64            `json:"bulk_throughput_kbps,omitempty"`
	BulkDigestOK       bool               `json:"bulk_digest_ok,omitempty"`
	HoldPingsSent      int                `json:"hold_pings_sent,omitempty"`
	HoldPingsOK        int                `json:"hold_pings_ok,omitempty"`
	HoldDrops          int                `json:"hold_drops,omitempty"`
	BootstrapBandwidth *bandwidthSnapshot `json:"bootstrap_bandwidth,omitempty"`
	SessionBandwidth   *bandwidthSnapshot `json:"session_bandwidth,omitempty"`
	TotalBandwidth     *bandwidthSnapshot `json:"total_bandwidth,omitempty"`
	I2PFinalStats      *i2p.Stats         `json:"i2p_final_stats,omitempty"`
}

func main() {
	netName := flag.String("network", "i2p", "overlay network to benchmark: tor or i2p")
	role := flag.String("role", "listener", "benchmark role: listener, dialer, or idle")
	target := flag.String("target", "", "remote address to dial (required when role=dialer)")
	dir := flag.String("dir", "", "state directory (defaults to temp dir per network+role)")
	cold := flag.Bool("cold", false, "wipe router cache directory before start while preserving identity keys")
	dials := flag.Int("dials", 5, "number of dial+echo trials for role=dialer")
	payloadKB := flag.Int("payload-kb", 1024, "bulk transfer test size in KiB for role=dialer (0 to skip)")
	hold := flag.Duration("hold", 0, "duration to hold connection / measure idle bandwidth (default 2m for role=idle)")
	keepalive := flag.Duration("keepalive", 30*time.Second, "ping interval during -hold for role=dialer")
	jsonOut := flag.String("json", "", "optional path to write JSON benchmark report")
	i2pHops := flag.Int("i2p-hops", 3, "I2P tunnel hop length")
	i2pTunnels := flag.Int("i2p-tunnels", 3, "I2P tunnel pool quantity")
	debug := flag.Bool("debug", false, "enable debug logging")
	flag.Parse()

	if *debug {
		log.SetLevel(log.DebugLevel)
	} else {
		log.SetLevel(log.InfoLevel)
	}

	if *role == "dialer" && strings.TrimSpace(*target) == "" {
		fmt.Fprintln(os.Stderr, "netbench: -target is required for -role=dialer")
		os.Exit(2)
	}
	if *role == "idle" && *hold == 0 {
		*hold = 2 * time.Minute
	}

	stateDir := *dir
	if stateDir == "" {
		stateDir = filepath.Join(os.TempDir(), fmt.Sprintf("bounce-netbench-%s-%s", *netName, *role))
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		log.Fatalf("create state dir: %v", err)
	}

	if *cold {
		routerDir := filepath.Join(stateDir, *netName, "router")
		if err := os.RemoveAll(routerDir); err != nil {
			log.Fatalf("wipe router dir: %v", err)
		}
		log.WithField("dir", routerDir).Info("wiped router cache for cold start")
	}

	var netProvider chat.Network
	var i2pNet *i2p.Network
	switch strings.ToLower(*netName) {
	case "tor":
		netProvider = &tor.Network{}
	case "i2p":
		i2pNet = &i2p.Network{
			InboundLength:    *i2pHops,
			OutboundLength:   *i2pHops,
			InboundQuantity:  *i2pTunnels,
			OutboundQuantity: *i2pTunnels,
		}
		netProvider = i2pNet
	default:
		fmt.Fprintf(os.Stderr, "netbench: unsupported network %q (use tor or i2p)\n", *netName)
		os.Exit(2)
	}

	// Deterministic local key solely for the netbench scratch directory.
	benchKey := sha256.Sum256([]byte("bounce-netbench-local-key-v1"))
	var key64 [64]byte
	copy(key64[:32], benchKey[:])
	h2 := sha256.Sum256(benchKey[:])
	copy(key64[32:], h2[:])

	netProvider.Load(stateDir, key64[:])
	addr := netProvider.Address()
	fmt.Printf("==> %s %s address: %s\n", netProvider.Name(), *role, addr)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	var appRx, appTx atomic.Uint64
	startTime := time.Now()
	netDevStartRx, netDevStartTx := readNetDevBytes()

	onlineCh := make(chan struct{}, 1)
	go netProvider.Start(chat.NetworkCallbacks{
		NetworkOnline: func() {
			select {
			case onlineCh <- struct{}{}:
			default:
			}
		},
		NetworkOffline: func() {
			log.Warn("network reported offline")
		},
	})
	defer netProvider.Shutdown()

	select {
	case <-onlineCh:
	case <-sigCh:
		fmt.Println("interrupted before network came online")
		return
	}

	onlineTime := time.Now()
	rep := report{
		Network:        netProvider.Name(),
		Role:           *role,
		Address:        addr,
		ColdStart:      *cold,
		StartedAt:      startTime,
		TimeToOnlineMS: float64(onlineTime.Sub(startTime).Microseconds()) / 1000.0,
	}

	netDevOnlineRx, netDevOnlineTx := readNetDevBytes()
	var routerOnlineRx, routerOnlineTx uint64
	if i2pNet != nil {
		st := i2pNet.Stats()
		routerOnlineRx = st.TotalReceivedBytes
		routerOnlineTx = st.TotalSentBytes
	}
	rep.BootstrapBandwidth = makeBandwidthSnapshot(
		0, 0,
		routerOnlineRx, routerOnlineTx,
		diffU64(netDevOnlineRx, netDevStartRx), diffU64(netDevOnlineTx, netDevStartTx),
		onlineTime.Sub(startTime),
	)
	fmt.Printf("==> online in %.2fs (bootstrap netdev rx=%d tx=%d, router rx=%d tx=%d)\n",
		onlineTime.Sub(startTime).Seconds(),
		rep.BootstrapBandwidth.NetDevRxBytes, rep.BootstrapBandwidth.NetDevTxBytes,
		rep.BootstrapBandwidth.RouterRxBytes, rep.BootstrapBandwidth.RouterTxBytes,
	)

	sessionStart := time.Now()

	switch *role {
	case "listener":
		runListener(netProvider, *hold, sigCh, &appRx, &appTx)
	case "idle":
		runIdle(*hold, i2pNet, sigCh)
	case "dialer":
		runDialer(netProvider, strings.TrimSpace(*target), *dials, *payloadKB, *hold, *keepalive, sigCh, &appRx, &appTx, &rep)
	default:
		fmt.Fprintf(os.Stderr, "netbench: unknown role %q (use listener, dialer, or idle)\n", *role)
		os.Exit(2)
	}

	endTime := time.Now()
	netDevEndRx, netDevEndTx := readNetDevBytes()
	var routerEndRx, routerEndTx uint64
	if i2pNet != nil {
		st := i2pNet.Stats()
		rep.I2PFinalStats = &st
		routerEndRx = st.TotalReceivedBytes
		routerEndTx = st.TotalSentBytes
	}

	rep.SessionBandwidth = makeBandwidthSnapshot(
		appRx.Load(), appTx.Load(),
		diffU64(routerEndRx, routerOnlineRx), diffU64(routerEndTx, routerOnlineTx),
		diffU64(netDevEndRx, netDevOnlineRx), diffU64(netDevEndTx, netDevOnlineTx),
		endTime.Sub(sessionStart),
	)
	rep.TotalBandwidth = makeBandwidthSnapshot(
		appRx.Load(), appTx.Load(),
		routerEndRx, routerEndTx,
		diffU64(netDevEndRx, netDevStartRx), diffU64(netDevEndTx, netDevStartTx),
		endTime.Sub(startTime),
	)

	printSummary(&rep)
	if *jsonOut != "" {
		raw, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			log.Fatalf("marshal json: %v", err)
		}
		if err := os.WriteFile(*jsonOut, raw, 0644); err != nil {
			log.Fatalf("write json: %v", err)
		}
		fmt.Printf("==> wrote JSON report to %s\n", *jsonOut)
	}
}

func runListener(netProvider chat.Network, hold time.Duration, sigCh <-chan os.Signal, appRx, appTx *atomic.Uint64) {
	go func() {
		for {
			conn, err, fatal := netProvider.Accept()
			if err != nil {
				if fatal {
					return
				}
				continue
			}
			go func(c net.Conn) {
				defer c.Close()
				serveConn(c, appRx, appTx)
			}(conn)
		}
	}()

	if hold > 0 {
		timer := time.NewTimer(hold)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-sigCh:
		}
	} else {
		<-sigCh
	}
	// Leave netProvider running until main() snapshots final router stats;
	// main's deferred Shutdown() tears down the router and unblocks Accept().
}

func serveConn(conn net.Conn, appRx, appTx *atomic.Uint64) {
	var hdr [5]byte
	for {
		if _, err := io.ReadFull(conn, hdr[:]); err != nil {
			return
		}
		appRx.Add(5)
		op := hdr[0]
		size := binary.BigEndian.Uint32(hdr[1:5])
		if size > 32*1024*1024 {
			return
		}

		switch op {
		case opEcho:
			payload := make([]byte, size)
			if _, err := io.ReadFull(conn, payload); err != nil {
				return
			}
			appRx.Add(uint64(size))
			if err := writeFull(conn, hdr[:]); err != nil {
				return
			}
			if err := writeFull(conn, payload); err != nil {
				return
			}
			appTx.Add(5 + uint64(size))

		case opBulk:
			h := sha256.New()
			n, err := io.CopyN(h, conn, int64(size))
			appRx.Add(uint64(n))
			if err != nil {
				return
			}
			sum := h.Sum(nil)
			if err := writeFull(conn, sum); err != nil {
				return
			}
			appTx.Add(uint64(len(sum)))

		default:
			return
		}
	}
}

func runIdle(hold time.Duration, i2pNet *i2p.Network, sigCh <-chan os.Signal) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	timer := time.NewTimer(hold)
	defer timer.Stop()

	for {
		select {
		case <-timer.C:
			return
		case <-sigCh:
			return
		case <-ticker.C:
			if i2pNet != nil {
				st := i2pNet.Stats()
				log.WithFields(log.Fields{
					"rx_bytes":    st.TotalReceivedBytes,
					"tx_bytes":    st.TotalSentBytes,
					"in_bps":      st.InBandwidthBps,
					"out_bps":     st.OutBandwidthBps,
					"in_tunnels":  st.InboundTunnels,
					"out_tunnels": st.OutboundTunnels,
					"peers":       st.ActivePeers,
					"tcsr":        st.TunnelCreationSuccessRate,
				}).Info("idle sample")
			} else {
				rx, tx := readNetDevBytes()
				log.WithFields(log.Fields{
					"netdev_rx": rx,
					"netdev_tx": tx,
				}).Info("idle sample")
			}
		}
	}
}

func runDialer(
	netProvider chat.Network,
	target string,
	dials int,
	payloadKB int,
	hold time.Duration,
	keepalive time.Duration,
	sigCh <-chan os.Signal,
	appRx, appTx *atomic.Uint64,
	rep *report,
) {
	var successDialMS []float64
	var holdConn net.Conn

	for i := 1; i <= dials; i++ {
		select {
		case <-sigCh:
			return
		default:
		}

		t0 := time.Now()
		conn, err := netProvider.Dial(target)
		dialDur := time.Since(t0)
		trial := dialTrial{
			Attempt: i,
			DialMS:  float64(dialDur.Microseconds()) / 1000.0,
		}
		if err != nil {
			trial.Error = err.Error()
			rep.Dials = append(rep.Dials, trial)
			fmt.Printf("  dial %d/%d FAILED in %.0fms: %v\n", i, dials, trial.DialMS, err)
			continue
		}

		rtt, err := echoRoundTrip(conn, 256, appRx, appTx)
		if err != nil {
			conn.Close()
			trial.Error = "echo: " + err.Error()
			rep.Dials = append(rep.Dials, trial)
			fmt.Printf("  dial %d/%d echo FAILED: %v\n", i, dials, err)
			continue
		}

		trial.OK = true
		trial.EchoRTTMS = float64(rtt.Microseconds()) / 1000.0
		rep.Dials = append(rep.Dials, trial)
		rep.DialSuccesses++
		successDialMS = append(successDialMS, trial.DialMS)
		fmt.Printf("  dial %d/%d OK: connect=%.0fms echo_rtt=%.0fms\n", i, dials, trial.DialMS, trial.EchoRTTMS)

		// Reuse the last successful connection for bulk + hold tests.
		if i == dials || (payloadKB > 0 && !rep.BulkDigestOK && holdConn == nil) {
			if holdConn != nil {
				holdConn.Close()
			}
			holdConn = conn
		} else {
			conn.Close()
		}
	}

	if len(successDialMS) > 0 {
		sort.Float64s(successDialMS)
		rep.DialP50MS = percentile(successDialMS, 0.50)
		rep.DialP95MS = percentile(successDialMS, 0.95)
		rep.DialMaxMS = successDialMS[len(successDialMS)-1]
	}

	if holdConn == nil {
		return
	}
	defer holdConn.Close()

	if payloadKB > 0 {
		rep.BulkPayloadKB = payloadKB
		buf := make([]byte, payloadKB*1024)
		_, _ = rand.Read(buf)
		expected := sha256.Sum256(buf)

		t0 := time.Now()
		var hdr [5]byte
		hdr[0] = opBulk
		binary.BigEndian.PutUint32(hdr[1:5], uint32(len(buf)))
		if err := writeFull(holdConn, hdr[:]); err != nil {
			log.WithError(err).Warn("bulk header write failed")
		} else if err := writeFull(holdConn, buf); err != nil {
			log.WithError(err).Warn("bulk payload write failed")
		} else {
			appTx.Add(5 + uint64(len(buf)))
			var got [32]byte
			if _, err := io.ReadFull(holdConn, got[:]); err != nil {
				log.WithError(err).Warn("bulk digest read failed")
			} else {
				appRx.Add(32)
				dur := time.Since(t0)
				rep.BulkDurationMS = float64(dur.Microseconds()) / 1000.0
				rep.BulkDigestOK = bytes.Equal(expected[:], got[:])
				if dur.Seconds() > 0 {
					rep.BulkThroughputKBps = float64(payloadKB) / dur.Seconds()
				}
				fmt.Printf("  bulk %d KiB: %.2fs (%.1f KiB/s, digest_ok=%v)\n",
					payloadKB, dur.Seconds(), rep.BulkThroughputKBps, rep.BulkDigestOK)
			}
		}
	}

	if hold > 0 {
		fmt.Printf("==> holding connection for %s (ping every %s)\n", hold, keepalive)
		deadline := time.Now().Add(hold)
		ticker := time.NewTicker(keepalive)
		defer ticker.Stop()

		for time.Now().Before(deadline) {
			select {
			case <-sigCh:
				return
			case <-ticker.C:
				rep.HoldPingsSent++
				rtt, err := echoRoundTrip(holdConn, 64, appRx, appTx)
				if err == nil {
					rep.HoldPingsOK++
					log.WithField("rtt_ms", rtt.Milliseconds()).Debug("hold ping ok")
					continue
				}
				rep.HoldDrops++
				log.WithError(err).Warn("hold connection dropped, redialing")
				holdConn.Close()
				holdConn, err = netProvider.Dial(target)
				if err != nil {
					log.WithError(err).Warn("hold redial failed")
					return
				}
			}
		}
	}
}

func echoRoundTrip(conn net.Conn, size int, appRx, appTx *atomic.Uint64) (time.Duration, error) {
	payload := make([]byte, size)
	_, _ = rand.Read(payload)
	var hdr [5]byte
	hdr[0] = opEcho
	binary.BigEndian.PutUint32(hdr[1:5], uint32(size))

	t0 := time.Now()
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	if err := writeFull(conn, hdr[:]); err != nil {
		return 0, err
	}
	if err := writeFull(conn, payload); err != nil {
		return 0, err
	}
	appTx.Add(5 + uint64(size))

	var respHdr [5]byte
	if _, err := io.ReadFull(conn, respHdr[:]); err != nil {
		return 0, err
	}
	resp := make([]byte, size)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return 0, err
	}
	appRx.Add(5 + uint64(size))
	_ = conn.SetDeadline(time.Time{})

	if respHdr[0] != opEcho || !bytes.Equal(payload, resp) {
		return 0, errors.New("echo mismatch")
	}
	return time.Since(t0), nil
}

func writeFull(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	return sorted[idx]
}

func diffU64(after, before uint64) uint64 {
	if after >= before {
		return after - before
	}
	return 0
}

func makeBandwidthSnapshot(appRx, appTx, routerRx, routerTx, netDevRx, netDevTx uint64, d time.Duration) *bandwidthSnapshot {
	sec := d.Seconds()
	s := &bandwidthSnapshot{
		AppRxBytes:    appRx,
		AppTxBytes:    appTx,
		RouterRxBytes: routerRx,
		RouterTxBytes: routerTx,
		NetDevRxBytes: netDevRx,
		NetDevTxBytes: netDevTx,
		DurationSec:   sec,
	}
	if sec > 0 {
		s.RouterMBPerHr = (float64(routerRx+routerTx) / (1024 * 1024)) * (3600.0 / sec)
		s.NetDevMBPerHr = (float64(netDevRx+netDevTx) / (1024 * 1024)) * (3600.0 / sec)
	}
	return s
}

// readNetDevBytes sums rx/tx bytes across all non-loopback interfaces in /proc/self/net/dev (Linux).
func readNetDevBytes() (rx uint64, tx uint64) {
	f, err := os.Open("/proc/self/net/dev")
	if err != nil {
		return 0, 0
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		iface, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		iface = strings.TrimSpace(iface)
		if iface == "lo" || iface == "" {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			continue
		}
		r, err1 := strconv.ParseUint(fields[0], 10, 64)
		t, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 == nil && err2 == nil {
			rx += r
			tx += t
		}
	}
	return rx, tx
}

func printSummary(rep *report) {
	fmt.Println("\n=== netbench summary ===")
	fmt.Printf("network:          %s (%s, cold=%v)\n", rep.Network, rep.Role, rep.ColdStart)
	fmt.Printf("address:          %s\n", rep.Address)
	fmt.Printf("time to online:   %.2fs\n", rep.TimeToOnlineMS/1000.0)
	if len(rep.Dials) > 0 {
		fmt.Printf("dials:            %d/%d succeeded (p50=%.0fms p95=%.0fms max=%.0fms)\n",
			rep.DialSuccesses, len(rep.Dials), rep.DialP50MS, rep.DialP95MS, rep.DialMaxMS)
	}
	if rep.BulkPayloadKB > 0 {
		fmt.Printf("bulk %d KiB:     %.1f KiB/s (digest_ok=%v)\n",
			rep.BulkPayloadKB, rep.BulkThroughputKBps, rep.BulkDigestOK)
	}
	if rep.HoldPingsSent > 0 {
		fmt.Printf("hold stability:   %d/%d pings ok, %d drops\n",
			rep.HoldPingsOK, rep.HoldPingsSent, rep.HoldDrops)
	}
	if rep.SessionBandwidth != nil {
		fmt.Printf("session bytes:    app(rx=%d tx=%d) router(rx=%d tx=%d, %.2f MiB/hr) netdev(rx=%d tx=%d, %.2f MiB/hr)\n",
			rep.SessionBandwidth.AppRxBytes, rep.SessionBandwidth.AppTxBytes,
			rep.SessionBandwidth.RouterRxBytes, rep.SessionBandwidth.RouterTxBytes, rep.SessionBandwidth.RouterMBPerHr,
			rep.SessionBandwidth.NetDevRxBytes, rep.SessionBandwidth.NetDevTxBytes, rep.SessionBandwidth.NetDevMBPerHr,
		)
	}
}
