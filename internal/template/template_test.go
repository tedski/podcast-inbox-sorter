package template

import (
	"strings"
	"testing"

	"github.com/tedski/podcast-inbox-sorter/internal/normalize"
)

func TestParseRejectsInvalidTemplates(t *testing.T) {
	cases := []string{
		"",
		"/abs/{show}",
		"{show}/",
		"{show}//{title}",
		"../{show}",
		"{show}/../{title}",
		"{show}/{unknown}",
		"{show",
		"{show}/{track}",
	}
	for _, raw := range cases {
		_, err := Parse(raw, 120)
		if raw == "{show}/{track}" {
			if err != nil {
				t.Fatalf("Parse(%q) unexpected error: %v", raw, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("Parse(%q) succeeded, want error", raw)
		}
	}
}

func TestDefaultTemplateReproducesExistingLayout(t *testing.T) {
	tmpl, err := Parse("{author}/{show}/{track}{title}.{ext}", 120)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		fields Fields
		want   string
	}{
		{
			name: "adyashanti with track",
			fields: Fields{
				Author: "Adyashanti",
				Show:   "Redemptive Love Study Course",
				Track:  FormatTrack(2),
				Title:  "Redemptive Love - Session 1",
				Ext:    "mp3",
			},
			want: "Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3",
		},
		{
			name: "adyashanti various no track",
			fields: Fields{
				Author: "Adyashanti",
				Show:   "Various",
				Title:  "Dance Your Dance",
				Ext:    "mp3",
			},
			want: "Adyashanti/Various/Dance Your Dance.mp3",
		},
		{
			name: "m4a same layout",
			fields: Fields{
				Author: "Adyashanti",
				Show:   "The Shedding of Identity Disc 2",
				Track:  FormatTrack(5),
				Title:  "The Shedding of Identity 18",
				Ext:    "m4a",
			},
			want: "Adyashanti/The Shedding of Identity Disc 2/05 The Shedding of Identity 18.m4a",
		},
		{
			name: "untagged omits empty author",
			fields: Fields{
				Author: "",
				Show:   "Unknown Podcast",
				Title:  "My File With Underscores",
				Ext:    "mp3",
			},
			want: "Unknown Podcast/My File With Underscores.mp3",
		},
		{
			name: "sanitizes tokens",
			fields: Fields{
				Author: "A/B",
				Show:   "Show: Name?",
				Title:  `T"itle<`,
				Ext:    "mp3",
			},
			want: "A_B/Show_ Name_/T_itle_.mp3",
		},
		{
			name: "date placeholder supported",
			fields: Fields{
				Show:  "My Show",
				Date:  "2024-05-01",
				Title: "Episode",
				Ext:   "mp3",
			},
			want: "My Show/My Show - 2024-05-01 - Episode.mp3",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmpl := tmpl
			if tc.name == "date placeholder supported" {
				var err error
				tmpl, err = Parse("{show}/{show} - {date} - {title}.{ext}", 120)
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := tmpl.Render(tc.fields)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Render = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRenderCapsComponentPreservingExtension(t *testing.T) {
	tmpl, err := Parse("{author}/{show}/{title}.{ext}", 10)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tmpl.Render(Fields{
		Author: "Author",
		Show:   "Show",
		Title:  "abcdefghijklmnop",
		Ext:    "mp3",
	})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(got, "/")
	if len(parts) != 3 {
		t.Fatalf("got %q", got)
	}
	if parts[2] != "abcdef.mp3" {
		t.Fatalf("filename = %q, want abcdef.mp3", parts[2])
	}
	for _, p := range parts {
		if len([]rune(p)) > 10 {
			t.Fatalf("component %q exceeds 10 runes", p)
		}
		if len(p) > normalize.MaxComponentBytes {
			t.Fatalf("component %q exceeds byte limit", p)
		}
	}
}

func TestFormatTrack(t *testing.T) {
	for _, tc := range []struct {
		in   int
		want string
	}{
		{0, ""},
		{-1, ""},
		{1, "01 "},
		{9, "09 "},
		{10, "10 "},
		{123, "123 "},
	} {
		if got := FormatTrack(tc.in); got != tc.want {
			t.Errorf("FormatTrack(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRenderAllEmptyErrors(t *testing.T) {
	tmpl, err := Parse("{author}/{show}", 120)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmpl.Render(Fields{}); err == nil {
		t.Fatal("expected error for all-empty render")
	}
}
