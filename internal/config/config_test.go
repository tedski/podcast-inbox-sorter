package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(envMap(nil))
	if err != nil {
		t.Fatalf("Load defaults: %v", err)
	}
	if cfg.InboxDir != "/inbox" || cfg.OutboxDir != "/outbox" {
		t.Errorf("dirs = %q, %q", cfg.InboxDir, cfg.OutboxDir)
	}
	if cfg.SettleTimeout != 10*time.Second {
		t.Errorf("settle = %v", cfg.SettleTimeout)
	}
	if cfg.RescanInterval != 60*time.Second {
		t.Errorf("rescan = %v", cfg.RescanInterval)
	}
	if cfg.Workers != 1 || cfg.MaxComponentLength != 120 {
		t.Errorf("workers=%d max=%d", cfg.Workers, cfg.MaxComponentLength)
	}
	if cfg.DestTemplate != DefaultDestTemplate || cfg.ParsedTemplate == nil {
		t.Errorf("template = %q", cfg.DestTemplate)
	}
	if cfg.FileMode != 0o664 || cfg.DirMode != 0o775|os.ModeSetgid {
		t.Errorf("modes = %v %v (dir mode should include setgid)", cfg.FileMode, cfg.DirMode)
	}
	if cfg.LogFormat != "json" || cfg.LogLevel != "info" || cfg.DryRun {
		t.Errorf("log/dryrun = %q %q %v", cfg.LogFormat, cfg.LogLevel, cfg.DryRun)
	}
	if cfg.MetricsAddr != ":9720" || cfg.HealthcheckFile != "/tmp/podcast-sorter-heartbeat" {
		t.Errorf("metrics/health = %q %q", cfg.MetricsAddr, cfg.HealthcheckFile)
	}
	if cfg.TargetUID != os.Geteuid() || cfg.TargetGID != os.Getegid() {
		t.Errorf("target = %d:%d, want current euid/egid", cfg.TargetUID, cfg.TargetGID)
	}
}

func TestLoadOverrides(t *testing.T) {
	env := map[string]string{
		"INBOX_DIR":                   "/tmp/in ",
		"OUTBOX_DIR":                  "/tmp/out",
		"SETTLE_SECONDS":              "2.5",
		"RESCAN_SECONDS":              "30",
		"WORKERS":                     "3",
		"DEST_TEMPLATE":               "{show}/{date} - {title}.{ext}",
		"MAX_COMPONENT_LENGTH":        "80",
		"TARGET_UID":                  "1234",
		"TARGET_GID":                  "5678",
		"FILE_MODE":                   "0644",
		"DIR_MODE":                    "0755",
		"LOG_FORMAT":                  "text",
		"LOG_LEVEL":                   "debug",
		"DRY_RUN":                     "true",
		"METRICS_ADDR":                "127.0.0.1:9999",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:14317",
		"OTEL_EXPORTER_OTLP_INSECURE": "false",
		"OTEL_TRACES_SAMPLER":         "always_off",
		"OTEL_BSP_MAX_QUEUE_SIZE":     "100",
		"HEALTHCHECK_FILE":            "/tmp/hb",
	}
	cfg, err := Load(envMap(env))
	if err != nil {
		t.Fatalf("Load overrides: %v", err)
	}
	if cfg.SettleTimeout != 2500*time.Millisecond || cfg.RescanInterval != 30*time.Second {
		t.Errorf("durations = %v %v", cfg.SettleTimeout, cfg.RescanInterval)
	}
	if cfg.Workers != 3 || cfg.MaxComponentLength != 80 {
		t.Errorf("workers/max = %d %d", cfg.Workers, cfg.MaxComponentLength)
	}
	if cfg.TargetUID != 1234 || cfg.TargetGID != 5678 || !cfg.TargetUIDSet || !cfg.TargetGIDSet {
		t.Errorf("target = %d:%d set=%v/%v", cfg.TargetUID, cfg.TargetGID, cfg.TargetUIDSet, cfg.TargetGIDSet)
	}
	if cfg.FileMode != 0o644 || cfg.DirMode != 0o755 {
		t.Errorf("modes = %v %v", cfg.FileMode, cfg.DirMode)
	}
	if cfg.OTelEndpoint != "http://127.0.0.1:14317" || cfg.OTelInsecure || cfg.OTelBSPMaxQueue != 100 {
		t.Errorf("otel = %+v", cfg)
	}
	if cfg.HealthcheckFile != "/tmp/hb" || cfg.MetricsAddr != "127.0.0.1:9999" {
		t.Errorf("health/metrics = %q %q", cfg.HealthcheckFile, cfg.MetricsAddr)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := map[string]map[string]string{
		"bad settle":     {"SETTLE_SECONDS": "0"},
		"bad settle str": {"SETTLE_SECONDS": "abc"},
		"bad rescan":     {"RESCAN_SECONDS": "-1"},
		"bad workers":    {"WORKERS": "0"},
		"bad template":   {"DEST_TEMPLATE": "{show}/{bogus}"},
		"abs template":   {"DEST_TEMPLATE": "/{show}/{title}"},
		"bad uid":        {"TARGET_UID": "-1"},
		"bad gid":        {"TARGET_GID": "x"},
		"bad mode":       {"FILE_MODE": "0999"},
		"bad dirmode":    {"DIR_MODE": "99999"},
		"bad logformat":  {"LOG_FORMAT": "xml"},
		"bad loglevel":   {"LOG_LEVEL": "verbose"},
		"bad dryrun":     {"DRY_RUN": "sometimes"},
		"bad maxlen":     {"MAX_COMPONENT_LENGTH": "0"},
		"bad queue":      {"OTEL_BSP_MAX_QUEUE_SIZE": "0"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(envMap(env)); err == nil {
				t.Fatalf("Load(%v) succeeded, want error", env)
			}
		})
	}
}

func TestValidateIdentity(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{"TARGET_UID": "1000", "TARGET_GID": "1000"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.ValidateIdentity(1000, 1000); err != nil {
		t.Fatalf("matching identity: %v", err)
	}
	if err := cfg.ValidateIdentity(1001, 1000); err == nil {
		t.Fatal("mismatched identity succeeded")
	}
}

func TestValidatePaths(t *testing.T) {
	root := t.TempDir()
	in := filepath.Join(root, "in")
	out := filepath.Join(root, "out")
	if err := os.Mkdir(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(envMap(map[string]string{"INBOX_DIR": in, "OUTBOX_DIR": out}))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.ValidatePaths(); err != nil {
		t.Fatalf("valid paths: %v", err)
	}

	symlink := filepath.Join(root, "link")
	if err := os.Symlink(in, symlink); err != nil {
		t.Fatal(err)
	}
	cfg.InboxDir = symlink
	if err := cfg.ValidatePaths(); err == nil {
		t.Fatal("symlink inbox accepted")
	}

	cfg.InboxDir = in
	cfg.OutboxDir = filepath.Join(in, "nested")
	if err := os.Mkdir(cfg.OutboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := cfg.ValidatePaths(); err == nil {
		t.Fatal("nested dirs accepted")
	}
	cfg.OutboxDir = in
	if err := cfg.ValidatePaths(); err == nil {
		t.Fatal("same dirs accepted")
	}
}
