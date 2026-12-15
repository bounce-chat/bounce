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

	csSrc, err := generateCSharp(enEntries, locales)
	if err != nil {
		return err
	}
	csOutPath := filepath.Join("..", "windows", "Bounce", "I18n", "Strings.g.cs")
	if err := os.MkdirAll(filepath.Dir(csOutPath), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(csOutPath, csSrc, 0644); err != nil {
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

func csQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\x00':
			b.WriteString(`\0`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func csIdent(name string) string {
	switch name {
	case "abstract", "as", "base", "bool", "break", "byte", "case", "catch", "char", "checked",
		"class", "const", "continue", "decimal", "default", "delegate", "do", "double", "else",
		"enum", "event", "explicit", "extern", "false", "finally", "fixed", "float", "for",
		"foreach", "goto", "if", "implicit", "in", "int", "interface", "internal", "is", "lock",
		"long", "namespace", "new", "null", "object", "operator", "out", "override", "params",
		"private", "protected", "public", "readonly", "ref", "return", "sbyte", "sealed", "short",
		"sizeof", "stackalloc", "static", "string", "struct", "switch", "this", "throw", "true",
		"try", "typeof", "uint", "ulong", "unchecked", "unsafe", "ushort", "using", "virtual",
		"void", "volatile", "while":
		return "@" + name
	default:
		return name
	}
}

func csPluralEnum(qty string) string {
	switch qty {
	case "zero":
		return "PluralCategory.Zero"
	case "one":
		return "PluralCategory.One"
	case "two":
		return "PluralCategory.Two"
	case "few":
		return "PluralCategory.Few"
	case "many":
		return "PluralCategory.Many"
	default:
		return "PluralCategory.Other"
	}
}

func generateCSharp(entries []orderedEntry, locales []localeMeta) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("// <auto-generated>\n")
	buf.WriteString("// Code generated by `go generate ./ui/i18n`. DO NOT EDIT.\n")
	buf.WriteString("// </auto-generated>\n")
	buf.WriteString("#nullable enable\n\n")
	buf.WriteString("using System;\n")
	buf.WriteString("using System.Collections.Generic;\n")
	buf.WriteString("using System.Globalization;\n")
	buf.WriteString("using System.Text;\n\n")
	buf.WriteString("namespace Bounce.I18n;\n\n")
	buf.WriteString("public sealed record LocaleInfo(string Tag, string Flag, string Name)\n")
	buf.WriteString("{\n")
	buf.WriteString("    public string Label => $\"{Flag} {Name}\";\n")
	buf.WriteString("}\n\n")
	buf.WriteString("public enum PluralCategory\n")
	buf.WriteString("{\n")
	buf.WriteString("    Zero,\n    One,\n    Two,\n    Few,\n    Many,\n    Other,\n")
	buf.WriteString("}\n\n")
	buf.WriteString("public static class Strings\n")
	buf.WriteString("{\n")
	buf.WriteString("    private sealed record CatalogData(\n")
	buf.WriteString("        IReadOnlyDictionary<string, string> Texts,\n")
	buf.WriteString("        IReadOnlyDictionary<string, IReadOnlyDictionary<PluralCategory, string>> Plurals);\n\n")
	buf.WriteString("    private static readonly object Sync = new();\n")
	buf.WriteString("    private static readonly Dictionary<string, CatalogData> Cache = new(StringComparer.Ordinal);\n")
	buf.WriteString("    private static string _currentLocale = \"en\";\n")
	buf.WriteString("    private static CatalogData? _english;\n")
	buf.WriteString("    private static CatalogData? _current;\n\n")
	buf.WriteString("    public static event Action? LocaleChanged;\n\n")

	buf.WriteString("    public static IReadOnlyList<LocaleInfo> AvailableLocales { get; } =\n    [\n")
	for _, loc := range locales {
		fmt.Fprintf(&buf, "        new LocaleInfo(%s, %s, %s),\n", csQuote(loc.Tag), csQuote(loc.Flag), csQuote(loc.Name))
	}
	buf.WriteString("    ];\n\n")

	buf.WriteString("    public static string CurrentLocale\n")
	buf.WriteString("    {\n")
	buf.WriteString("        get { lock (Sync) { return _currentLocale; } }\n")
	buf.WriteString("    }\n\n")

	buf.WriteString("    public static string NormalizeLocale(string? tag)\n")
	buf.WriteString("    {\n")
	buf.WriteString("        if (string.IsNullOrWhiteSpace(tag)) return \"en\";\n")
	buf.WriteString("        return tag.Trim().Replace('_', '-').ToLowerInvariant();\n")
	buf.WriteString("    }\n\n")

	buf.WriteString("    public static bool IsRtl(string? locale = null)\n")
	buf.WriteString("    {\n")
	buf.WriteString("        string norm = NormalizeLocale(locale ?? CurrentLocale);\n")
	buf.WriteString("        int dash = norm.IndexOf('-');\n")
	buf.WriteString("        string lang = dash >= 0 ? norm[..dash] : norm;\n")
	buf.WriteString("        return lang is \"ar\" or \"fa\" or \"he\" or \"iw\";\n")
	buf.WriteString("    }\n\n")

	buf.WriteString("    public static bool SetLocale(string? tag)\n")
	buf.WriteString("    {\n")
	buf.WriteString("        string norm = NormalizeLocale(tag);\n")
	buf.WriteString("        bool found;\n")
	buf.WriteString("        Action? handler;\n")
	buf.WriteString("        lock (Sync)\n")
	buf.WriteString("        {\n")
	buf.WriteString("            CatalogData? data = LoadLocaleLocked(norm);\n")
	buf.WriteString("            if (data is null)\n")
	buf.WriteString("            {\n")
	buf.WriteString("                int dash = norm.IndexOf('-');\n")
	buf.WriteString("                if (dash > 0)\n")
	buf.WriteString("                {\n")
	buf.WriteString("                    string baseLang = norm[..dash];\n")
	buf.WriteString("                    data = LoadLocaleLocked(baseLang);\n")
	buf.WriteString("                    if (data is not null) norm = baseLang;\n")
	buf.WriteString("                }\n")
	buf.WriteString("            }\n")
	buf.WriteString("            found = data is not null;\n")
	buf.WriteString("            if (!found)\n")
	buf.WriteString("            {\n")
	buf.WriteString("                norm = \"en\";\n")
	buf.WriteString("                data = GetEnglishLocked();\n")
	buf.WriteString("            }\n")
	buf.WriteString("            bool changed = !string.Equals(_currentLocale, norm, StringComparison.Ordinal);\n")
	buf.WriteString("            _currentLocale = norm;\n")
	buf.WriteString("            _current = data;\n")
	buf.WriteString("            handler = changed ? LocaleChanged : null;\n")
	buf.WriteString("        }\n")
	buf.WriteString("        handler?.Invoke();\n")
	buf.WriteString("        return found;\n")
	buf.WriteString("    }\n\n")

	// Emit exact CLDR PluralCategoryFor matching ui/i18n/plural.go
	buf.WriteString(`    public static PluralCategory PluralCategoryFor(string locale, int count)
    {
        long n = Math.Abs((long)count);
        string norm = NormalizeLocale(locale);
        int dash = norm.IndexOf('-');
        string lang = dash >= 0 ? norm[..dash] : norm;
        string region = dash >= 0 ? norm[(dash + 1)..] : string.Empty;
        long n10 = n % 10;
        long n100 = n % 100;

        switch (lang)
        {
            case "ja": case "ko": case "zh": case "vi": case "th": case "id":
            case "ms": case "my": case "km": case "lo": case "bo": case "dz":
            case "jv": case "su": case "yo":
                return PluralCategory.Other;
            case "fr":
                if (n is 0 or 1) return PluralCategory.One;
                if (n != 0 && n % 1_000_000 == 0) return PluralCategory.Many;
                return PluralCategory.Other;
            case "pt":
                if (region == "pt") { if (n == 1) return PluralCategory.One; }
                else if (n is 0 or 1) return PluralCategory.One;
                if (n != 0 && n % 1_000_000 == 0) return PluralCategory.Many;
                return PluralCategory.Other;
            case "es": case "it": case "ca":
                if (n == 1) return PluralCategory.One;
                if (n != 0 && n % 1_000_000 == 0) return PluralCategory.Many;
                return PluralCategory.Other;
            case "hi": case "bn": case "fa": case "hy": case "am": case "gu":
            case "mr": case "pa": case "zu":
                return n is 0 or 1 ? PluralCategory.One : PluralCategory.Other;
            case "fil": case "tl":
                return (n is 1 or 2 or 3 || (n10 != 4 && n10 != 6 && n10 != 9)) ? PluralCategory.One : PluralCategory.Other;
            case "ru": case "uk": case "be":
                if (n10 == 1 && n100 != 11) return PluralCategory.One;
                if (n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14)) return PluralCategory.Few;
                if (n10 == 0 || (n10 >= 5 && n10 <= 9) || (n100 >= 11 && n100 <= 14)) return PluralCategory.Many;
                return PluralCategory.Other;
            case "pl":
                if (n == 1) return PluralCategory.One;
                if (n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14)) return PluralCategory.Few;
                return PluralCategory.Many;
            case "cs": case "sk":
                if (n == 1) return PluralCategory.One;
                if (n >= 2 && n <= 4) return PluralCategory.Few;
                return PluralCategory.Other;
            case "bs": case "hr": case "sr":
                if (n10 == 1 && n100 != 11) return PluralCategory.One;
                if (n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14)) return PluralCategory.Few;
                return PluralCategory.Other;
            case "sl":
                return n100 switch
                {
                    1 => PluralCategory.One,
                    2 => PluralCategory.Two,
                    3 or 4 => PluralCategory.Few,
                    _ => PluralCategory.Other,
                };
            case "ar":
                if (n == 0) return PluralCategory.Zero;
                if (n == 1) return PluralCategory.One;
                if (n == 2) return PluralCategory.Two;
                if (n100 >= 3 && n100 <= 10) return PluralCategory.Few;
                if (n100 >= 11 && n100 <= 99) return PluralCategory.Many;
                return PluralCategory.Other;
            case "he": case "iw":
                return n switch
                {
                    1 => PluralCategory.One,
                    2 => PluralCategory.Two,
                    _ => PluralCategory.Other,
                };
            case "ro": case "mo":
                if (n == 1) return PluralCategory.One;
                if (n == 0 || (n100 >= 2 && n100 <= 19)) return PluralCategory.Few;
                return PluralCategory.Other;
            case "lt":
                if (n10 == 1 && (n100 < 11 || n100 > 19)) return PluralCategory.One;
                if (n10 >= 2 && n10 <= 9 && (n100 < 11 || n100 > 19)) return PluralCategory.Few;
                return PluralCategory.Other;
            case "lv":
                if (n10 == 0 || (n100 >= 11 && n100 <= 19)) return PluralCategory.Zero;
                if (n10 == 1 && n100 != 11) return PluralCategory.One;
                return PluralCategory.Other;
            case "is": case "mk":
                return (n10 == 1 && n100 != 11) ? PluralCategory.One : PluralCategory.Other;
            case "ga":
                if (n == 1) return PluralCategory.One;
                if (n == 2) return PluralCategory.Two;
                if (n >= 3 && n <= 6) return PluralCategory.Few;
                if (n >= 7 && n <= 10) return PluralCategory.Many;
                return PluralCategory.Other;
            case "cy":
                return n switch
                {
                    0 => PluralCategory.Zero,
                    1 => PluralCategory.One,
                    2 => PluralCategory.Two,
                    3 => PluralCategory.Few,
                    6 => PluralCategory.Many,
                    _ => PluralCategory.Other,
                };
            case "mt":
                if (n == 1) return PluralCategory.One;
                if (n == 2) return PluralCategory.Two;
                if (n == 0 || (n100 >= 3 && n100 <= 10)) return PluralCategory.Few;
                if (n100 >= 11 && n100 <= 19) return PluralCategory.Many;
                return PluralCategory.Other;
            default:
                return n == 1 ? PluralCategory.One : PluralCategory.Other;
        }
    }

    private static string Text(string key)
    {
        CatalogData current;
        CatalogData english;
        lock (Sync)
        {
            english = GetEnglishLocked();
            current = _current ?? english;
        }
        if (current.Texts.TryGetValue(key, out string? v)) return v;
        if (english.Texts.TryGetValue(key, out string? fb)) return fb;
        return key;
    }

    private static string Text(string key, ReadOnlySpan<(string Placeholder, string Value)> pairs)
    {
        return Substitute(Text(key), pairs);
    }

    private static string Plural(string key, int count, ReadOnlySpan<(string Placeholder, string Value)> pairs)
    {
        CatalogData current;
        CatalogData english;
        string locale;
        lock (Sync)
        {
            english = GetEnglishLocked();
            current = _current ?? english;
            locale = _currentLocale;
        }
        PluralCategory cat = PluralCategoryFor(locale, count);
        string? template = ResolvePlural(current, key, cat) ?? ResolvePlural(english, key, PluralCategoryFor("en", count));
        return Substitute(template ?? key, pairs);
    }

    private static string? ResolvePlural(CatalogData catData, string key, PluralCategory cat)
    {
        if (!catData.Plurals.TryGetValue(key, out IReadOnlyDictionary<PluralCategory, string>? forms))
        {
            return null;
        }
        if (forms.TryGetValue(cat, out string? exact)) return exact;
        if (forms.TryGetValue(PluralCategory.Other, out string? other)) return other;
        return null;
    }

    private static string Substitute(string template, ReadOnlySpan<(string Placeholder, string Value)> pairs)
    {
        if (pairs.Length == 0 || template.IndexOf('{') < 0) return template;
        var sb = new StringBuilder(template.Length + 16);
        int i = 0;
        while (i < template.Length)
        {
            int open = template.IndexOf('{', i);
            if (open < 0)
            {
                sb.Append(template, i, template.Length - i);
                break;
            }
            sb.Append(template, i, open - i);
            int close = template.IndexOf('}', open + 1);
            if (close < 0)
            {
                sb.Append(template, open, template.Length - open);
                break;
            }
            ReadOnlySpan<char> token = template.AsSpan(open, close - open + 1);
            bool matched = false;
            for (int p = 0; p < pairs.Length; p++)
            {
                if (token.Equals(pairs[p].Placeholder.AsSpan(), StringComparison.Ordinal))
                {
                    sb.Append(pairs[p].Value);
                    matched = true;
                    break;
                }
            }
            if (!matched)
            {
                sb.Append(token);
            }
            i = close + 1;
        }
        return sb.ToString();
    }

    private static CatalogData GetEnglishLocked()
    {
        return _english ??= LoadLocaleLocked("en")!;
    }

    private static CatalogData? LoadLocaleLocked(string norm)
    {
        if (Cache.TryGetValue(norm, out CatalogData? cached)) return cached;
        CatalogData? built = BuildLocale(norm);
        if (built is not null) Cache[norm] = built;
        return built;
    }
`)

	// Emit strongly-typed accessors
	for _, e := range entries {
		fnName := toPascalCase(e.Key)
		var params, pairs []string
		for _, a := range e.Args {
			pName := csIdent(a.Name)
			pType := "string"
			valExpr := pName
			if a.Type == "int" {
				pType = "int"
				valExpr = pName + ".ToString(CultureInfo.InvariantCulture)"
			}
			params = append(params, pType+" "+pName)
			pairs = append(pairs, fmt.Sprintf("(%s, %s)", csQuote("{"+a.Name+"}"), valExpr))
		}
		paramSig := strings.Join(params, ", ")
		if e.isPlural() {
			countArg := csIdent(e.Args[0].Name)
			fmt.Fprintf(&buf, "    public static string %s(%s) => Plural(%s, %s, [%s]);\n",
				fnName, paramSig, csQuote(e.Key), countArg, strings.Join(pairs, ", "))
		} else if len(pairs) > 0 {
			fmt.Fprintf(&buf, "    public static string %s(%s) => Text(%s, [%s]);\n",
				fnName, paramSig, csQuote(e.Key), strings.Join(pairs, ", "))
		} else {
			fmt.Fprintf(&buf, "    public static string %s() => Text(%s);\n", fnName, csQuote(e.Key))
		}
	}

	buf.WriteString("\n    private static CatalogData? BuildLocale(string norm) => norm switch\n    {\n")
	for _, loc := range locales {
		fnTag := "Build_" + strings.ReplaceAll(strings.ToLower(loc.Tag), "-", "_")
		fmt.Fprintf(&buf, "        %s => %s(),\n", csQuote(strings.ToLower(loc.Tag)), fnTag)
	}
	buf.WriteString("        _ => null,\n    };\n")

	for _, loc := range locales {
		fnTag := "Build_" + strings.ReplaceAll(strings.ToLower(loc.Tag), "-", "_")
		fmt.Fprintf(&buf, "\n    private static CatalogData %s() => new(\n", fnTag)
		buf.WriteString("        new Dictionary<string, string>(StringComparer.Ordinal)\n        {\n")
		for _, e := range loc.Entries {
			if !e.isPlural() {
				fmt.Fprintf(&buf, "            [%s] = %s,\n", csQuote(e.Key), csQuote(e.Entry.Text))
			}
		}
		buf.WriteString("        },\n")
		buf.WriteString("        new Dictionary<string, IReadOnlyDictionary<PluralCategory, string>>(StringComparer.Ordinal)\n        {\n")
		for _, e := range loc.Entries {
			if e.isPlural() {
				fmt.Fprintf(&buf, "            [%s] = new Dictionary<PluralCategory, string> { ", csQuote(e.Key))
				items := e.Entry.pluralItems()
				for idx, it := range items {
					if idx > 0 {
						buf.WriteString(", ")
					}
					fmt.Fprintf(&buf, "[%s] = %s", csPluralEnum(it.Quantity), csQuote(it.Text))
				}
				buf.WriteString(" },\n")
			}
		}
		buf.WriteString("        });\n")
	}

	buf.WriteString("}\n")
	return buf.Bytes(), nil
}
