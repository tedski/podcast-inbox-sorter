package normalize

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeComponent(t *testing.T) {
	tests := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"trim and collapse", "  My   Episode  ", 120, "My Episode"},
		{"illegal chars", `a/b\c:d*e?f"g<h>i|j`, 120, "a_b_c_d_e_f_g_h_i_j"},
		{"control chars", "a\x00b\nc\td", 120, "a_b_c_d"},
		{"trailing dots and spaces", "Episode...   ", 120, "Episode"},
		{"trailing dot after trim", "Episode . . ", 120, "Episode"},
		{"unicode NFC", "Cafe\u0301", 120, "Café"},
		{"cap runes", "abcdefghij", 5, "abcde"},
		{"cap keeps utf8 valid", "ééééé", 3, "ééé"},
		{"empty", " ... ", 120, ""},
		{"path traversal chars sanitized", "../etc/passwd", 120, ".._etc_passwd"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeComponent(tc.in, tc.max)
			if got != tc.want {
				t.Fatalf("SanitizeComponent(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result is not valid UTF-8: %q", got)
			}
		})
	}
}

func TestSanitizeComponentByteCap(t *testing.T) {
	// 200 runes of a 3-byte character exceeds 255 bytes; must stay <= 255.
	in := strings.Repeat("日", 200)
	got := SanitizeComponent(in, 120)
	if len(got) > MaxComponentBytes {
		t.Fatalf("len = %d, want <= %d", len(got), MaxComponentBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("invalid UTF-8 after byte cap")
	}
	if got == "" {
		t.Fatal("unexpected empty string")
	}
}

func TestFilenamePreservesExtension(t *testing.T) {
	tests := []struct {
		name string
		stem string
		ext  string
		max  int
		want string
	}{
		{"normal", "Episode Name", "mp3", 120, "Episode Name.mp3"},
		{"ext with dot", "Episode", ".m4a", 120, "Episode.m4a"},
		{"stem sanitized", "a/b:c", "mp3", 120, "a_b_c.mp3"},
		{"cap preserves ext", "abcdefghij", "mp3", 8, "abcd.mp3"},
		{"cap exact", "abcde", "mp3", 9, "abcde.mp3"},
		{"utf8 cap preserves ext", "éééééé", "mp3", 7, "ééé.mp3"},
		{"empty stem", "   ", "mp3", 120, "mp3"},
		{"empty ext", "Episode", "", 120, "Episode"},
		{"trailing dot stripped before ext", "Episode... ", "mp3", 120, "Episode.mp3"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Filename(tc.stem, tc.ext, tc.max)
			if got != tc.want {
				t.Fatalf("Filename(%q, %q, %d) = %q, want %q", tc.stem, tc.ext, tc.max, got, tc.want)
			}
			if len(got) > MaxComponentBytes {
				t.Fatalf("len = %d > %d", len(got), MaxComponentBytes)
			}
		})
	}
}
