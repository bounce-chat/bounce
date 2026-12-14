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
	"github.com/godbus/dbus/v5/introspect"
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

type sniToolTip struct {
	IconName    string
	IconPixmap  []sniPixmap
	Title       string
	Description string
}

type dbusMenuLayout struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

type dbusMenuItemProps struct {
	ID         int32
	Properties map[string]dbus.Variant
}

type dbusMenuEvent struct {
	ID        int32
	EventID   string
	Data      dbus.Variant
	Timestamp uint32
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
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, sniWatcherBus).Store(&hasOwner); err != nil || !hasOwner {
		conn.Close()
		return false
	}
	v, err := conn.Object(sniWatcherBus, sniWatcherPath).GetProperty(sniWatcherBus + ".IsStatusNotifierHostRegistered")
	conn.Close()
	if err != nil {
		return false
	}
	registered, ok := v.Value().(bool)
	return ok && registered
}

func (tm *trayManager) start(useThemeIcon bool, onShow, onQuit func()) bool {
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

	iconName := ""
	if useThemeIcon {
		iconName = "bounce"
	}
	pixmaps := loadTrayIconPixmaps()
	propSpec := map[string]map[string]*prop.Prop{
		sniItemIface: {
			"Category":            {Value: "Communications", Writable: false, Emit: prop.EmitFalse},
			"Id":                  {Value: "chat.bounce", Writable: false, Emit: prop.EmitFalse},
			"Title":               {Value: i18n.AppName(), Writable: false, Emit: prop.EmitTrue},
			"Status":              {Value: "Active", Writable: false, Emit: prop.EmitTrue},
			"WindowId":            {Value: int32(0), Writable: false, Emit: prop.EmitFalse},
			"IconName":            {Value: iconName, Writable: false, Emit: prop.EmitFalse},
			"IconThemePath":       {Value: "", Writable: false, Emit: prop.EmitFalse},
			"IconPixmap":          {Value: pixmaps, Writable: false, Emit: prop.EmitFalse},
			"OverlayIconName":     {Value: "", Writable: false, Emit: prop.EmitFalse},
			"OverlayIconPixmap":   {Value: []sniPixmap{}, Writable: false, Emit: prop.EmitFalse},
			"AttentionIconName":   {Value: "", Writable: false, Emit: prop.EmitFalse},
			"AttentionIconPixmap": {Value: []sniPixmap{}, Writable: false, Emit: prop.EmitFalse},
			"AttentionMovieName":  {Value: "", Writable: false, Emit: prop.EmitFalse},
			"ToolTip":             {Value: sniToolTip{Title: i18n.AppName()}, Writable: false, Emit: prop.EmitFalse},
			"ItemIsMenu":          {Value: false, Writable: false, Emit: prop.EmitFalse},
			"Menu":                {Value: sniMenuPath, Writable: false, Emit: prop.EmitFalse},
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
			"IconThemePath": {Value: []string{}, Writable: false, Emit: prop.EmitFalse},
		},
	}
	menuProps, err := prop.Export(conn, sniMenuPath, menuPropSpec)
	if err != nil {
		conn.Close()
		return false
	}

	itemIntro := &introspect.Node{
		Name: string(sniItemPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       sniItemIface,
				Methods:    introspect.Methods(item),
				Properties: props.Introspection(sniItemIface),
			},
		},
	}
	_ = conn.Export(introspect.NewIntrospectable(itemIntro), sniItemPath, "org.freedesktop.DBus.Introspectable")

	menuIntro := &introspect.Node{
		Name: string(sniMenuPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       dbusMenuIface,
				Methods:    introspect.Methods(menu),
				Properties: menuProps.Introspection(dbusMenuIface),
				Signals: []introspect.Signal{
					{
						Name: "LayoutUpdated",
						Args: []introspect.Arg{
							{Name: "revision", Type: "u"},
							{Name: "parent", Type: "i"},
						},
					},
				},
			},
		},
	}
	_ = conn.Export(introspect.NewIntrospectable(menuIntro), sniMenuPath, "org.freedesktop.DBus.Introspectable")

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

func (m *sniMenu) itemProperties(id int32) (map[string]dbus.Variant, bool) {
	switch id {
	case menuItemShow:
		return map[string]dbus.Variant{
			"type":    dbus.MakeVariant("standard"),
			"label":   dbus.MakeVariant(i18n.TrayShow()),
			"enabled": dbus.MakeVariant(true),
			"visible": dbus.MakeVariant(true),
		}, true
	case menuItemQuit:
		return map[string]dbus.Variant{
			"type":    dbus.MakeVariant("standard"),
			"label":   dbus.MakeVariant(i18n.ActionQuit()),
			"enabled": dbus.MakeVariant(true),
			"visible": dbus.MakeVariant(true),
		}, true
	default:
		return nil, false
	}
}

func (m *sniMenu) GetLayout(parentID int32, recursionDepth int32, propertyNames []string) (uint32, dbusMenuLayout, *dbus.Error) {
	m.tm.mu.Lock()
	rev := m.tm.revision
	m.tm.mu.Unlock()

	if props, ok := m.itemProperties(parentID); ok {
		return rev, dbusMenuLayout{ID: parentID, Properties: props}, nil
	}

	showProps, _ := m.itemProperties(menuItemShow)
	quitProps, _ := m.itemProperties(menuItemQuit)
	showItem := dbusMenuLayout{
		ID:         menuItemShow,
		Properties: showProps,
	}
	quitItem := dbusMenuLayout{
		ID:         menuItemQuit,
		Properties: quitProps,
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

func (m *sniMenu) GetGroupProperties(ids []int32, propertyNames []string) ([]dbusMenuItemProps, *dbus.Error) {
	out := make([]dbusMenuItemProps, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			out = append(out, dbusMenuItemProps{
				ID:         0,
				Properties: map[string]dbus.Variant{"children-display": dbus.MakeVariant("submenu")},
			})
			continue
		}
		if props, ok := m.itemProperties(id); ok {
			out = append(out, dbusMenuItemProps{
				ID:         id,
				Properties: props,
			})
		}
	}
	return out, nil
}

func (m *sniMenu) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	if id == 0 && name == "children-display" {
		return dbus.MakeVariant("submenu"), nil
	}
	if props, ok := m.itemProperties(id); ok {
		if v, exists := props[name]; exists {
			return v, nil
		}
	}
	return dbus.MakeVariant(""), nil
}

func (m *sniMenu) triggerEvent(id int32, eventID string) {
	if eventID != "clicked" {
		return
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
}

func (m *sniMenu) Event(id int32, eventID string, data dbus.Variant, timestamp uint32) *dbus.Error {
	m.triggerEvent(id, eventID)
	return nil
}

func (m *sniMenu) EventGroup(events []dbusMenuEvent) ([]int32, *dbus.Error) {
	for _, ev := range events {
		m.triggerEvent(ev.ID, ev.EventID)
	}
	return []int32{}, nil
}

func (m *sniMenu) AboutToShow(id int32) (bool, *dbus.Error) {
	return false, nil
}

func (m *sniMenu) AboutToShowGroup(ids []int32) ([]int32, []int32, *dbus.Error) {
	return []int32{}, []int32{}, nil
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
	sb := img.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return nil
	}

	sizes := []int{24, 32, 48}
	out := make([]sniPixmap, 0, len(sizes))
	for _, size := range sizes {
		dw, dh := size, size
		if sw > sh {
			dh = (size*sh + sw/2) / sw
			if dh < 1 {
				dh = 1
			}
		} else if sh > sw {
			dw = (size*sw + sh/2) / sh
			if dw < 1 {
				dw = 1
			}
		}
		ox := (size - dw) / 2
		oy := (size - dh) / 2

		buf := make([]byte, size*size*4)
		for y := 0; y < dh; y++ {
			sy0 := sb.Min.Y + (y*sh)/dh
			sy1 := sb.Min.Y + ((y+1)*sh)/dh
			if sy1 <= sy0 {
				sy1 = sy0 + 1
			}
			for x := 0; x < dw; x++ {
				sx0 := sb.Min.X + (x*sw)/dw
				sx1 := sb.Min.X + ((x+1)*sw)/dw
				if sx1 <= sx0 {
					sx1 = sx0 + 1
				}
				var sumR, sumG, sumB, sumA uint64
				for sy := sy0; sy < sy1; sy++ {
					for sx := sx0; sx < sx1; sx++ {
						r, g, b, a := img.At(sx, sy).RGBA()
						sumR += uint64(r)
						sumG += uint64(g)
						sumB += uint64(b)
						sumA += uint64(a)
					}
				}
				count := uint64((sx1 - sx0) * (sy1 - sy0))
				a8 := uint32((sumA / count) >> 8)
				var r8, g8, b8 uint32
				if sumA > 0 {
					r8 = uint32((sumR * 255) / sumA)
					g8 = uint32((sumG * 255) / sumA)
					b8 = uint32((sumB * 255) / sumA)
					if r8 > 255 {
						r8 = 255
					}
					if g8 > 255 {
						g8 = 255
					}
					if b8 > 255 {
						b8 = 255
					}
				}
				// SNI expects straight ARGB32 in network byte order (big-endian).
				off := ((oy+y)*size + (ox + x)) * 4
				val := a8<<24 | r8<<16 | g8<<8 | b8
				binary.BigEndian.PutUint32(buf[off:off+4], val)
			}
		}
		out = append(out, sniPixmap{Width: int32(size), Height: int32(size), Data: buf})
	}
	return out
}
