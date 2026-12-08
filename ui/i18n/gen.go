//go:build ignore

// gen.go generates Go type-safe accessors (catalog_gen.go) and Android string
// resources (../android/app/src/main/res/values*/strings.xml) from the locale
// JSON files in ./locales/.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type argSpec struct {
	Name string
	Type string // "string" or "int"
}

type rawEntry struct {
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

type pluralItem struct {
	Quantity string
	Text     string
}

func (r rawEntry) pluralItems() []pluralItem {
	candidates := []pluralItem{
		{"zero", r.Zero},
		{"one", r.One},
		{"two", r.Two},
		{"few", r.Few},
		{"many", r.Many},
		{"other", r.Other},
	}
	var out []pluralItem
	for _, c := range candidates {
		if c.Text != "" {
			out = append(out, c)
		}
	}
	return out
}

func (r rawEntry) pluralValue(qty string) string {
	switch qty {
	case "zero":
		return r.Zero
	case "one":
		return r.One
	case "two":
		return r.Two
	case "few":
		return r.Few
	case "many":
		return r.Many
	case "other":
		return r.Other
	default:
		return ""
	}
}

type orderedEntry struct {
	Key   string
	Entry rawEntry
	Args  []argSpec
}

type localeMeta struct {
	Tag     string
	Flag    string
	Name    string
	Entries []orderedEntry
}

var (
	keyPattern         = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	placeholderPattern = regexp.MustCompile(`\{([a-zA-Z][a-zA-Z0-9_]*)\}`)
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "i18n gen: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	enEntries, err := readLocaleFile("locales/en.json")
	if err != nil {
		return err
	}
	if err := validateBase(enEntries); err != nil {
		return err
	}

	localeFiles, err := filepath.Glob("locales/*.json")
	if err != nil {
		return err
	}
	sort.Strings(localeFiles)

	baseMap := make(map[string]orderedEntry, len(enEntries))
	for _, e := range enEntries {
		baseMap[e.Key] = e
	}

	var locales []localeMeta
	for _, path := range localeFiles {
		tag := strings.TrimSuffix(filepath.Base(path), ".json")
		entries := enEntries
		if tag != "en" {
			entries, err = readLocaleFile(path)
			if err != nil {
				return err
			}
			if err := validateTranslation(tag, entries, baseMap); err != nil {
				return err
			}
		}
		flag, name, err := extractLocaleMeta(tag, entries)
		if err != nil {
			return err
		}
		locales = append(locales, localeMeta{
			Tag:     tag,
			Flag:    flag,
			Name:    name,
			Entries: entries,
		})
	}

	// Keep English first as the default; sort remaining locales by tag.
	sort.Slice(locales, func(i, j int) bool {
		if locales[i].Tag == "en" {
			return true
		}
		if locales[j].Tag == "en" {
			return false
		}
		return locales[i].Tag < locales[j].Tag
	})

	goSrc, err := generateGo(enEntries, locales)
	if err != nil {
		return err
	}
	if err := os.WriteFile("catalog_gen.go", goSrc, 0644); err != nil {
		return err
	}

	for _, loc := range locales {
		var available []localeMeta
		if loc.Tag == "en" {
			available = locales
		}
		androidXML, err := generateAndroidXML(loc.Tag, loc.Entries, baseMap, available)
		if err != nil {
			return err
		}
		valuesDir := androidValuesDir(loc.Tag)
		outPath := filepath.Join("..", "android", "app", "src", "main", "res", valuesDir, "strings.xml")
		if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(outPath, androidXML, 0644); err != nil {
			return err
		}
	}
	return nil
}

func extractLocaleMeta(tag string, entries []orderedEntry) (string, string, error) {
	var flag, name string
	for _, e := range entries {
		switch e.Key {
		case "locale_flag":
			flag = strings.TrimSpace(e.Entry.Text)
		case "locale_name":
			name = strings.TrimSpace(e.Entry.Text)
		}
	}
	if flag == "" {
		return "", "", fmt.Errorf("locales/%s.json: missing required locale_flag entry", tag)
	}
	if name == "" {
		return "", "", fmt.Errorf("locales/%s.json: missing required locale_name entry", tag)
	}
	return flag, name, nil
}

func androidValuesDir(tag string) string {
	if tag == "en" {
		return "values"
	}
	lang, region, hasRegion := strings.Cut(tag, "-")
	// Android's resource table uses legacy ISO-639 codes for Hebrew, Indonesian,
	// and Yiddish so lookups work on both pre-Android 15 and Android 15+ devices.
	switch lang {
	case "he":
		lang = "iw"
	case "id":
		lang = "in"
	case "yi":
		lang = "ji"
	}
	if hasRegion {
		return "values-" + lang + "-r" + strings.ToUpper(region)
	}
	return "values-" + lang
}

func readLocaleFile(path string) ([]orderedEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseOrderedLocale(path, data)
}

func parseOrderedLocale(name string, data []byte) ([]orderedEntry, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, fmt.Errorf("%s: expected top-level JSON object", name)
	}

	var entries []orderedEntry
	seen := make(map[string]bool)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("%s: expected string key", name)
		}
		if seen[key] {
			return nil, fmt.Errorf("%s: duplicate key %q", name, key)
		}
		seen[key] = true

		var re rawEntry
		if err := dec.Decode(&re); err != nil {
			return nil, fmt.Errorf("%s[%s]: %w", name, key, err)
		}
		args, err := parseArgs(name, key, re.Args)
		if err != nil {
			return nil, err
		}
		entries = append(entries, orderedEntry{Key: key, Entry: re, Args: args})
	}
	if _, err := dec.Token(); err != nil && err != io.EOF {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return entries, nil
}

func parseArgs(file, key string, raw []string) ([]argSpec, error) {
	var specs []argSpec
	seen := make(map[string]bool)
	for _, item := range raw {
		name, typ, ok := strings.Cut(item, ":")
		if !ok || name == "" || (typ != "string" && typ != "int") {
			return nil, fmt.Errorf("%s[%s]: invalid arg spec %q (expected name:string or name:int)", file, key, item)
		}
		if seen[name] {
			return nil, fmt.Errorf("%s[%s]: duplicate arg %q", file, key, name)
		}
		seen[name] = true
		specs = append(specs, argSpec{Name: name, Type: typ})
	}
	return specs, nil
}

func (e orderedEntry) isPlural() bool {
	return len(e.Entry.pluralItems()) > 0
}

// requiredPluralCategories returns the CLDR cardinal plural forms that every
// plural entry in the given locale must define. "other" is always included as
// the catch-all fallback required by CLDR and Android <plurals>.
func requiredPluralCategories(tag string) []string {
	lang, _, _ := strings.Cut(strings.ToLower(strings.ReplaceAll(tag, "_", "-")), "-")
	switch lang {
	case "ja", "ko", "zh", "vi", "th", "id", "ms", "my", "km", "lo", "bo", "dz", "jv", "su", "yo":
		return []string{"other"}
	case "ru", "uk", "be", "pl":
		return []string{"one", "few", "many", "other"}
	case "cs", "sk", "bs", "hr", "sr", "ro", "mo", "lt":
		return []string{"one", "few", "other"}
	case "sl":
		return []string{"one", "two", "few", "other"}
	case "ar", "cy":
		return []string{"zero", "one", "two", "few", "many", "other"}
	case "he", "iw":
		return []string{"one", "two", "other"}
	case "lv":
		return []string{"zero", "one", "other"}
	case "ga", "mt":
		return []string{"one", "two", "few", "many", "other"}
	default:
		return []string{"one", "other"}
	}
}

func validateBase(entries []orderedEntry) error {
	for _, e := range entries {
		if !keyPattern.MatchString(e.Key) {
			return fmt.Errorf("en.json[%s]: key must match %s", e.Key, keyPattern)
		}
		isPlural := e.isPlural()
		if isPlural {
			if e.Entry.Text != "" {
				return fmt.Errorf("en.json[%s]: plural entry must not also set text", e.Key)
			}
			for _, req := range requiredPluralCategories("en") {
				if e.Entry.pluralValue(req) == "" {
					return fmt.Errorf("en.json[%s]: plural entry missing required %q form", e.Key, req)
				}
			}
			if len(e.Args) == 0 || e.Args[0].Type != "int" {
				return fmt.Errorf("en.json[%s]: plural entry must have an int first arg", e.Key)
			}
			var texts []string
			for _, item := range e.Entry.pluralItems() {
				texts = append(texts, item.Text)
			}
			if err := checkPlaceholders("en.json", e.Key, texts, e.Args, false); err != nil {
				return err
			}
		} else {
			if e.Entry.Text == "" {
				return fmt.Errorf("en.json[%s]: entry must define text", e.Key)
			}
			if err := checkPlaceholders("en.json", e.Key, []string{e.Entry.Text}, e.Args, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateTranslation(tag string, entries []orderedEntry, base map[string]orderedEntry) error {
	file := "locales/" + tag + ".json"
	reqPlurals := requiredPluralCategories(tag)
	for _, e := range entries {
		b, ok := base[e.Key]
		if !ok {
			return fmt.Errorf("%s[%s]: unknown key not present in en.json", file, e.Key)
		}
		if e.isPlural() != b.isPlural() {
			return fmt.Errorf("%s[%s]: plural mismatch with en.json", file, e.Key)
		}
		var texts []string
		if b.isPlural() {
			if e.Entry.Text != "" {
				return fmt.Errorf("%s[%s]: plural entry must not also set text", file, e.Key)
			}
			for _, req := range reqPlurals {
				if e.Entry.pluralValue(req) == "" {
					return fmt.Errorf("%s[%s]: plural entry missing required %q form for locale %q", file, e.Key, req, tag)
				}
			}
			for _, item := range e.Entry.pluralItems() {
				texts = append(texts, item.Text)
			}
		} else {
			if e.Entry.Text == "" {
				return fmt.Errorf("%s[%s]: entry must define text", file, e.Key)
			}
			texts = []string{e.Entry.Text}
		}
		if err := checkPlaceholders(file, e.Key, texts, b.Args, false); err != nil {
			return err
		}
	}
	return nil
}

func checkPlaceholders(file, key string, texts []string, args []argSpec, requireAllUsed bool) error {
	declared := make(map[string]bool, len(args))
	for _, a := range args {
		declared[a.Name] = true
	}
	used := make(map[string]bool, len(args))
	for _, t := range texts {
		for _, m := range placeholderPattern.FindAllStringSubmatch(t, -1) {
			name := m[1]
			if !declared[name] {
				return fmt.Errorf("%s[%s]: undeclared placeholder {%s}", file, key, name)
			}
			used[name] = true
		}
	}
	if requireAllUsed {
		for _, a := range args {
			if !used[a.Name] {
				return fmt.Errorf("%s[%s]: declared arg %q is never used", file, key, a.Name)
			}
		}
	}
	return nil
}

func toPascalCase(key string) string {
	var b strings.Builder
	for _, part := range strings.Split(key, "_") {
		if part == "" {
			continue
		}
		b.WriteString(strings.ToUpper(part[:1]))
		b.WriteString(part[1:])
	}
	return b.String()
}

func generateGo(entries []orderedEntry, locales []localeMeta) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("// Code generated by go generate ./ui/i18n. DO NOT EDIT.\n\n")
	buf.WriteString("package i18n\n\n")

	buf.WriteString("// AvailableLocales lists every bundled translation, with English first as the default.\n")
	buf.WriteString("var AvailableLocales = []LocaleInfo{\n")
	for _, loc := range locales {
		fmt.Fprintf(&buf, "\t{Tag: %q, Flag: %q, Name: %q},\n", loc.Tag, loc.Flag, loc.Name)
	}
	buf.WriteString("}\n\n")

	for _, e := range entries {
		fnName := toPascalCase(e.Key)
		var params, callArgs, pairs []string
		for _, a := range e.Args {
			params = append(params, a.Name+" "+a.Type)
			callArgs = append(callArgs, a.Name)
			valExpr := a.Name
			if a.Type == "int" {
				valExpr = "formatInt(" + a.Name + ")"
			}
			pairs = append(pairs, fmt.Sprintf("%q, %s", "{"+a.Name+"}", valExpr))
		}
		paramSig := strings.Join(params, ", ")
		callSig := strings.Join(callArgs, ", ")
		pairSig := strings.Join(pairs, ", ")

		if e.Entry.Comment != "" {
			fmt.Fprintf(&buf, "// %s: %s\n", fnName, e.Entry.Comment)
		}
		if e.isPlural() {
			countArg := e.Args[0].Name
			if pairSig != "" {
				fmt.Fprintf(&buf, "func (c *Catalog) %s(%s) string { return c.plural(%q, %s, %s) }\n", fnName, paramSig, e.Key, countArg, pairSig)
			} else {
				fmt.Fprintf(&buf, "func (c *Catalog) %s(%s) string { return c.plural(%q, %s) }\n", fnName, paramSig, e.Key, countArg)
			}
		} else {
			if pairSig != "" {
				fmt.Fprintf(&buf, "func (c *Catalog) %s(%s) string { return c.text(%q, %s) }\n", fnName, paramSig, e.Key, pairSig)
			} else {
				fmt.Fprintf(&buf, "func (c *Catalog) %s(%s) string { return c.text(%q) }\n", fnName, paramSig, e.Key)
			}
		}
		fmt.Fprintf(&buf, "func %s(%s) string { return Default().%s(%s) }\n\n", fnName, paramSig, fnName, callSig)
	}

	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("gofmt catalog_gen.go: %w\n%s", err, buf.String())
	}
	return formatted, nil
}

func generateAndroidXML(tag string, entries []orderedEntry, base map[string]orderedEntry, available []localeMeta) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n")
	fmt.Fprintf(&buf, "<!-- Generated from ui/i18n/locales/%s.json by `go generate ./ui/i18n`. DO NOT EDIT. -->\n", tag)
	buf.WriteString("<resources>\n")

	if len(available) > 0 {
		buf.WriteString("    <!-- Bundled locale tags in display order (English default first). -->\n")
		buf.WriteString("    <string-array name=\"available_locale_tags\">\n")
		for _, loc := range available {
			fmt.Fprintf(&buf, "        <item>%s</item>\n", androidFormat(loc.Tag, nil))
		}
		buf.WriteString("    </string-array>\n")
		buf.WriteString("    <!-- Bundled locale display labels (flag emoji + native language name). -->\n")
		buf.WriteString("    <string-array name=\"available_locale_labels\">\n")
		for _, loc := range available {
			fmt.Fprintf(&buf, "        <item>%s</item>\n", androidFormat(loc.Flag+" "+loc.Name, nil))
		}
		buf.WriteString("    </string-array>\n")
	}

	for _, e := range entries {
		args := e.Args
		if b, ok := base[e.Key]; ok {
			args = b.Args
		}
		if e.Entry.Comment != "" {
			safeComment := strings.ReplaceAll(e.Entry.Comment, "--", "—")
			fmt.Fprintf(&buf, "    <!-- %s -->\n", safeComment)
		}
		if e.isPlural() {
			fmt.Fprintf(&buf, "    <plurals name=%q>\n", e.Key)
			for _, item := range e.Entry.pluralItems() {
				fmt.Fprintf(&buf, "        <item quantity=%q>%s</item>\n", item.Quantity, androidFormat(item.Text, args))
			}
			buf.WriteString("    </plurals>\n")
		} else {
			fmt.Fprintf(&buf, "    <string name=%q>%s</string>\n", e.Key, androidFormat(e.Entry.Text, args))
		}
	}

	buf.WriteString("</resources>\n")
	return buf.Bytes(), nil
}

func androidFormat(text string, args []argSpec) string {
	// Escape XML special characters and Android resource characters first.
	var b strings.Builder
	hasArgs := len(args) > 0
	for _, r := range text {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '%':
			if hasArgs {
				b.WriteString("%%")
			} else {
				b.WriteRune('%')
			}
		default:
			b.WriteRune(r)
		}
	}
	escaped := b.String()

	// Substitute named placeholders {name} with Android positional specifiers.
	if hasArgs {
		pairs := make([]string, 0, len(args)*2)
		for i, a := range args {
			spec := "s"
			if a.Type == "int" {
				spec = "d"
			}
			pairs = append(pairs, "{"+a.Name+"}", fmt.Sprintf("%%%d$%s", i+1, spec))
		}
		escaped = strings.NewReplacer(pairs...).Replace(escaped)
	}

	// Preserve leading/trailing whitespace or resource-reference prefixes.
	if len(text) > 0 {
		first := text[0]
		last := text[len(text)-1]
		if first == ' ' || last == ' ' || first == '\t' || last == '\t' || first == '@' || first == '?' {
			escaped = `"` + escaped + `"`
		}
	}
	return escaped
}
