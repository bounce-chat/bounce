package i18n

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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
	androidPath := filepath.Join("..", "android", "app", "src", "main", "res", "values", "strings.xml")
	beforeAndroid, err := os.ReadFile(androidPath)
	if err != nil {
		t.Fatalf("read Android strings.xml: %v", err)
	}

	cmd := exec.Command("go", "run", "gen.go")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go run gen.go failed: %v\n%s", err, out)
	}

	afterGo, err := os.ReadFile("catalog_gen.go")
	if err != nil {
		t.Fatalf("re-read catalog_gen.go: %v", err)
	}
	afterAndroid, err := os.ReadFile(androidPath)
	if err != nil {
		t.Fatalf("re-read Android strings.xml: %v", err)
	}

	if !bytes.Equal(beforeGo, afterGo) {
		t.Fatal("ui/i18n/catalog_gen.go is out of date; run `go generate ./ui/i18n`")
	}
	if !bytes.Equal(beforeAndroid, afterAndroid) {
		t.Fatal("ui/android/app/src/main/res/values/strings.xml is out of date; run `go generate ./ui/i18n`")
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
