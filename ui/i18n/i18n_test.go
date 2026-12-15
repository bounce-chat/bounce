package i18n

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCatalogBasics(t *testing.T) {
	if got := AppName(); got != "Bounce" {
		t.Fatalf("AppName() = %q, want Bounce", got)
	}
	if got := DevicesRevokeTitle("Laptop"); got != "Revoke Laptop?" {
		t.Fatalf("DevicesRevokeTitle = %q", got)
	}
	if got := DevicesSeenHours(1); got != "1 hour ago" {
		t.Fatalf("DevicesSeenHours(1) = %q", got)
	}
	if got := DevicesSeenHours(5); got != "5 hours ago" {
		t.Fatalf("DevicesSeenHours(5) = %q", got)
	}
	if got := ConvSysUserInvited("{target}", "Bob"); got != "{target} invited Bob" {
		t.Fatalf("single-pass substitution failed: %q", got)
	}
	if got := ThreadDraftPrefix(); got != "Draft: " {
		t.Fatalf("ThreadDraftPrefix() = %q, want trailing space preserved", got)
	}
	if got := Default().Locale(); got != "en" {
		t.Fatalf("Default().Locale() = %q, want en", got)
	}
	if len(AvailableLocales) == 0 || AvailableLocales[0].Tag != "en" {
		t.Fatalf("AvailableLocales = %+v, want en first", AvailableLocales)
	}
	if got := AvailableLocales[0].Label(); got != "🇺🇸 English" {
		t.Fatalf("AvailableLocales[0].Label() = %q, want 🇺🇸 English", got)
	}
}

func TestUnknownLocaleFallsBackToEnglish(t *testing.T) {
	cat, err := LoadLocale("zz-ZZ")
	if err == nil {
		t.Fatal("expected error for missing locale")
	}
	if cat.AppName() != "Bounce" {
		t.Fatalf("fallback AppName() = %q", cat.AppName())
	}
}

func TestGeneratedFilesUpToDate(t *testing.T) {
	// Verify every locale file parses cleanly and that running gen.go produces
	// byte-identical catalog_gen.go and Android strings.xml files.
	beforeGo, err := os.ReadFile("catalog_gen.go")
	if err != nil {
		t.Fatalf("read catalog_gen.go: %v", err)
	}
	csPath := filepath.Join("..", "windows", "Bounce", "I18n", "Strings.g.cs")
	beforeCS, err := os.ReadFile(csPath)
	if err != nil {
		t.Fatalf("read Windows %s: %v", csPath, err)
	}
	localeFiles, err := filepath.Glob("locales/*.json")
	if err != nil {
		t.Fatalf("glob locales: %v", err)
	}
	androidPaths := make(map[string]string, len(localeFiles))
	beforeAndroid := make(map[string][]byte, len(localeFiles))
	for _, f := range localeFiles {
		tag := strings.TrimSuffix(filepath.Base(f), ".json")
		valuesDir := "values"
		if tag != "en" {
			lang, region, hasRegion := strings.Cut(tag, "-")
			switch lang {
			case "he":
				lang = "iw"
			case "id":
				lang = "in"
			case "yi":
				lang = "ji"
			}
			if hasRegion {
				valuesDir = "values-" + lang + "-r" + strings.ToUpper(region)
			} else {
				valuesDir = "values-" + lang
			}
		}
		p := filepath.Join("..", "android", "app", "src", "main", "res", valuesDir, "strings.xml")
		androidPaths[tag] = p
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read Android %s: %v", p, err)
		}
		beforeAndroid[tag] = data
	}

	cmd := exec.Command("go", "run", "gen.go")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go run gen.go failed: %v\n%s", err, out)
	}

	normalizeLF := func(b []byte) []byte {
		return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	}
	checkFile := func(path string, before []byte, msg string) {
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("re-read %s: %v", path, err)
		}
		if !bytes.Equal(normalizeLF(before), normalizeLF(after)) {
			t.Fatal(msg)
		}
		// Preserve original checkout line endings (e.g. CRLF on Windows) so running tests doesn't dirty git status.
		if !bytes.Equal(before, after) {
			_ = os.WriteFile(path, before, 0o644)
		}
	}

	checkFile("catalog_gen.go", beforeGo, "ui/i18n/catalog_gen.go is out of date; run `go generate ./ui/i18n`")
	checkFile(csPath, beforeCS, csPath+" is out of date; run `go generate ./ui/i18n`")
	for tag, p := range androidPaths {
		checkFile(p, beforeAndroid[tag], p+" is out of date; run `go generate ./ui/i18n`")
	}
}

func TestPluralCategories(t *testing.T) {
	cases := []struct {
		locale string
		count  int
		want   PluralCategory
	}{
		// English / Germanic
		{"en", 0, PluralOther},
		{"en", 1, PluralOne},
		{"en", -1, PluralOne},
		{"en", 2, PluralOther},
		{"en", 21, PluralOther},
		{"de", 1, PluralOne},
		{"de", 2, PluralOther},

		// French & Portuguese
		{"fr", 0, PluralOne},
		{"fr", 1, PluralOne},
		{"fr", 2, PluralOther},
		{"fr", 1_000_000, PluralMany},
		{"pt-br", 0, PluralOne},
		{"pt-br", 1, PluralOne},
		{"pt-br", 2, PluralOther},
		{"pt-pt", 0, PluralOther},
		{"pt-pt", 1, PluralOne},

		// East Slavic (Russian / Ukrainian)
		{"ru", 0, PluralMany},
		{"ru", 1, PluralOne},
		{"ru", 2, PluralFew},
		{"ru", 4, PluralFew},
		{"ru", 5, PluralMany},
		{"ru", 11, PluralMany},
		{"ru", 12, PluralMany},
		{"ru", 14, PluralMany},
		{"ru", 21, PluralOne},
		{"ru", 22, PluralFew},
		{"ru", 25, PluralMany},
		{"ru", 101, PluralOne},
		{"ru", 111, PluralMany},
		{"uk", 23, PluralFew},

		// Polish
		{"pl", 0, PluralMany},
		{"pl", 1, PluralOne},
		{"pl", 2, PluralFew},
		{"pl", 5, PluralMany},
		{"pl", 12, PluralMany},
		{"pl", 21, PluralMany},
		{"pl", 22, PluralFew},
		{"pl", 25, PluralMany},

		// Czech / Slovak
		{"cs", 0, PluralOther},
		{"cs", 1, PluralOne},
		{"cs", 2, PluralFew},
		{"cs", 4, PluralFew},
		{"cs", 5, PluralOther},

		// Arabic (all 6 categories)
		{"ar", 0, PluralZero},
		{"ar", 1, PluralOne},
		{"ar", 2, PluralTwo},
		{"ar", 3, PluralFew},
		{"ar", 10, PluralFew},
		{"ar", 11, PluralMany},
		{"ar", 99, PluralMany},
		{"ar", 100, PluralOther},
		{"ar", 101, PluralOther},
		{"ar", 103, PluralFew},
		{"ar", 111, PluralMany},

		// Hebrew
		{"he", 0, PluralOther},
		{"he", 1, PluralOne},
		{"he", 2, PluralTwo},
		{"he", 3, PluralOther},

		// CJK / no plural distinction
		{"ja", 0, PluralOther},
		{"ja", 1, PluralOther},
		{"ja", 5, PluralOther},
		{"zh-cn", 1, PluralOther},
		{"ko", 1, PluralOther},
	}

	for _, tc := range cases {
		if got := PluralCategoryFor(tc.locale, tc.count); got != tc.want {
			t.Errorf("PluralCategoryFor(%q, %d) = %q, want %q", tc.locale, tc.count, got, tc.want)
		}
	}
}

func TestComplexPluralResolutionAndFallback(t *testing.T) {
	ruCat := &Catalog{
		locale:   "ru",
		fallback: englishCat,
		entries: map[string]Entry{
			"conv_member_count": {
				One:   "{count} участник",
				Few:   "{count} участника",
				Many:  "{count} участников",
				Other: "{count} участника",
			},
		},
	}

	if got := ruCat.ConvMemberCount(1); got != "1 участник" {
		t.Fatalf("ru 1 = %q", got)
	}
	if got := ruCat.ConvMemberCount(2); got != "2 участника" {
		t.Fatalf("ru 2 = %q", got)
	}
	if got := ruCat.ConvMemberCount(5); got != "5 участников" {
		t.Fatalf("ru 5 = %q", got)
	}
	if got := ruCat.ConvMemberCount(21); got != "21 участник" {
		t.Fatalf("ru 21 = %q", got)
	}

	// Missing key falls back to English and MUST use English plural rules
	// (21 -> "other", not Russian's "one").
	if got := ruCat.DevicesSeenHours(21); got != "21 hours ago" {
		t.Fatalf("fallback English plural for 21 = %q, want %q", got, "21 hours ago")
	}
	if got := ruCat.DevicesSeenHours(1); got != "1 hour ago" {
		t.Fatalf("fallback English plural for 1 = %q, want %q", got, "1 hour ago")
	}

	// Missing optional category (e.g. French "many" on 1_000_000) falls back to "other".
	frCat := &Catalog{
		locale:   "fr",
		fallback: englishCat,
		entries: map[string]Entry{
			"conv_member_count": {
				One:   "{count} membre",
				Other: "{count} membres",
			},
		},
	}
	if got := frCat.ConvMemberCount(0); got != "0 membre" {
		t.Fatalf("fr 0 = %q", got)
	}
	if got := frCat.ConvMemberCount(1_000_000); got != "1000000 membres" {
		t.Fatalf("fr 1_000_000 = %q", got)
	}
}

func TestAllLocalesValidJSON(t *testing.T) {
	files, err := filepath.Glob("locales/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no locale files found")
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]Entry
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("%s: invalid JSON: %v", f, err)
		}
	}
}
