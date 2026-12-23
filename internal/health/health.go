// Package health implements the heartbeat file used by the container
// healthcheck (PRD F22).
package health

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// MaxAge returns the maximum acceptable heartbeat age for a rescan interval.
func MaxAge(rescan time.Duration) time.Duration {
	d := 2 * rescan
	if d < 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

// Touch atomically updates the heartbeat file's contents and mtime.
func Touch(path string) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	data := []byte(time.Now().UTC().Format(time.RFC3339Nano) + "\n")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Check verifies path exists and its mtime is no older than maxAge.
func Check(path string, maxAge time.Duration, now time.Time) error {
	if path == "" {
		return fmt.Errorf("heartbeat path is empty")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("heartbeat: %w", err)
	}
	if now.IsZero() {
		now = time.Now()
	}
	age := now.Sub(fi.ModTime())
	if age > maxAge {
		return fmt.Errorf("heartbeat is stale (age %s > max %s)", age.Round(time.Millisecond), maxAge)
	}
	if age < -time.Minute {
		return fmt.Errorf("heartbeat mtime is in the future (%s)", age)
	}
	return nil
}
