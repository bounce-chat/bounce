package i18n

import "strings"

// PluralCategory is one of the six CLDR cardinal plural categories.
type PluralCategory string

const (
	PluralZero  PluralCategory = "zero"
	PluralOne   PluralCategory = "one"
	PluralTwo   PluralCategory = "two"
	PluralFew   PluralCategory = "few"
	PluralMany  PluralCategory = "many"
	PluralOther PluralCategory = "other"
)

// PluralCategoryFor returns the CLDR cardinal plural category for integer count
// in the given BCP-47 locale tag.
func PluralCategoryFor(locale string, count int) PluralCategory {
	n := count
	if n < 0 {
		n = -n
	}
	norm := normalizeLocale(locale)
	lang, region, _ := strings.Cut(norm, "-")
	n10 := n % 10
	n100 := n % 100

	switch lang {
	// Languages with no cardinal plural distinction (always "other").
	case "ja", "ko", "zh", "vi", "th", "id", "ms", "my", "km", "lo", "bo", "dz", "jv", "su", "yo":
		return PluralOther

	// French: 0 and 1 are "one"; exact millions are "many" (falling back to "other" if omitted).
	case "fr":
		if n == 0 || n == 1 {
			return PluralOne
		}
		if n != 0 && n%1_000_000 == 0 {
			return PluralMany
		}
		return PluralOther

	// Portuguese: Brazilian/generic treats 0..1 as "one"; European Portuguese (pt-pt) uses 1 only.
	case "pt":
		if region == "pt" {
			if n == 1 {
				return PluralOne
			}
		} else if n == 0 || n == 1 {
			return PluralOne
		}
		if n != 0 && n%1_000_000 == 0 {
			return PluralMany
		}
		return PluralOther

	// Spanish, Italian, Catalan: 1 is "one"; exact millions may use "many" if provided.
	case "es", "it", "ca":
		if n == 1 {
			return PluralOne
		}
		if n != 0 && n%1_000_000 == 0 {
			return PluralMany
		}
		return PluralOther

	// Languages where 0 and 1 use "one".
	case "hi", "bn", "fa", "hy", "am", "gu", "mr", "pa", "zu":
		if n == 0 || n == 1 {
			return PluralOne
		}
		return PluralOther

	// Filipino / Tagalog.
	case "fil", "tl":
		if n == 1 || n == 2 || n == 3 || (n10 != 4 && n10 != 6 && n10 != 9) {
			return PluralOne
		}
		return PluralOther

	// East Slavic: Russian, Ukrainian, Belarusian.
	case "ru", "uk", "be":
		if n10 == 1 && n100 != 11 {
			return PluralOne
		}
		if n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14) {
			return PluralFew
		}
		if n10 == 0 || (n10 >= 5 && n10 <= 9) || (n100 >= 11 && n100 <= 14) {
			return PluralMany
		}
		return PluralOther

	// Polish: only 1 is "one"; 2-4 (excluding 12-14) are "few"; remaining integers are "many".
	case "pl":
		if n == 1 {
			return PluralOne
		}
		if n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14) {
			return PluralFew
		}
		return PluralMany

	// Czech, Slovak: 1 -> one, 2..4 -> few, else other.
	case "cs", "sk":
		if n == 1 {
			return PluralOne
		}
		if n >= 2 && n <= 4 {
			return PluralFew
		}
		return PluralOther

	// Bosnian, Croatian, Serbian.
	case "bs", "hr", "sr":
		if n10 == 1 && n100 != 11 {
			return PluralOne
		}
		if n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14) {
			return PluralFew
		}
		return PluralOther

	// Slovenian.
	case "sl":
		switch n100 {
		case 1:
			return PluralOne
		case 2:
			return PluralTwo
		case 3, 4:
			return PluralFew
		default:
			return PluralOther
		}

	// Arabic (all six CLDR categories).
	case "ar":
		switch {
		case n == 0:
			return PluralZero
		case n == 1:
			return PluralOne
		case n == 2:
			return PluralTwo
		case n100 >= 3 && n100 <= 10:
			return PluralFew
		case n100 >= 11 && n100 <= 99:
			return PluralMany
		default:
			return PluralOther
		}

	// Hebrew.
	case "he", "iw":
		switch n {
		case 1:
			return PluralOne
		case 2:
			return PluralTwo
		default:
			return PluralOther
		}

	// Romanian.
	case "ro", "mo":
		if n == 1 {
			return PluralOne
		}
		if n == 0 || (n100 >= 2 && n100 <= 19) {
			return PluralFew
		}
		return PluralOther

	// Lithuanian.
	case "lt":
		if n10 == 1 && (n100 < 11 || n100 > 19) {
			return PluralOne
		}
		if n10 >= 2 && n10 <= 9 && (n100 < 11 || n100 > 19) {
			return PluralFew
		}
		return PluralOther

	// Latvian.
	case "lv":
		if n10 == 0 || (n100 >= 11 && n100 <= 19) {
			return PluralZero
		}
		if n10 == 1 && n100 != 11 {
			return PluralOne
		}
		return PluralOther

	// Icelandic, Macedonian.
	case "is", "mk":
		if n10 == 1 && n100 != 11 {
			return PluralOne
		}
		return PluralOther

	// Irish.
	case "ga":
		switch {
		case n == 1:
			return PluralOne
		case n == 2:
			return PluralTwo
		case n >= 3 && n <= 6:
			return PluralFew
		case n >= 7 && n <= 10:
			return PluralMany
		default:
			return PluralOther
		}

	// Welsh.
	case "cy":
		switch n {
		case 0:
			return PluralZero
		case 1:
			return PluralOne
		case 2:
			return PluralTwo
		case 3:
			return PluralFew
		case 6:
			return PluralMany
		default:
			return PluralOther
		}

	// Maltese.
	case "mt":
		switch {
		case n == 1:
			return PluralOne
		case n == 2:
			return PluralTwo
		case n == 0 || (n100 >= 3 && n100 <= 10):
			return PluralFew
		case n100 >= 11 && n100 <= 19:
			return PluralMany
		default:
			return PluralOther
		}

	// Default (English, German, Dutch, Nordic, Greek, Turkish, Hungarian, etc.).
	default:
		if n == 1 {
			return PluralOne
		}
		return PluralOther
	}
}
