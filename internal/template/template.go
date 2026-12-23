// Package template implements the configurable destination path template
// (PRD F12) with strict token validation, sanitization, and path safety.
package template

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/tedski/podcast-inbox-sorter/internal/normalize"
)

// Fields are the metadata values available to a template.
type Fields struct {
	Show         string
	Author       string
	Album        string
	Date         string
	Year         string
	Title        string
	Track        string // preformatted, e.g. "02 " or ""
	OriginalStem string
	Ext          string // without leading dot
}

// FormatTrack renders a track number as a two-digit zero-padded prefix with a
// trailing space (for example "02 "), or "" when the track is absent/invalid.
func FormatTrack(track int) string {
	if track <= 0 {
		return ""
	}
	return fmt.Sprintf("%02d ", track)
}

var knownTokens = map[string]bool{
	"show":          true,
	"author":        true,
	"album":         true,
	"date":          true,
	"year":          true,
	"title":         true,
	"track":         true,
	"original_stem": true,
	"ext":           true,
}

type part struct {
	literal string
	token   string // empty when literal-only
}

type component struct {
	parts []part
}

// Template is a parsed DEST_TEMPLATE.
type Template struct {
	raw      string
	comps    []component
	maxRunes int
}

// Parse validates a template string. Unknown tokens, malformed braces, empty
// components, absolute paths, and ".." traversal are rejected.
func Parse(raw string, maxComponent int) (*Template, error) {
	if maxComponent <= 0 {
		maxComponent = 120
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("destination template is empty")
	}
	if strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return nil, errors.New("destination template must be relative and must not have empty components")
	}
	rawComps := strings.Split(raw, "/")
	t := &Template{raw: raw, maxRunes: maxComponent}
	for _, rc := range rawComps {
		if rc == "" {
			return nil, errors.New("destination template has an empty component")
		}
		if rc == "." || rc == ".." {
			return nil, fmt.Errorf("destination template component %q is not allowed", rc)
		}
		c, err := parseComponent(rc)
		if err != nil {
			return nil, err
		}
		t.comps = append(t.comps, c)
	}
	return t, nil
}

func parseComponent(s string) (component, error) {
	var c component
	var lit strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '{' {
			lit.WriteByte(s[i])
			i++
			continue
		}
		end := strings.IndexByte(s[i:], '}')
		if end < 0 {
			return c, fmt.Errorf("unterminated token in template component %q", s)
		}
		name := s[i+1 : i+end]
		if name == "" {
			return c, fmt.Errorf("empty token in template component %q", s)
		}
		if !knownTokens[name] {
			return c, fmt.Errorf("unknown template token {%s}", name)
		}
		if lit.Len() > 0 {
			c.parts = append(c.parts, part{literal: lit.String()})
			lit.Reset()
		}
		c.parts = append(c.parts, part{token: name})
		i += end + 1
	}
	if lit.Len() > 0 {
		c.parts = append(c.parts, part{literal: lit.String()})
	}
	return c, nil
}

// String returns the raw template text.
func (t *Template) String() string { return t.raw }

// Render expands the template with fields, sanitizing every component,
// omitting empty components, and verifying the result is a safe local path.
func (t *Template) Render(f Fields) (string, error) {
	ext := strings.TrimPrefix(normalize.NFC(f.Ext), ".")
	values := map[string]string{
		"show":          f.Show,
		"author":        f.Author,
		"album":         f.Album,
		"date":          f.Date,
		"year":          f.Year,
		"title":         f.Title,
		"track":         f.Track,
		"original_stem": f.OriginalStem,
		"ext":           ext,
	}

	var out []string
	for idx, c := range t.comps {
		var b strings.Builder
		for _, p := range c.parts {
			if p.token != "" {
				v := values[p.token]
				switch p.token {
				case "track":
					// Track renders as a zero-padded prefix followed by a space
					// (e.g. "02 "), so preserve that trailing space.
					v = normalize.SanitizeComponent(v, t.maxRunes)
					if v != "" {
						v += " "
					}
				case "ext":
					v = sanitizeExtension(v)
				default:
					v = normalize.SanitizeComponent(v, t.maxRunes)
				}
				b.WriteString(v)
			} else {
				b.WriteString(p.literal)
			}
		}
		rendered := b.String()
		var comp string
		if idx == len(t.comps)-1 {
			// Last component: preserve a known extension if the rendered name
			// ends with ".<ext>".
			if ext != "" {
				suffix := "." + sanitizeExtension(ext)
				if strings.HasSuffix(rendered, suffix) {
					stem := strings.TrimSuffix(rendered, suffix)
					comp = normalize.Filename(stem, ext, t.maxRunes)
				}
			}
			if comp == "" {
				comp = normalize.SanitizeComponent(rendered, t.maxRunes)
			}
		} else {
			comp = normalize.SanitizeComponent(rendered, t.maxRunes)
		}
		if comp == "" {
			// Explicit token rule: empty rendered components are omitted.
			continue
		}
		if comp == "." || comp == ".." || strings.ContainsAny(comp, "/\\") {
			return "", fmt.Errorf("template produced an unsafe component %q", comp)
		}
		out = append(out, comp)
	}
	if len(out) == 0 {
		return "", errors.New("destination template rendered no path components")
	}
	rel := filepath.Join(out...)
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("rendered destination %q is not a local relative path", rel)
	}
	return filepath.ToSlash(rel), nil
}

func sanitizeExtension(ext string) string {
	ext = strings.TrimPrefix(strings.TrimSpace(normalize.NFC(ext)), ".")
	return normalize.SanitizeComponent(ext, 32)
}
