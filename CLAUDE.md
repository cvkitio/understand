# CLAUDE.md — video-understand

## What this is

An HTTP service that accepts video clips (direct upload or S3 URL) and runs configurable detection against them. Initial back-end is Google Gemini; the analyzer interface is pluggable for YOLO, OpenCV, or CUDA-accelerated models.

Part of the cvkitio platform. Fits after the `emd` (edge-motion-detector) clip recorder as a Stage-2 analysis layer.

## Repository layout

```
cmd/
  server/        # HTTP server binary
  check-feed/    # CLI for PoC camera testing
internal/
  api/           # HTTP handlers and API key middleware
  analyzer/      # Pluggable analyzer interface + registry
    gemini/      # Gemini File API implementation
    yolo/        # Stub for Python sidecar (not yet implemented)
  config/        # Feed, server, and rules config loading (YAML + env overrides)
  mqtt/          # MQTT subscriber (Eclipse Paho) + ClipEvent parser
  rules/         # Rule engine: cron-window scheduling + detection evaluation
  notifier/      # Datadog Events API publisher
  storage/       # S3 download helper
configs/
  feeds.yaml     # Feed definitions (analyzer + detection types per feed)
  rules.yaml     # Camera → rule mappings (MQTT triggers + Datadog actions)
  server.yaml    # Server defaults (use env vars for secrets)
SPEC.md          # Full architecture spec
```

## Event flow (MQTT → rule engine → Datadog)

```
emd clips a video
    → publishes to MQTT: emd/{instance}/cameras/{cam_id}/clip
        → video-understand subscribes (emd/+/cameras/+/clip)
            → looks up camera in rules.yaml
            → checks which rules are active now (cron schedule)
            → runs Gemini analysis for all needed detection types (one API call)
            → evaluates rule conditions (detected / not_detected)
            → if rule matches → POST to Datadog Events API
```

## Building

```bash
make build          # builds both binaries into bin/
make run            # builds and runs with defaults
```

Required env vars at runtime:
- `VU_API_KEY` — shared API key for all requests
- `GOOGLE_API_KEY` — Gemini API key

## Running the PoC camera check

Start the server, then in another terminal:

```bash
# Analyze all clips in a directory against the "camera_front_door" feed
make poc-check DIR=/var/clips/2026-05-19 FEED=camera_front_door

# Or directly:
./bin/check-feed -server http://localhost:18080 -key $VU_API_KEY \
  -feed camera_front_door -v /path/to/clips/
```

## Adding a new analyzer

1. Create a package under `internal/analyzer/<name>/` implementing the `analyzer.Analyzer` interface (two methods: `Name() string`, `Analyze(ctx, req) (*AnalysisResult, error)`).
2. Register it in `cmd/server/main.go`: `analyzer.Register(myanalyzer.New())`.
3. Add a feed in `configs/feeds.yaml` that sets `analyzer: <name>`.

## Key invariants

- Temp files are always cleaned up after each request (defer in handler).
- Gemini File API uploads are always deleted after analysis (defer in gemini.go).
- The analyzer interface is the only coupling between the API layer and any model back-end.
- Config uses 12-factor env overrides; never put secrets in YAML.

## Port note

Port 8080 is often occupied by kubectl port-forwards in this workspace. Use `VU_LISTEN_ADDR=:18080` for local dev.
