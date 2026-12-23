package health

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTouchAndCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hb")
	if err := Touch(path); err != nil {
		t.Fatal(err)
	}
	if err := Check(path, time.Minute, time.Now()); err != nil {
		t.Fatalf("fresh heartbeat failed: %v", err)
	}
	if err := Check(filepath.Join(t.TempDir(), "missing"), time.Minute, time.Now()); err == nil {
		t.Fatal("missing heartbeat passed")
	}
	// Make the file stale.
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := Check(path, time.Minute, time.Now()); err == nil {
		t.Fatal("stale heartbeat passed")
	}
}

func TestMaxAge(t *testing.T) {
	if got := MaxAge(10 * time.Second); got != 30*time.Second {
		t.Errorf("MaxAge(10s) = %v, want 30s", got)
	}
	if got := MaxAge(time.Minute); got != 2*time.Minute {
		t.Errorf("MaxAge(60s) = %v, want 2m", got)
	}
}
