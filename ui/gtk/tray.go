//go:build (linux && !android) || freebsd || openbsd

package gtk

import (
	"bytes"
	"encoding/binary"
	"image"
	_ "image/png"
	"sync"

	"github.com/bounce-chat/bounce/ui/assets"
	"github.com/bounce-chat/bounce/ui/i18n"
	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

const (
	sniWatcherBus  = "org.kde.StatusNotifierWatcher"
	sniWatcherPath = dbus.ObjectPath("/StatusNotifierWatcher")
	sniItemPath    = dbus.ObjectPath("/StatusNotifierItem")
	sniMenuPath    = dbus.ObjectPath("/MenuBar")
	sniItemIface   = "org.kde.StatusNotifierItem"
	dbusMenuIface  = "com.canonical.dbusmenu"

	menuItemShow = int32(1)
	menuItemQuit = int32(2)
)

type sniPixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

type dbusMenuLayout struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

type trayManager struct {
	mu       sync.Mutex
	conn     *dbus.Conn
	props    *prop.Properties
	enabled  bool
	revision uint32
	onShow   func()
	onQuit   func()
}

var appTray = &trayManager{}

func (tm *trayManager) available() bool {
	conn, err := dbus.SessionBusPrivateNoAutoStartup()
	if err != nil {
		return false
	}
	if err := conn.Auth(nil); err != nil {
		conn.Close()
		return false
	}
	if err := conn.Hello(); err != nil {
		conn.Close()
		return false
	}
	var hasOwner bool
	err = conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, sniWatcherBus).Store(&hasOwner)
	conn.Close()
	return err == nil && hasOwner
}

func (tm *trayManager) start(onShow, onQuit func()) bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.onShow = onShow
	tm.onQuit = onQuit
	if tm.enabled && tm.conn != nil {
		return true
	}

	conn, err := dbus.SessionBusPrivateNoAutoStartup()
	if err != nil {
		return false
	}
	if err := conn.Auth(nil); err != nil {
		conn.Close()
		return false
	}
	if err := conn.Hello(); err != nil {
		conn.Close()
		return false
	}

	var hasOwner bool
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, sniWatcherBus).Store(&hasOwner); err != nil || !hasOwner {
		conn.Close()
		return false
	}

	item := &sniItem{tm: tm}
	menu := &sniMenu{tm: tm}
	if err := conn.Export(item, sniItemPath, sniItemIface); err != nil {
		conn.Close()
		return false
	}
	if err := conn.Export(menu, sniMenuPath, dbusMenuIface); err != nil {
		conn.Close()
		return false
	}

	pixmaps := loadTrayIconPixmaps()
	propSpec := map[string]map[string]*prop.Prop{
		sniItemIface: {
			"Category":   {Value: "Communications", Writable: false, Emit: prop.EmitFalse},
			"Id":         {Value: "chat.bounce", Writable: false, Emit: prop.EmitFalse},
			"Title":      {Value: i18n.AppName(), Writable: false, Emit: prop.EmitTrue},
			"Status":     {Value: "Active", Writable: false, Emit: prop.EmitTrue},
			"IconName":   {Value: "bounce", Writable: false, Emit: prop.EmitFalse},
			"IconPixmap": {Value: pixmaps, Writable: false, Emit: prop.EmitFalse},
			"ItemIsMenu": {Value: false, Writable: false, Emit: prop.EmitFalse},
			"Menu":       {Value: sniMenuPath, Writable: false, Emit: prop.EmitFalse},
		},
	}
	props, err := prop.Export(conn, sniItemPath, propSpec)
	if err != nil {
		conn.Close()
		return false
	}

	menuPropSpec := map[string]map[string]*prop.Prop{
		dbusMenuIface: {
			"Version":       {Value: uint32(3), Writable: false, Emit: prop.EmitFalse},
			"TextDirection": {Value: "ltr", Writable: false, Emit: prop.EmitFalse},
			"Status":        {Value: "normal", Writable: false, Emit: prop.EmitFalse},
		},
	}
	if _, err := prop.Export(conn, sniMenuPath, menuPropSpec); err != nil {
		conn.Close()
		return false
	}

	call := conn.Object(sniWatcherBus, sniWatcherPath).Call(
		sniWatcherBus+".RegisterStatusNotifierItem", 0, string(sniItemPath),
	)
	if call.Err != nil {
		conn.Close()
		return false
	}

	tm.conn = conn
	tm.props = props
	tm.enabled = true
	tm.revision = 1
	return true
}

func (tm *trayManager) stop() {
	tm.mu.Lock()
	conn := tm.conn
	tm.conn = nil
	tm.props = nil
	tm.enabled = false
	tm.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

func (tm *trayManager) isActive() bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.enabled && tm.conn != nil
}

func (tm *trayManager) refreshLabels() {
	tm.mu.Lock()
	conn := tm.conn
	tm.revision++
	rev := tm.revision
	tm.mu.Unlock()
	if conn != nil {
		_ = conn.Emit(sniMenuPath, dbusMenuIface+".LayoutUpdated", rev, int32(0))
	}
}

type sniItem struct {
	tm *trayManager
}

func (s *sniItem) Activate(x, y int32) *dbus.Error {
	s.tm.mu.Lock()
	cb := s.tm.onShow
	s.tm.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}

func (s *sniItem) SecondaryActivate(x, y int32) *dbus.Error {
	return s.Activate(x, y)
}

func (s *sniItem) ContextMenu(x, y int32) *dbus.Error {
	return nil
}

func (s *sniItem) Scroll(delta int32, orientation string) *dbus.Error {
	return nil
}

type sniMenu struct {
	tm *trayManager
}

func (m *sniMenu) GetLayout(parentID int32, recursionDepth int32, propertyNames []string) (uint32, dbusMenuLayout, *dbus.Error) {
	m.tm.mu.Lock()
	rev := m.tm.revision
	m.tm.mu.Unlock()

	showItem := dbusMenuLayout{
		ID: menuItemShow,
		Properties: map[string]dbus.Variant{
			"label":   dbus.MakeVariant(i18n.TrayShow()),
			"enabled": dbus.MakeVariant(true),
			"visible": dbus.MakeVariant(true),
		},
	}
	quitItem := dbusMenuLayout{
		ID: menuItemQuit,
		Properties: map[string]dbus.Variant{
			"label":   dbus.MakeVariant(i18n.ActionQuit()),
			"enabled": dbus.MakeVariant(true),
			"visible": dbus.MakeVariant(true),
		},
	}
	root := dbusMenuLayout{
		ID: 0,
		Properties: map[string]dbus.Variant{
			"children-display": dbus.MakeVariant("submenu"),
		},
		Children: []dbus.Variant{
			dbus.MakeVariant(showItem),
			dbus.MakeVariant(quitItem),
		},
	}
	return rev, root, nil
}

func (m *sniMenu) GetGroupProperties(ids []int32, propertyNames []string) ([]struct {
	ID         int32
	Properties map[string]dbus.Variant
}, *dbus.Error) {
	var out []struct {
		ID         int32
		Properties map[string]dbus.Variant
	}
	for _, id := range ids {
		switch id {
		case menuItemShow:
			out = append(out, struct {
				ID         int32
				Properties map[string]dbus.Variant
			}{ID: id, Properties: map[string]dbus.Variant{"label": dbus.MakeVariant(i18n.TrayShow())}})
		case menuItemQuit:
			out = append(out, struct {
				ID         int32
				Properties map[string]dbus.Variant
			}{ID: id, Properties: map[string]dbus.Variant{"label": dbus.MakeVariant(i18n.ActionQuit())}})
		}
	}
	return out, nil
}

func (m *sniMenu) Event(id int32, eventID string, data dbus.Variant, timestamp uint32) *dbus.Error {
	if eventID != "clicked" {
		return nil
	}
	m.tm.mu.Lock()
	onShow := m.tm.onShow
	onQuit := m.tm.onQuit
	m.tm.mu.Unlock()

	switch id {
	case menuItemShow:
		if onShow != nil {
			onShow()
		}
	case menuItemQuit:
		if onQuit != nil {
			onQuit()
		}
	}
	return nil
}

func (m *sniMenu) AboutToShow(id int32) (bool, *dbus.Error) {
	return false, nil
}

func loadTrayIconPixmaps() []sniPixmap {
	raw, err := assets.FS.ReadFile("icon.png")
	if err != nil {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	const size = 32
	sb := img.Bounds()
	buf := make([]byte, size*size*4)
	off := 0
	for y := 0; y < size; y++ {
		sy := sb.Min.Y + (y*sb.Dy())/size
		for x := 0; x < size; x++ {
			sx := sb.Min.X + (x*sb.Dx())/size
			r, g, b, a := img.At(sx, sy).RGBA()
			// SNI expects ARGB32 in network byte order (big-endian).
			val := uint32(a>>8)<<24 | uint32(r>>8)<<16 | uint32(g>>8)<<8 | uint32(b>>8)
			binary.BigEndian.PutUint32(buf[off:off+4], val)
			off += 4
		}
	}
	return []sniPixmap{{Width: size, Height: size, Data: buf}}
}
