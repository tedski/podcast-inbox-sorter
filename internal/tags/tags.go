// Package tags isolates audio metadata extraction behind a small interface
// (PRD F6/F7). v1 supports .mp3 (ID3v2 with ID3v1 fallback) and .m4a
// (MP4/iTunes atoms).
package tags

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dhowden/tag"
)

// ErrUnsupported indicates the file extension has no reader in this version.
var ErrUnsupported = errors.New("unsupported file type")

// ErrCorrupt indicates the file does not have a valid audio container or its
// metadata/audio structure could not be read.
var ErrCorrupt = errors.New("corrupt or unreadable audio file")

// Tags is the normalized metadata extracted from a file.
type Tags struct {
	Album         string
	Artist        string
	AlbumArtist   string
	Title         string
	Track         int
	TrackTotal    int
	RecordingDate string // TDRC / ©day raw value
	ReleaseDate   string // TDRL raw value
	Year          int
}

// Reader extracts tags from a supported audio file.
type Reader interface {
	Extract(path string) (Tags, error)
}

// Extractor is the default Reader implementation.
type Extractor struct{}

// New returns a default Extractor.
func New() *Extractor { return &Extractor{} }

// SupportedExtension reports whether ext (with or without leading dot) is
// supported in v1. Matching is case-insensitive.
func SupportedExtension(ext string) bool {
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	switch strings.ToLower(ext) {
	case ".mp3", ".m4a":
		return true
	default:
		return false
	}
}

// Extract reads tags from path. Valid files with no tags return zero Tags and
// nil error; unsupported extensions return ErrUnsupported; structurally
// invalid or unreadable files return an error wrapping ErrCorrupt.
func (e *Extractor) Extract(path string) (Tags, error) {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".mp3":
		return extractMP3(path)
	case ".m4a":
		return extractM4A(path)
	default:
		return Tags{}, fmt.Errorf("%w: %s", ErrUnsupported, ext)
	}
}

func extractMP3(path string) (Tags, error) {
	f, err := os.Open(path)
	if err != nil {
		return Tags{}, fmt.Errorf("%w: open: %v", ErrCorrupt, err)
	}
	defer func() { _ = f.Close() }()

	validAudio := false
	start := make([]byte, 3)
	n, _ := io.ReadFull(f, start)
	if n == 3 && string(start) == "ID3" {
		validAudio = true // ID3v2-prefixed MP3; tag parser validates the header
	} else if n >= 2 && isMPEGFrameSync(start[:2]) {
		validAudio = true
	}
	if !validAudio {
		return Tags{}, fmt.Errorf("%w: missing MP3/ID3 signature", ErrCorrupt)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Tags{}, fmt.Errorf("%w: seek: %v", ErrCorrupt, err)
	}

	m, err := tag.ReadFrom(f)
	if err != nil && !errors.Is(err, tag.ErrNoTagsFound) {
		// ID3v2 may be corrupt while a valid ID3v1 footer is present (F7).
		if _, seekErr := f.Seek(0, io.SeekStart); seekErr == nil {
			if v1, v1err := tag.ReadID3v1Tags(f); v1err == nil {
				m, err = v1, nil
			}
		}
	}
	if err != nil {
		if errors.Is(err, tag.ErrNoTagsFound) {
			// Check for an ID3v1 footer explicitly (tag.ReadFrom already does,
			// but be defensive for ID3v2-less files).
			if _, seekErr := f.Seek(0, io.SeekStart); seekErr == nil {
				if v1, v1err := tag.ReadID3v1Tags(f); v1err == nil {
					return tagsFromMetadata(v1), nil
				}
			}
			return Tags{}, nil
		}
		return Tags{}, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	return tagsFromMetadata(m), nil
}

func extractM4A(path string) (Tags, error) {
	f, err := os.Open(path)
	if err != nil {
		return Tags{}, fmt.Errorf("%w: open: %v", ErrCorrupt, err)
	}
	defer func() { _ = f.Close() }()

	head := make([]byte, 12)
	n, _ := io.ReadFull(f, head)
	if n < 8 || !bytes.Equal(head[4:8], []byte("ftyp")) {
		return Tags{}, fmt.Errorf("%w: missing MP4 ftyp box", ErrCorrupt)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Tags{}, fmt.Errorf("%w: seek: %v", ErrCorrupt, err)
	}

	m, err := tag.ReadFrom(f)
	if err != nil {
		if errors.Is(err, tag.ErrNoTagsFound) {
			return Tags{}, nil
		}
		return Tags{}, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if m.FileType() != tag.M4A && m.FileType() != tag.M4B && m.FileType() != tag.ALAC && m.FileType() != tag.M4P {
		// Some encoders leave the brand as mp42/isom and dhowden reports M4A;
		// anything still recognized as MP4 metadata is acceptable here.
		if m.Format() != tag.MP4 {
			return Tags{}, fmt.Errorf("%w: unexpected MP4 file type %q", ErrCorrupt, m.FileType())
		}
	}
	return tagsFromMetadata(m), nil
}

func isMPEGFrameSync(b []byte) bool {
	if len(b) < 2 {
		return false
	}
	// 11-bit frame sync; ignore reserved version/layer values for a stronger check.
	if b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return false
	}
	version := (b[1] >> 3) & 0x03
	layer := (b[1] >> 1) & 0x03
	return version != 0x01 && layer != 0x00
}

func tagsFromMetadata(m tag.Metadata) Tags {
	t := Tags{
		Album:       strings.TrimSpace(m.Album()),
		Artist:      strings.TrimSpace(m.Artist()),
		AlbumArtist: strings.TrimSpace(m.AlbumArtist()),
		Title:       strings.TrimSpace(m.Title()),
	}
	track, total := m.Track()
	t.Track = track
	t.TrackTotal = total

	raw := m.Raw()
	// ID3v2 raw frames (and MP4 atoms mapped by dhowden/tag).
	t.RecordingDate = firstRawString(raw, "TDRC", "\xa9day", "year")
	t.ReleaseDate = firstRawString(raw, "TDRL")
	t.Year = m.Year()
	if t.Year == 0 {
		t.Year = yearFromDate(t.RecordingDate)
	}
	if t.Year == 0 && t.ReleaseDate != "" {
		t.Year = yearFromDate(t.ReleaseDate)
	}
	if y := firstRawString(raw, "TYER", "TYE"); y != "" && t.Year == 0 {
		if v, err := strconv.Atoi(strings.TrimSpace(y)); err == nil {
			t.Year = v
		}
	}
	return t
}

// firstRawString looks up raw keys in order, including dhowden/tag's indexed
// suffix form (KEY_0, KEY_1, ...), and coerces common value types to string.
func firstRawString(raw map[string]interface{}, keys ...string) string {
	for _, key := range keys {
		if v, ok := raw[key]; ok {
			if s := rawToString(v); s != "" {
				return s
			}
		}
		for i := 0; i < 16; i++ {
			if v, ok := raw[key+"_"+strconv.Itoa(i)]; ok {
				if s := rawToString(v); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func rawToString(v interface{}) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case []byte:
		return strings.TrimSpace(string(x))
	default:
		return ""
	}
}

func yearFromDate(s string) int {
	s = strings.TrimSpace(s)
	if len(s) < 4 {
		return 0
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil {
		return 0
	}
	return y
}
