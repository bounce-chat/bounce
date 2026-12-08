// Package i18n provides Bounce's shared localized string catalog.
//
// The source of truth is ui/i18n/locales/en.json (plus any additional
// <locale>.json files in ui/i18n/locales/). Run `go generate ./ui/i18n` after
// editing a locale file to regenerate catalog_gen.go and the Android string
// resources.
package i18n

//go:generate go run gen.go

import (
	"embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

//go:embed locales/*.json
var localeFS embed.FS

// LocaleInfo describes a bundled translation selectable by the user.
type LocaleInfo struct {
	Tag  string
	Flag string
	Name string
}

// Label returns the display label shown in language pickers: flag emoji
// followed by the native language name.
func (l LocaleInfo) Label() string {
	if l.Flag == "" {
		return l.Name
	}
	return l.Flag + " " + l.Name
}

// LocaleByTag returns metadata for a bundled locale tag.
func LocaleByTag(tag string) (LocaleInfo, bool) {
	norm := normalizeLocale(tag)
	for _, loc := range AvailableLocales {
		if loc.Tag == norm {
			return loc, true
		}
	}
	return LocaleInfo{}, false
}

// Entry is one entry from a locale JSON file.
//
// Plain strings set Text. Plural strings omit Text and populate the CLDR
// cardinal plural forms required by their locale (Zero, One, Two, Few, Many,
// Other — Other is always required as the catch-all fallback).
type Entry struct {
	Comment string   `json:"comment,omitempty"`
	Args    []string `json:"args,omitempty"`
	Text    string   `json:"text,omitempty"`
	Zero    string   `json:"zero,omitempty"`
	One     string   `json:"one,omitempty"`
	Two     string   `json:"two,omitempty"`
	Few     string   `json:"few,omitempty"`
	Many    string   `json:"many,omitempty"`
	Other   string   `json:"other,omitempty"`
}

func (e Entry) pluralForm(cat PluralCategory) string {
	switch cat {
	case PluralZero:
		if e.Zero != "" {
			return e.Zero
		}
	case PluralOne:
		if e.One != "" {
			return e.One
		}
	case PluralTwo:
		if e.Two != "" {
			return e.Two
		}
	case PluralFew:
		if e.Few != "" {
			return e.Few
		}
	case PluralMany:
		if e.Many != "" {
			return e.Many
		}
	}
	return e.Other
}

// Catalog resolves localized strings for a locale, falling back to English for
// any key missing in the selected locale.
type Catalog struct {
	locale   string
	entries  map[string]Entry
	fallback *Catalog
}

var (
	defaultMu  sync.RWMutex
	englishCat *Catalog
	defaultCat *Catalog
)

func init() {
	var err error
	englishCat, err = loadFromFS("en", nil)
	if err != nil {
		panic("i18n: failed to load embedded en.json: " + err.Error())
	}
	defaultCat = englishCat
}

// Default returns the process-wide active Catalog.
func Default() *Catalog {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultCat
}

// SetLocale switches the process-wide default catalog to tag (e.g. "en",
// "es", "fr_CA"). Unknown locales fall back cleanly to English.
func SetLocale(tag string) error {
	cat, err := LoadLocale(tag)
	if err != nil {
		return err
	}
	defaultMu.Lock()
	defaultCat = cat
	defaultMu.Unlock()
	return nil
}

// LoadLocale returns a Catalog for tag, falling back to base language tags
// (e.g. "es_MX" -> "es") and then English for missing entries.
func LoadLocale(tag string) (*Catalog, error) {
	norm := normalizeLocale(tag)
	if norm == "" || norm == "en" {
		return englishCat, nil
	}
	if cat, err := loadFromFS(norm, englishCat); err == nil {
		return cat, nil
	}
	if base, _, ok := strings.Cut(norm, "-"); ok && base != "" {
		if base == "en" {
			return englishCat, nil
		}
		if cat, err := loadFromFS(base, englishCat); err == nil {
			return cat, nil
		}
	}
	return englishCat, fmt.Errorf("i18n: locale %q not found", tag)
}

func loadFromFS(tag string, fallback *Catalog) (*Catalog, error) {
	data, err := localeFS.ReadFile("locales/" + tag + ".json")
	if err != nil {
		return nil, err
	}
	var entries map[string]Entry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("parse locales/%s.json: %w", tag, err)
	}
	return &Catalog{
		locale:   tag,
		entries:  entries,
		fallback: fallback,
	}, nil
}

// Locale returns the resolved BCP-47-like tag of this catalog.
func (c *Catalog) Locale() string {
	return c.locale
}

func (c *Catalog) lookup(key string) Entry {
	if e, ok := c.entries[key]; ok {
		return e
	}
	if c.fallback != nil {
		return c.fallback.lookup(key)
	}
	return Entry{Text: key}
}

func (c *Catalog) text(key string, pairs ...string) string {
	e := c.lookup(key)
	return substitute(e.Text, pairs...)
}

func (c *Catalog) plural(key string, count int, pairs ...string) string {
	e, ok := c.entries[key]
	if !ok {
		if c.fallback != nil {
			// Evaluate using the fallback catalog's own plural rules (e.g. an
			// untranslated key in Russian falls back to English using English rules).
			return c.fallback.plural(key, count, pairs...)
		}
		return substitute(key, pairs...)
	}
	cat := PluralCategoryFor(c.locale, count)
	tmpl := e.pluralForm(cat)
	return substitute(tmpl, pairs...)
}

func substitute(tmpl string, pairs ...string) string {
	if len(pairs) == 0 {
		return tmpl
	}
	return strings.NewReplacer(pairs...).Replace(tmpl)
}

func formatInt(n int) string {
	return strconv.Itoa(n)
}

func normalizeLocale(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, ".@"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.ReplaceAll(s, "_", "-")
	lower := strings.ToLower(s)
	if lower == "" || lower == "c" || lower == "posix" {
		return ""
	}
	return lower
}
