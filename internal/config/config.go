// Package config parses and validates the service's environment configuration
// (PRD §6 and F21/F22/F27 operational variables).
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tedski/podcast-inbox-sorter/internal/template"
)

// Defaults mirror the PRD and the implementation plan.
const (
	DefaultInboxDir           = "/inbox"
	DefaultOutboxDir          = "/outbox"
	DefaultSettleSeconds      = 10
	DefaultRescanSeconds      = 60
	DefaultWorkers            = 1
	DefaultDestTemplate       = "{author}/{show}/{track}{title}.{ext}"
	DefaultMaxComponentLength = 120
	DefaultFileMode           = 0o664
	DefaultDirMode            = 0o2775
	DefaultLogFormat          = "json"
	DefaultLogLevel           = "info"
	DefaultMetricsAddr        = ":9720"
	DefaultOTelSampler        = "parentbased_always_on"
	DefaultOTelBSPQueueSize   = 2048
	DefaultHealthcheckFile    = "/tmp/podcast-sorter-heartbeat"
)

// Config is the validated runtime configuration.
type Config struct {
	InboxDir           string
	OutboxDir          string
	SettleTimeout      time.Duration
	RescanInterval     time.Duration
	Workers            int
	DestTemplate       string
	ParsedTemplate     *template.Template
	MaxComponentLength int
	TargetUID          int
	TargetGID          int
	FileMode           os.FileMode
	DirMode            os.FileMode
	LogFormat          string
	LogLevel           string
	DryRun             bool

	MetricsAddr     string
	OTelEndpoint    string
	OTelInsecure    bool
	OTelSampler     string
	OTelBSPMaxQueue int
	HealthcheckFile string
	TargetUIDSet    bool
	TargetGIDSet    bool
}

// FromEnv loads configuration from the current process environment.
func FromEnv() (Config, error) {
	return Load(os.Getenv)
}

// Load builds a Config from an environment lookup function and validates it.
func Load(getenv func(string) string) (Config, error) {
	var cfg Config
	var err error

	cfg.InboxDir = getenvDefault(getenv, "INBOX_DIR", DefaultInboxDir)
	cfg.OutboxDir = getenvDefault(getenv, "OUTBOX_DIR", DefaultOutboxDir)

	settle, err := parseFloat(getenv, "SETTLE_SECONDS", DefaultSettleSeconds)
	if err != nil {
		return cfg, err
	}
	if settle <= 0 {
		return cfg, errors.New("SETTLE_SECONDS must be > 0")
	}
	cfg.SettleTimeout = time.Duration(settle * float64(time.Second))

	rescan, err := parseFloat(getenv, "RESCAN_SECONDS", DefaultRescanSeconds)
	if err != nil {
		return cfg, err
	}
	if rescan <= 0 {
		return cfg, errors.New("RESCAN_SECONDS must be > 0")
	}
	cfg.RescanInterval = time.Duration(rescan * float64(time.Second))

	cfg.Workers, err = parseInt(getenv, "WORKERS", DefaultWorkers)
	if err != nil {
		return cfg, err
	}
	if cfg.Workers < 1 {
		return cfg, errors.New("WORKERS must be >= 1")
	}

	cfg.DestTemplate = getenvDefault(getenv, "DEST_TEMPLATE", DefaultDestTemplate)
	cfg.MaxComponentLength, err = parseInt(getenv, "MAX_COMPONENT_LENGTH", DefaultMaxComponentLength)
	if err != nil {
		return cfg, err
	}
	if cfg.MaxComponentLength < 1 {
		return cfg, errors.New("MAX_COMPONENT_LENGTH must be >= 1")
	}
	cfg.ParsedTemplate, err = template.Parse(cfg.DestTemplate, cfg.MaxComponentLength)
	if err != nil {
		return cfg, fmt.Errorf("invalid DEST_TEMPLATE: %w", err)
	}

	uidRaw := strings.TrimSpace(getenv("TARGET_UID"))
	if uidRaw == "" {
		cfg.TargetUID = os.Geteuid()
	} else {
		cfg.TargetUIDSet = true
		cfg.TargetUID, err = strconv.Atoi(uidRaw)
		if err != nil || cfg.TargetUID < 0 {
			return cfg, fmt.Errorf("invalid TARGET_UID %q", uidRaw)
		}
	}
	gidRaw := strings.TrimSpace(getenv("TARGET_GID"))
	if gidRaw == "" {
		cfg.TargetGID = os.Getegid()
	} else {
		cfg.TargetGIDSet = true
		cfg.TargetGID, err = strconv.Atoi(gidRaw)
		if err != nil || cfg.TargetGID < 0 {
			return cfg, fmt.Errorf("invalid TARGET_GID %q", gidRaw)
		}
	}

	fileModeRaw := getenvDefault(getenv, "FILE_MODE", "0664")
	cfg.FileMode, err = parseMode("FILE_MODE", fileModeRaw)
	if err != nil {
		return cfg, err
	}
	dirModeRaw := getenvDefault(getenv, "DIR_MODE", "2775")
	cfg.DirMode, err = parseMode("DIR_MODE", dirModeRaw)
	if err != nil {
		return cfg, err
	}

	cfg.LogFormat = strings.ToLower(getenvDefault(getenv, "LOG_FORMAT", DefaultLogFormat))
	if cfg.LogFormat != "json" && cfg.LogFormat != "text" {
		return cfg, fmt.Errorf("invalid LOG_FORMAT %q (want json or text)", cfg.LogFormat)
	}
	cfg.LogLevel = strings.ToLower(getenvDefault(getenv, "LOG_LEVEL", DefaultLogLevel))
	switch cfg.LogLevel {
	case "debug", "info", "warn", "warning", "error":
	default:
		return cfg, fmt.Errorf("invalid LOG_LEVEL %q", cfg.LogLevel)
	}
	cfg.DryRun, err = parseBool(getenv, "DRY_RUN", false)
	if err != nil {
		return cfg, err
	}

	cfg.MetricsAddr = getenvDefault(getenv, "METRICS_ADDR", DefaultMetricsAddr)
	cfg.OTelEndpoint = strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	cfg.OTelInsecure, err = parseBool(getenv, "OTEL_EXPORTER_OTLP_INSECURE", true)
	if err != nil {
		return cfg, err
	}
	cfg.OTelSampler = getenvDefault(getenv, "OTEL_TRACES_SAMPLER", DefaultOTelSampler)
	cfg.OTelBSPMaxQueue, err = parseInt(getenv, "OTEL_BSP_MAX_QUEUE_SIZE", DefaultOTelBSPQueueSize)
	if err != nil {
		return cfg, err
	}
	if cfg.OTelBSPMaxQueue < 1 {
		return cfg, errors.New("OTEL_BSP_MAX_QUEUE_SIZE must be >= 1")
	}
	cfg.HealthcheckFile = getenvDefault(getenv, "HEALTHCHECK_FILE", DefaultHealthcheckFile)

	cfg.InboxDir = filepath.Clean(cfg.InboxDir)
	cfg.OutboxDir = filepath.Clean(cfg.OutboxDir)
	return cfg, nil
}

// ValidateIdentity verifies TARGET_UID/TARGET_GID match the effective process
// identity. With cap_drop: ALL a non-root process cannot chown to another uid.
func (c Config) ValidateIdentity(euid, egid int) error {
	if c.TargetUID != euid || c.TargetGID != egid {
		return fmt.Errorf(
			"TARGET_UID:TARGET_GID (%d:%d) must match process euid:egid (%d:%d); set the container user or Samba force user/group to match",
			c.TargetUID, c.TargetGID, euid, egid)
	}
	return nil
}

// ValidatePaths checks that inbox/outbox exist as real directories, are not
// symlinks, and do not overlap.
func (c Config) ValidatePaths() error {
	for name, p := range map[string]string{"INBOX_DIR": c.InboxDir, "OUTBOX_DIR": c.OutboxDir} {
		fi, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("%s %q: %w", name, p, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s %q must not be a symlink", name, p)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s %q is not a directory", name, p)
		}
	}
	in, err := filepath.Abs(c.InboxDir)
	if err != nil {
		return err
	}
	out, err := filepath.Abs(c.OutboxDir)
	if err != nil {
		return err
	}
	if in == out {
		return errors.New("INBOX_DIR and OUTBOX_DIR must be different directories")
	}
	if within(in, out) || within(out, in) {
		return errors.New("INBOX_DIR and OUTBOX_DIR must not be nested inside each other")
	}
	return nil
}

func within(a, b string) bool {
	rel, err := filepath.Rel(a, b)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func getenvDefault(getenv func(string) string, key, def string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return def
}

func parseInt(getenv func(string) string, key string, def int) (int, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	return v, nil
}

func parseFloat(getenv func(string) string, key string, def float64) (float64, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	return v, nil
}

func parseBool(getenv func(string) string, key string, def bool) (bool, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	return v, nil
}

func parseMode(key, raw string) (os.FileMode, error) {
	raw = strings.TrimPrefix(strings.TrimSpace(raw), "0o")
	v, err := strconv.ParseUint(raw, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: want octal mode", key, raw)
	}
	if v > 0o7777 {
		return 0, fmt.Errorf("invalid %s %q: out of range", key, raw)
	}
	// Convert the Unix special bits (setuid/setgid/sticky) to Go's high
	// FileMode bits; os.Chmod only honors ModeSetuid/ModeSetgid/ModeSticky.
	fm := os.FileMode(v & 0o777)
	if v&0o4000 != 0 {
		fm |= os.ModeSetuid
	}
	if v&0o2000 != 0 {
		fm |= os.ModeSetgid
	}
	if v&0o1000 != 0 {
		fm |= os.ModeSticky
	}
	return fm, nil
}
