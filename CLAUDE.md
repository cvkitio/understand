# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

Stage-2 video analysis for the cvkitio platform. Sits after `emd` (edge-motion-detector): receives MQTT clip events, runs a fast local pre-filter, then calls Gemini for zero-shot detection. Results are shipped to a local LGTM stack (Loki + Prometheus Pushgateway → Grafana).

## Building and running

```bash
make build          # compiles bin/video-understand and bin/check-feed
make run            # builds and runs server with configs/server.yaml + feeds.yaml
go build ./...      # verify no compile errors
go vet ./...        # static analysis
```

Required env vars:
- `VU_API_KEY` — HTTP API key for all requests
- `GOOGLE_API_KEY` — Gemini API key

Port 8080 is often taken by kubectl. Use `VU_LISTEN_ADDR=:18080` for local dev.

## PoC batch check

```bash
# Start server, then in a second terminal:
./bin/check-feed -server http://localhost:18080 -key $VU_API_KEY \
  -feed camera_front_door -v /path/to/clips/

# Or via Make:
make poc-check DIR=/path/to/clips FEED=camera_front_door
```

## Local LGTM stack (Grafana dashboard)

```bash
cd docker/lgtm
docker compose up -d
# Grafana → http://localhost:3001  (admin/admin)
# Loki    → http://localhost:3100
# Pushgateway → http://localhost:9091
```

The detection dashboard is auto-provisioned from `docker/grafana/provisioning/`.

## Architecture: event flow

```
emd records clip → MQTT emd/+/cameras/+/clip
  → mqtt.Subscriber receives ClipEvent{CamID, Path, EventID}
  → rules.Engine.Evaluate()
      → activeRules(): cron expression used as time-window
            check: Next(now-60s) ≤ now  →  rule is active this minute
      → prefilter.Run(): Python subprocess (scripts/detect.py)
            detectors: hog (OpenCV HOG SVM) | yolo (YOLOv8n ONNX) | yoloe (open-vocab)
            fail-open: error → fall through to Gemini
      → analyzer.Get("gemini").Analyze(): one Gemini call for all needed detection types
      → rule condition check: "detected" | "not_detected" per detection type
      → FireFunc → notifier.LGTMNotifier
            → LokiNotifier: POST /loki/api/v1/push (stream labels: job, camera, rule, level)
            → PrometheusNotifier: POST pushgateway/metrics/job/{job}/camera/{cam}/rule/{rule}
                  metric: video_understand_detection_total{camera,rule,type,level}
```

## Key design decisions

**Cron as time-window**: standard cron fires at a point in time. The engine treats `* 6-22 * * 1-5` as "is it currently within this window?" by checking `Next(now-60s) ≤ now`. One cron fire per minute maps naturally.

**Single Gemini call**: `neededDetections()` deduplicates detection types across all active rules. One API call regardless of how many rules are active.

**Pre-filter is a Python subprocess**: avoids cgo/pkg-config complexity for OpenCV. `scripts/detect.py` is resolved next to the binary at runtime, or via `scripts/` in dev.

**Analyzer registry**: `analyzer.Register()` / `analyzer.Get()` — analyzers are registered in `main.go` and looked up by name. The rule engine currently hardcodes `"gemini"` (TODO: read from feed config).

## Adding a new analyzer

1. Create `internal/analyzer/<name>/` implementing `analyzer.Analyzer` (`Name() string`, `Analyze(ctx, req) (*AnalysisResult, error)`).
2. `analyzer.Register(myanalyzer.New())` in `cmd/server/main.go`.
3. Add a feed entry in `configs/feeds.yaml` with `analyzer: <name>`.

## Config files

- `configs/server.yaml` — listen addr, upload limits, paths to feeds/rules YAML
- `configs/feeds.yaml` — per-feed analyzer + detection type definitions
- `configs/rules.yaml` — MQTT broker, LGTM endpoints, prefilter settings, per-camera rules

All secrets via env vars (`VU_API_KEY`, `GOOGLE_API_KEY`); never in YAML.

## Invariants

- Temp files and Gemini File API uploads are always deleted in `defer` blocks.
- Pre-filter failure is non-fatal — the engine falls through to Gemini.
- `config.RuleAction.Type` must be `"alert"` for the LGTM notifier to handle it.
