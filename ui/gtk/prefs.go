package gtk

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

const (
	themeSystem = "system"
	themeLight  = "light"
	themeDark   = "dark"

	defaultWindowWidth  = 960
	defaultWindowHeight = 700
)

// Prefs stores local per-device UI preferences outside the encrypted chat database.
type Prefs struct {
	ThemeMode               string `json:"theme_mode"`
	Language                string `json:"language"`
	SystemTray              bool   `json:"system_tray"`
	WindowWidth             int    `json:"window_width"`
	WindowHeight            int    `json:"window_height"`
	DismissedHistoryWarning bool   `json:"dismissed_history_warning"`
	DismissedRecoveryBanner bool   `json:"dismissed_recovery_banner"`
}

var prefsMutex sync.Mutex

func defaultPrefs() Prefs {
	return Prefs{
		ThemeMode:    themeSystem,
		Language:     "en",
		SystemTray:   false,
		WindowWidth:  defaultWindowWidth,
		WindowHeight: defaultWindowHeight,
	}
}

func defaultPrefsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "bounce", "gtk-prefs.json"), nil
}

func normalizePrefs(p Prefs) Prefs {
	switch p.ThemeMode {
	case themeSystem, themeLight, themeDark:
	default:
		p.ThemeMode = themeSystem
	}
	if p.Language == "" {
		p.Language = "en"
	}
	if p.WindowWidth < 360 || p.WindowWidth > 7680 {
		p.WindowWidth = defaultWindowWidth
	}
	if p.WindowHeight < 360 || p.WindowHeight > 4320 {
		p.WindowHeight = defaultWindowHeight
	}
	return p
}

func loadPrefsFrom(path string) Prefs {
	prefsMutex.Lock()
	defer prefsMutex.Unlock()

	p := defaultPrefs()
	if path == "" {
		return p
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return p
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return defaultPrefs()
	}
	return normalizePrefs(p)
}

func savePrefsTo(path string, p Prefs) error {
	if path == "" {
		return errors.New("preferences path is empty")
	}
	p = normalizePrefs(p)

	prefsMutex.Lock()
	defer prefsMutex.Unlock()

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
