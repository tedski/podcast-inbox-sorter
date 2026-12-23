package fields

import (
	"testing"
	"time"

	"github.com/tedski/podcast-inbox-sorter/internal/tags"
)

func TestResolveShowAndTitleFallbacks(t *testing.T) {
	mod := time.Date(2024, 5, 6, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		tags       tags.Tags
		relPath    string
		wantShow   string
		wantAuthor string
		wantTitle  string
	}{
		{
			name:       "album wins show, artist author",
			tags:       tags.Tags{Album: "Redemptive Love Study Course", Artist: "Adyashanti", Title: "Session 1"},
			relPath:    "drop/whatever.mp3",
			wantShow:   "Redemptive Love Study Course",
			wantAuthor: "Adyashanti",
			wantTitle:  "Session 1",
		},
		{
			name:       "artist fallback show, author omitted when equal",
			tags:       tags.Tags{Artist: "My Show", Title: "Ep"},
			relPath:    "x/file.mp3",
			wantShow:   "My Show",
			wantAuthor: "",
			wantTitle:  "Ep",
		},
		{
			name:       "parent folder fallback",
			tags:       tags.Tags{},
			relPath:    "Dropped Show/sub/My_Episode_Title.mp3",
			wantShow:   "sub",
			wantAuthor: "",
			wantTitle:  "My Episode Title",
		},
		{
			name:       "root file unknown show",
			tags:       tags.Tags{},
			relPath:    "My_Episode.mp3",
			wantShow:   "Unknown Podcast",
			wantAuthor: "",
			wantTitle:  "My Episode",
		},
		{
			name:       "title tag wins over filename",
			tags:       tags.Tags{Title: "Tag Title"},
			relPath:    "folder/File_Name.mp3",
			wantShow:   "folder",
			wantAuthor: "",
			wantTitle:  "Tag Title",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Resolve(tc.tags, tc.relPath, mod)
			if got.Show != tc.wantShow {
				t.Errorf("Show = %q, want %q", got.Show, tc.wantShow)
			}
			if got.Author != tc.wantAuthor {
				t.Errorf("Author = %q, want %q", got.Author, tc.wantAuthor)
			}
			if got.Title != tc.wantTitle {
				t.Errorf("Title = %q, want %q", got.Title, tc.wantTitle)
			}
			if got.Date == "" {
				t.Errorf("Date should fall back to mtime")
			}
		})
	}
}

func TestResolveDateOrder(t *testing.T) {
	mod := time.Date(2024, 5, 6, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		tags     tags.Tags
		wantDate string
		wantYear string
	}{
		{
			name:     "recording date full",
			tags:     tags.Tags{RecordingDate: "2015-06-16 15:56", ReleaseDate: "2016-01-01", Year: 2017},
			wantDate: "2015-06-16",
			wantYear: "2015",
		},
		{
			name:     "recording date year only",
			tags:     tags.Tags{RecordingDate: "2014", ReleaseDate: "2016-01-01", Year: 2017},
			wantDate: "2014",
			wantYear: "2014",
		},
		{
			name:     "release date fallback",
			tags:     tags.Tags{ReleaseDate: "2016-02-03", Year: 2017},
			wantDate: "2016-02-03",
			wantYear: "2016",
		},
		{
			name:     "year fallback",
			tags:     tags.Tags{Year: 2017},
			wantDate: "2017",
			wantYear: "2017",
		},
		{
			name:     "mtime fallback",
			tags:     tags.Tags{},
			wantDate: "2024-05-06",
			wantYear: "2024",
		},
		{
			name:     "invalid recording falls through",
			tags:     tags.Tags{RecordingDate: "not-a-date", ReleaseDate: "2018-07-08"},
			wantDate: "2018-07-08",
			wantYear: "2018",
		},
		{
			name:     "invalid full date falls through to year? no, falls to next source",
			tags:     tags.Tags{RecordingDate: "2015-13-40", Year: 2019},
			wantDate: "2019",
			wantYear: "2019",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Resolve(tc.tags, "x.mp3", mod)
			if got.Date != tc.wantDate || got.Year != tc.wantYear {
				t.Errorf("Date/Year = %q/%q, want %q/%q", got.Date, got.Year, tc.wantDate, tc.wantYear)
			}
		})
	}
}

func TestResolveTrackAndExt(t *testing.T) {
	got := Resolve(tags.Tags{Title: "Ep", Track: 3}, "folder/File.MP3", time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if got.Track != "03 " {
		t.Errorf("Track = %q, want %q", got.Track, "03 ")
	}
	if got.Ext != "mp3" {
		t.Errorf("Ext = %q, want mp3", got.Ext)
	}
	if got.OriginalStem != "File" {
		t.Errorf("OriginalStem = %q", got.OriginalStem)
	}
	if got.Album != "folder" {
		t.Errorf("Album fallback = %q, want folder (show fallback)", got.Album)
	}
}
