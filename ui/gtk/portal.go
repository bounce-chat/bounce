//go:build (linux && !android) || freebsd || openbsd

package gtk

import (
	"sync"

	"github.com/godbus/dbus/v5"
)

const (
	portalDest      = "org.freedesktop.portal.Desktop"
	portalPath      = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalSettings  = "org.freedesktop.portal.Settings"
	portalNamespace = "org.freedesktop.appearance"
	portalColorKey  = "color-scheme"
)

var (
	portalMutex sync.Mutex
	portalConn  *dbus.Conn
	portalStop  chan struct{}
)

// startColorSchemeMonitor reads the XDG Desktop Portal color-scheme preference (1 = prefer dark)
// and watches SettingChanged without spawning an orphan D-Bus session bus.
func startColorSchemeMonitor(onChange func(preferDark bool)) (initialDark bool, supported bool) {
	conn, err := dbus.SessionBusPrivateNoAutoStartup()
	if err != nil {
		return false, false
	}
	if err := conn.Auth(nil); err != nil {
		conn.Close()
		return false, false
	}
	if err := conn.Hello(); err != nil {
		conn.Close()
		return false, false
	}

	obj := conn.Object(portalDest, portalPath)
	var variant dbus.Variant
	err = obj.Call(portalSettings+".Read", 0, portalNamespace, portalColorKey).Store(&variant)
	if err != nil {
		conn.Close()
		return false, false
	}
	initialDark = parsePortalColorScheme(variant)

	err = conn.AddMatchSignal(
		dbus.WithMatchSender(portalDest),
		dbus.WithMatchInterface(portalSettings),
		dbus.WithMatchMember("SettingChanged"),
		dbus.WithMatchObjectPath(portalPath),
	)
	if err != nil {
		conn.Close()
		return initialDark, true
	}

	sigCh := make(chan *dbus.Signal, 8)
	conn.Signal(sigCh)
	stopCh := make(chan struct{})

	portalMutex.Lock()
	portalConn = conn
	portalStop = stopCh
	portalMutex.Unlock()

	go func() {
		for {
			select {
			case <-stopCh:
				return
			case sig, ok := <-sigCh:
				if !ok {
					return
				}
				if len(sig.Body) < 3 {
					continue
				}
				ns, ok1 := sig.Body[0].(string)
				key, ok2 := sig.Body[1].(string)
				val, ok3 := sig.Body[2].(dbus.Variant)
				if !ok1 || !ok2 || !ok3 || ns != portalNamespace || key != portalColorKey {
					continue
				}
				if onChange != nil {
					onChange(parsePortalColorScheme(val))
				}
			}
		}
	}()

	return initialDark, true
}

func stopColorSchemeMonitor() {
	portalMutex.Lock()
	stop := portalStop
	conn := portalConn
	portalStop = nil
	portalConn = nil
	portalMutex.Unlock()

	if stop != nil {
		close(stop)
	}
	if conn != nil {
		conn.Close()
	}
}

func parsePortalColorScheme(v dbus.Variant) bool {
	// XDG portal wraps the value inside a variant (Read returns v containing u).
	raw := v.Value()
	if inner, ok := raw.(dbus.Variant); ok {
		raw = inner.Value()
	}
	switch n := raw.(type) {
	case uint32:
		return n == 1
	case int32:
		return n == 1
	case uint64:
		return n == 1
	default:
		return false
	}
}
