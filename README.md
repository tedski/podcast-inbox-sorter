# podcast-inbox-sorter

A small containerized service that turns a writable podcast drop folder into
files in the Plex podcast library. It watches the inbox for `.mp3` and `.m4a`
files, waits for copies to finish, reads tags, cleans names, and moves each
file into the configured layout without ever overwriting an existing file.

The service is intentionally boring to operate: one container, environment
variables only, clear JSON logs, no database.

## How it works

1. **Watch** the inbox recursively with filesystem events plus a periodic full
   rescan. Files present at startup are picked up on the initial scan.
2. **Settle**: a file is only processed once its size and mtime have been
   unchanged for `SETTLE_SECONDS` (default 10s). Temporary files (dotfiles,
   `*.tmp`, `*.part`, `~$*`, `Thumbs.db`, Samba recycle artifacts) are ignored.
3. **Extract tags** from `.mp3` (ID3v2 with ID3v1 fallback) or `.m4a`
   (MP4/iTunes atoms) and apply metadata fallbacks.
4. **Build the destination path** from `DEST_TEMPLATE` and sanitize every
   component.
5. **Place the file** with an atomic no-replace rename when possible, or a
   copy-to-temp / fsync / verify / no-replace rename / remove-source path when
   the inbox and outbox are on different filesystems or mount points.
6. **Handle collisions**: byte-identical destination is a duplicate (inbox
   copy removed); different content is quarantined under `_conflicts/` with a
   UTC timestamp suffix. Unprocessable files go to `_failed/` with a
   `.reason.txt` sidecar. Nothing is silently deleted or overwritten.

## Configuration

All configuration is via environment variables.

| Variable | Default | Description |
|---|---|---|
| `INBOX_DIR` | `/inbox` | Writable drop folder. Must exist, be a directory, and not be a symlink. |
| `OUTBOX_DIR` | `/outbox` | Plex podcast root. Must exist, be a directory, and not be a symlink. |
| `SETTLE_SECONDS` | `10` | Stable size/mtime window before processing (decimals allowed). |
| `RESCAN_SECONDS` | `60` | Periodic full rescan interval as a safety net for SMB writes. |
| `WORKERS` | `1` | Number of concurrent file workers. Each worker handles one file at a time. |
| `DEST_TEMPLATE` | `{author}/{show}/{track}{title}.{ext}` | Destination path template (see below). |
| `MAX_COMPONENT_LENGTH` | `120` | Maximum characters per path component, preserving the extension. |
| `TARGET_UID` | current process euid | Target file/dir owner. Must match the process euid or startup fails. |
| `TARGET_GID` | current process egid | Target file/dir group. Must match the process egid or startup fails. |
| `FILE_MODE` | `0664` | Mode applied to moved files. |
| `DIR_MODE` | `2775` | Mode applied to newly created directories (setgid by default). |
| `LOG_FORMAT` | `json` | `json` (default, for Loki/Alloy) or `text` for local use. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. |
| `DRY_RUN` | `false` | Log intended decisions without modifying the filesystem. |
| `TZ` | container/default | Timezone used for mtime date fallbacks and log timestamps. The image embeds the IANA timezone database. |
| `METRICS_ADDR` | `:9720` | Listen address for `/metrics` and `/healthz`. |
| `HEALTHCHECK_FILE` | `/tmp/podcast-sorter-heartbeat` | Heartbeat file written every ~5 seconds and checked by healthcheck. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | empty | OTLP/gRPC trace endpoint (for example `http://172.16.1.6:14317`). Empty disables trace export. |
| `OTEL_EXPORTER_OTLP_INSECURE` | `true` | Disable TLS for the OTLP endpoint (the local Alloy receiver has no TLS). |
| `OTEL_TRACES_SAMPLER` | `parentbased_always_on` | `parentbased_always_on`, `always_on`, `always_off`, or `parentbased_always_off`. |
| `OTEL_BSP_MAX_QUEUE_SIZE` | `2048` | Bounded span queue; telemetry drops when full and never blocks file handling. |

### Destination template

The template is a relative path split on `/`. Unknown tokens or malformed
templates fail startup. Tokens:

| Token | Resolution |
|---|---|
| `{show}` | album tag → artist tag → immediate parent folder inside the inbox → `Unknown Podcast` |
| `{author}` | artist tag when different from `show`; otherwise empty and the component is omitted |
| `{album}` | album tag → `show` |
| `{title}` | title tag → filename stem with underscores converted to spaces |
| `{date}` | recording date (TDRC / MP4 date) → release date (TDRL) → year tag → file mtime; `YYYY-MM-DD` when a full date is known, else `YYYY` |
| `{year}` | year portion of the resolved date |
| `{track}` | zero-padded two-digit track prefix with a trailing space (e.g. `02 `), or empty |
| `{original_stem}` | original filename without extension |
| `{ext}` | lower-case extension without the dot (`mp3`/`m4a`) |

The default template reproduces the existing Podcasts tree layout:

```
DEST_TEMPLATE={author}/{show}/{track}{title}.{ext}
```

Examples:

```
Adyashanti/Redemptive Love Study Course/02 Redemptive Love - Session 1.mp3
Adyashanti/Various/Dance Your Dance.mp3
The Shedding of Identity Disc 2/05 The Shedding of Identity 18.m4a
Unknown Podcast/My Episode.mp3
```

Each component is Unicode NFC normalized, trimmed, collapsed to single spaces,
stripped of trailing dots/spaces, with `/ \ : * ? " < > |` and control
characters replaced by `_`, and capped at `MAX_COMPONENT_LENGTH` characters
(and 255 bytes) while preserving the filename extension.

## Running

Example with volumes and environment variables:

```bash
docker run -d --name podcast-inbox-sorter \
  --restart unless-stopped \
  --read-only --tmpfs /tmp:rw,size=16m \
  --cap-drop ALL --security-opt no-new-privileges:true \
  --user 995:991 \
  -p 127.0.0.1:9720:9720 \
  -e INBOX_DIR=/inbox \
  -e OUTBOX_DIR=/outbox \
  -e TARGET_UID=995 -e TARGET_GID=991 \
  -e TZ=America/Los_Angeles \
  -e OTEL_EXPORTER_OTLP_ENDPOINT=http://172.16.1.6:14317 \
  -v /srv/nas/mediaserver/podcast-inbox:/inbox \
  -v /srv/nas/mediaserver/media/Podcasts:/outbox \
  ghcr.io/tedski/podcast-inbox-sorter:0.1.0
```

Compose equivalent:

```yaml
services:
  podcast-inbox-sorter:
    image: ghcr.io/tedski/podcast-inbox-sorter:0.1.0
    restart: unless-stopped
    read_only: true
    tmpfs:
      - /tmp:rw,size=16m
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    user: "995:991"
    ports:
      - "127.0.0.1:9720:9720"
    environment:
      INBOX_DIR: /inbox
      OUTBOX_DIR: /outbox
      TARGET_UID: "995"
      TARGET_GID: "991"
      TZ: America/Los_Angeles
      SETTLE_SECONDS: "10"
      RESCAN_SECONDS: "60"
      OTEL_EXPORTER_OTLP_ENDPOINT: http://172.16.1.6:14317
    volumes:
      - /srv/nas/mediaserver/podcast-inbox:/inbox
      - /srv/nas/mediaserver/media/Podcasts:/outbox
```

The image runs as non-root (`USER 65532:65532`) by default and has no shell.
Override `--user` (and matching `TARGET_UID`/`TARGET_GID`) for the deployment
account. Keep the inbox and outbox on the same host filesystem where possible.
If they are separate mounts inside the container, the service automatically
falls back to the safe copy-verify-rename path when `rename` returns `EXDEV`.

### Permissions

The service runs as a non-root UID/GID and only changes ownership when a file
does not already match `TARGET_UID`/`TARGET_GID`; with a hardened container
(`cap_drop: ALL`) it cannot chown files owned by another account. Make the
Samba inbox share create files as the same account the container runs as
(for example `force user`/`force group` set to the media server account), for
example:

- Plex / media account: `995:991` (`mediaserver`)
- Samba inbox share: `force user = mediaserver`, `force group = mediaserver`,
  create mask `0664`, directory mask `2775`
- Container: `--user 995:991`, `TARGET_UID=995`, `TARGET_GID=991`

Files copied into the inbox by some other account or method (for example
`scp` as root) will fail with a clear permission reason and land in
`_failed/`. New destination directories get `DIR_MODE`; existing directories
are left unchanged. If an existing show directory is not writable by the
service account, the file is quarantined in `_failed/` with the reason.

## Operating notes

- **`_failed/`** preserves the inbox-relative path and writes a sidecar
  `<path>.reason.txt` containing timestamp, original path, reason, and error
  detail. If a failed name already exists, a UTC timestamp suffix is added.
  Fix the problem (tags/permissions/format) and move the file back to the
  inbox, or discard it.
- **`_conflicts/`** preserves the inbox-relative directory and adds a UTC
  timestamp suffix to the filename (for example
  `_conflicts/conflict/ep.20240506T120000Z.mp3`). The original destination is
  left untouched.
- **Duplicates**: an inbox file that is byte-identical (size + SHA-256) to an
  existing destination is deleted from the inbox and logged as `duplicate`.
- **Empty directories**: empty inbox subdirectories are removed after their
  contents leave. The inbox root and reserved `_failed/` / `_conflicts/`
  directories are never removed.
- **Recycle bin**: a Samba `.recycle` directory is a dot-directory and is
  ignored by the service.
- **Dry run**: set `DRY_RUN=true` to log `would_move` / `would_duplicate` /
  `would_conflict` / `would_fail` without creating directories, moving, or
  deleting anything.
- **Plex refresh**: the service does not call the Plex API. Enable Plex's
  automatic/partial library scanning (or schedule/trigger a scan) to pick up
  new files.
- **Formats**: `.mp3` and `.m4a` (case-insensitive extensions) are supported.
  Other audio formats (`.flac`, `.ogg`, `.wav`, etc.) go to `_failed/` with
  `unsupported file type`.
- **Signals**: `SIGTERM`/`SIGINT` stop accepting new files, finish or safely
  abandon the in-flight operation without leaving a partial final file, flush
  telemetry briefly, and exit within the container stop timeout.

### Healthcheck

The image's `HEALTHCHECK` runs the binary itself:

```bash
podcast-inbox-sorter healthcheck
```

The scheduler touches `HEALTHCHECK_FILE` every ~5 seconds in a dedicated
ticker (independent of scan duration). The healthcheck fails when the file is
missing or older than `max(30s, 2 * RESCAN_SECONDS)`. `GET /healthz` on the
metrics listener reports the same status. The Dockerfile uses
`--interval=30s --timeout=5s --start-period=20s --retries=3`.

### Observability

- **Logs**: structured JSON to stdout by default (`LOG_FORMAT=text` for local
  development). One line per decision: `detected`, `settled`, `moved`,
  `duplicate`, `conflict`, `failed` (and dry-run `would_*`), with `source`,
  `destination`, `reason`, `bytes`, and `trace_id`/`span_id` when a trace is
  active. Container log collection labels `container`/`service` in Loki.
- **Traces**: OTLP/gRPC to `OTEL_EXPORTER_OTLP_ENDPOINT` when set. Each file
  processed produces a `process_file` root span with `detect`, `settle_wait`,
  `extract_tags`, and `move` spans. Attributes include `podcast.show_name`,
  `podcast.outcome`, `file.size`, `podcast.source_path`,
  `podcast.destination_path`, `podcast.reason`, and `podcast.dry_run`. Service
  resource attributes are `service.name=podcast-inbox-sorter` and
  `service.version`.
- **Metrics** on `METRICS_ADDR` `/metrics`:
  - `podcast_sorter_files_processed_total{outcome="moved|duplicate|conflict|failed"}`
  - `podcast_sorter_processing_duration_seconds` (histogram)
  - `podcast_sorter_inbox_files_waiting`
  - `podcast_sorter_inbox_oldest_file_age_seconds`
  - `podcast_sorter_files_settling`
  - `podcast_sorter_bytes_moved_total`
  - `podcast_sorter_last_scan_timestamp_seconds`
  - `podcast_sorter_scan_cycles_total`
  - `podcast_sorter_health_heartbeat_timestamp_seconds`
- **Telemetry failure**: span export uses a bounded queue and short timeout;
  full queues drop telemetry. Exporter errors are logged at most once per
  minute with a suppressed count. File handling never depends on the
  collector being reachable.

## Development

```bash
go test -race ./...
go vet ./...
gofmt -w cmd internal
go build ./cmd/podcast-inbox-sorter
```

Tests run entirely against temporary directories and a fake in-memory OTLP
collector; no NAS, Samba, or external services are required.

Build the image:

```bash
docker build -t podcast-inbox-sorter:dev .
docker build --build-arg VERSION=0.1.0 -t podcast-inbox-sorter:0.1.0 .
```

### Repository layout

```
cmd/podcast-inbox-sorter/   entrypoint, healthcheck subcommand, HTTP server
internal/config/            environment parsing/validation
internal/tags/              mp3 ID3v2/ID3v1 and m4a MP4 tag extraction
internal/normalize/         Unicode/illegal-character normalization and caps
internal/template/          DEST_TEMPLATE parsing and rendering
internal/fields/            show/title/date/track fallback resolution
internal/inbox/             scanner, ignore rules, stability tracker, watcher
internal/mover/             no-overwrite rename and copy-verify fallback
internal/process/           per-file decisions, collisions, failures, dry-run
internal/observability/     trace-aware logging, Prometheus metrics, OTLP
internal/health/            heartbeat write/check
internal/app/               scheduler, workers, lifecycle, telemetry wiring
```

## Release and repository settings

- Tags follow `vMAJOR.MINOR.PATCH`. The publish workflow builds and pushes to
  `ghcr.io/tedski/podcast-inbox-sorter` with an immutable version tag, a
  `sha-<shortsha>` tag, and `latest` **only from tagged releases**, with
  provenance and SBOM attestations. A weekly scheduled rebuild pushes a fresh
  immutable rolling tag (never `latest`).
- Dependabot is configured for Go modules, the Dockerfile base image, and
  GitHub Actions, grouped for minor/patch updates.
- Recommended branch protection for `main`: require pull requests, require
  the CI lint/test check to pass, disallow force pushes and direct pushes,
  require branches to be up to date before merging. These are manual
  repository settings; grant package write permission only to the release
  job via the workflow's job-level permissions.

## License

MIT. See [LICENSE](LICENSE).
