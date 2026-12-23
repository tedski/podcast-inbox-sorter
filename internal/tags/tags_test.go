package tags

import (
	"errors"
	"testing"
)

func TestExtractMP3ID3v2(t *testing.T) {
	got, err := New().Extract("testdata/tagged.mp3")
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got.Album != "Redemptive Love Study Course" {
		t.Errorf("Album = %q", got.Album)
	}
	if got.Artist != "Adyashanti" {
		t.Errorf("Artist = %q", got.Artist)
	}
	if got.Title != "Redemptive Love - Session 1" {
		t.Errorf("Title = %q", got.Title)
	}
	if got.Track != 2 {
		t.Errorf("Track = %d", got.Track)
	}
	if got.RecordingDate != "2014" {
		t.Errorf("RecordingDate = %q", got.RecordingDate)
	}
	if got.Year != 2014 {
		t.Errorf("Year = %d", got.Year)
	}
}

func TestExtractMP3ID3v1Fallback(t *testing.T) {
	got, err := New().Extract("testdata/id3v1.mp3")
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got.Album != "V1 Album" || got.Artist != "V1 Artist" || got.Title != "V1 Title" {
		t.Errorf("tags = %+v", got)
	}
	if got.Year != 1999 {
		t.Errorf("Year = %d", got.Year)
	}
}

func TestExtractMP3Untagged(t *testing.T) {
	got, err := New().Extract("testdata/untagged.mp3")
	if err != nil {
		t.Fatalf("Extract valid untagged mp3: %v", err)
	}
	if got != (Tags{}) {
		t.Errorf("expected zero tags, got %+v", got)
	}
}

func TestExtractM4A(t *testing.T) {
	got, err := New().Extract("testdata/tagged.m4a")
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got.Album != "The Shedding of Identity Disc 2" {
		t.Errorf("Album = %q", got.Album)
	}
	if got.Artist != "Adyashanti" {
		t.Errorf("Artist = %q", got.Artist)
	}
	if got.Title != "The Shedding of Identity 18" {
		t.Errorf("Title = %q", got.Title)
	}
	if got.Track != 5 {
		t.Errorf("Track = %d", got.Track)
	}
	if got.RecordingDate != "2011-03-03" {
		t.Errorf("RecordingDate = %q", got.RecordingDate)
	}
	if got.Year != 2011 {
		t.Errorf("Year = %d", got.Year)
	}
}

func TestExtractCorrupt(t *testing.T) {
	for _, path := range []string{"testdata/corrupt.mp3", "testdata/corrupt.m4a"} {
		if _, err := New().Extract(path); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: err = %v, want ErrCorrupt", path, err)
		}
	}
}

func TestExtractUnsupported(t *testing.T) {
	if _, err := New().Extract("testdata/song.flac"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("err = %v, want ErrUnsupported", err)
	}
}

func TestSupportedExtensionCaseInsensitive(t *testing.T) {
	for _, ext := range []string{".mp3", ".MP3", "mp3", ".m4a", ".M4A", "m4a"} {
		if !SupportedExtension(ext) {
			t.Errorf("SupportedExtension(%q) = false, want true", ext)
		}
	}
	for _, ext := range []string{".flac", ".ogg", ".wav", ""} {
		if SupportedExtension(ext) {
			t.Errorf("SupportedExtension(%q) = true, want false", ext)
		}
	}
}
