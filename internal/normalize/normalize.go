// Package normalize implements filesystem-safe normalization for metadata
// values and path components (PRD F8/N3).
package normalize

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// MaxComponentBytes is the maximum size in bytes of a single path component
// on common filesystems (ext4, ZFS, APFS).
const MaxComponentBytes = 255

// NFC normalizes a string to Unicode NFC and trims surrounding whitespace.
func NFC(s string) string {
	return strings.TrimSpace(norm.NFC.String(s))
}

// SanitizeComponent cleans an untrusted metadata value for use as a single
// filesystem path component. It:
//   - normalizes Unicode to NFC
//   - trims and collapses internal whitespace runs to one space
//   - replaces illegal characters (/ \ : * ? " < > |) and control characters
//     with underscores
//   - strips trailing dots and spaces
//   - caps the result at maxRunes characters (and MaxComponentBytes bytes) on
//     a UTF-8 boundary
//
// An empty result means the value has no usable content; callers must apply
// their own fallback.
func SanitizeComponent(s string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 120
	}
	s = NFC(s)
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if unicode.IsControl(r) || isIllegal(r) {
			b.WriteByte('_')
			lastSpace = false
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteRune(' ')
				lastSpace = true
			}
			continue
		}
		lastSpace = false
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	out = strings.TrimRight(out, ". ")
	out = truncateRunes(out, maxRunes)
	out = truncateBytes(out, MaxComponentBytes)
	return strings.TrimRight(out, ". ")
}

func isIllegal(r rune) bool {
	switch r {
	case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
		return true
	default:
		return false
	}
}

// Filename sanitizes a filename stem and extension into a single component,
// preserving the extension while capping the whole component at maxRunes
// characters (and MaxComponentBytes bytes). The extension may be passed with
// or without a leading dot.
func Filename(stem, ext string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 120
	}
	ext = strings.TrimSpace(NFC(ext))
	ext = strings.TrimPrefix(ext, ".")
	ext = SanitizeComponent(ext, maxRunes)
	stem = SanitizeComponent(stem, maxRunes)

	if ext == "" {
		return stem
	}
	// Reserve room for "." + extension in both runes and bytes.
	extRunes := len([]rune(ext))
	stemRunes := maxRunes - extRunes - 1
	if stemRunes < 1 {
		// Extremely long configured extension: still preserve the extension
		// and truncate it to fit, keeping the result non-empty.
		ext = truncateRunes(ext, maxRunes-1)
		extRunes = len([]rune(ext))
		stemRunes = maxRunes - extRunes - 1
	}
	if stemRunes < 0 {
		stemRunes = 0
	}
	stem = truncateRunes(stem, stemRunes)
	extBytes := len(ext)
	// Leave 1 byte for the dot and at least 1 byte for the stem when possible.
	maxStemBytes := MaxComponentBytes - extBytes - 1
	if maxStemBytes < 0 {
		ext = truncateBytes(ext, MaxComponentBytes-1)
		extBytes = len(ext)
		maxStemBytes = MaxComponentBytes - extBytes - 1
	}
	if maxStemBytes < 0 {
		maxStemBytes = 0
	}
	stem = truncateBytes(stem, maxStemBytes)
	stem = strings.TrimRight(stem, ". ")
	if stem == "" {
		return truncateBytes(ext, MaxComponentBytes)
	}
	return stem + "." + ext
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes])
}

func truncateBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	// Walk back to a valid UTF-8 boundary without splitting a multi-byte rune.
	cut := maxBytes
	for cut > 0 && !utf8StartAt(s, cut) {
		cut--
	}
	return s[:cut]
}

func utf8StartAt(s string, i int) bool {
	if i <= 0 || i >= len(s) {
		return true
	}
	return s[i]&0xC0 != 0x80
}
