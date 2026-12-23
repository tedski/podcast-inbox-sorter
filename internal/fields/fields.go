// Package fields implements PRD F9/F10/F11 metadata resolution and fallbacks.
package fields

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tedski/podcast-inbox-sorter/internal/normalize"
	"github.com/tedski/podcast-inbox-sorter/internal/tags"
	"github.com/tedski/podcast-inbox-sorter/internal/template"
)

const unknownShow = "Unknown Podcast"

var (
	fullDateRE = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})`)
	yearRE     = regexp.MustCompile(`^(\d{4})`)
)

// Resolve builds template fields from extracted tags, the source path relative
// to the inbox root, and the file modification time.
func Resolve(t tags.Tags, relSourcePath string, modTime time.Time) template.Fields {
	parent := parentDirName(relSourcePath)
	show := firstNonEmpty(t.Album, t.Artist, parent, unknownShow)

	author := strings.TrimSpace(t.Artist)
	if author == "" || normalize.NFC(author) == normalize.NFC(show) {
		author = ""
	}

	base := filepath.Base(relSourcePath)
	origExt := filepath.Ext(base)
	origStem := strings.TrimSuffix(base, origExt)
	ext := strings.ToLower(strings.TrimPrefix(origExt, "."))

	title := strings.TrimSpace(t.Title)
	if title == "" {
		title = strings.ReplaceAll(origStem, "_", " ")
	}

	date, year := resolveDate(t, modTime)

	return template.Fields{
		Show:         show,
		Author:       author,
		Album:        firstNonEmpty(t.Album, show),
		Date:         date,
		Year:         year,
		Title:        title,
		Track:        template.FormatTrack(t.Track),
		OriginalStem: origStem,
		Ext:          ext,
	}
}

func parentDirName(relPath string) string {
	dir := filepath.Dir(filepath.Clean(relPath))
	if dir == "." || dir == string(filepath.Separator) || dir == "" {
		return ""
	}
	return filepath.Base(dir)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func resolveDate(t tags.Tags, modTime time.Time) (string, string) {
	candidates := []string{
		t.RecordingDate,
		t.ReleaseDate,
	}
	if t.Year > 0 {
		candidates = append(candidates, strconv.Itoa(t.Year))
	}
	for _, c := range candidates {
		if date, year, ok := formatDate(c); ok {
			return date, year
		}
	}
	if !modTime.IsZero() {
		d := modTime.Format("2006-01-02")
		return d, modTime.Format("2006")
	}
	return "", ""
}

func formatDate(raw string) (string, string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", false
	}
	if m := fullDateRE.FindStringSubmatch(raw); m != nil {
		// Validate the month/day (and, if present, the time portion) using
		// time.Parse so nonsense dates fall through to the next source.
		if validFullDate(raw) {
			return m[1] + "-" + m[2] + "-" + m[3], m[1], true
		}
		return "", "", false
	}
	if m := yearRE.FindStringSubmatch(raw); m != nil {
		return m[1], m[1], true
	}
	return "", "", false
}

func validFullDate(raw string) bool {
	layouts := []string{
		"2006-01-02",
		"2006-01-02 15:04",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04",
		"2006-01-02T15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
	}
	for _, layout := range layouts {
		if _, err := time.Parse(layout, raw); err == nil {
			return true
		}
	}
	// Accept a valid YYYY-MM-DD prefix even with an unknown trailing time
	// format (e.g. ID3 "2015-06-16 15:56" / extra fractional seconds).
	if len(raw) >= 10 {
		if _, err := time.Parse("2006-01-02", raw[:10]); err == nil {
			return true
		}
	}
	return false
}
