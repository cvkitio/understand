# video-understand

Stage-2 video analysis service for the [cvkitio](https://github.com/cvkitio) platform. Receives MQTT clip events from `emd` (edge-motion-detector), runs a fast local pre-filter, then uses Google Gemini to understand what's in each clip. Fires structured alerts to a local Grafana/Loki/Prometheus stack.

## How it fits in

```
IP camera → emd (motion detection + clip recording)
               → MQTT: emd/{instance}/cameras/{cam_id}/clip
                  → video-understand (this service)
                     → pre-filter (HOG/YOLO/YOLOE, local, fast)
                     → Gemini (zero-shot video understanding)
                     → LGTM stack (Loki logs + Prometheus metrics → Grafana)
```

## Quick start

```bash
# Dependencies
export VU_API_KEY=your-api-key
export GOOGLE_API_KEY=your-gemini-key   # from aistudio.google.com

# Build and run
make build
make run

# Start the observability stack
cd docker/lgtm && docker compose up -d
# Grafana → http://localhost:3001  (admin/admin)
```

Port 8080 is often occupied by kubectl. Use `VU_LISTEN_ADDR=:18080` for local dev.

## API

All endpoints require `X-API-Key: <key>`. Health check is exempt.

### `POST /v1/analyze` — submit a clip

**File upload:**
```bash
curl -X POST http://localhost:18080/v1/analyze \
  -H "X-API-Key: $VU_API_KEY" \
  -F feed_id=camera_front_door \
  -F video=@/path/to/clip.ts
```

**S3 URL:**
```bash
curl -X POST http://localhost:18080/v1/analyze \
  -H "X-API-Key: $VU_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"feed_id":"camera_front_door","s3_url":"s3://bucket/clip.ts"}'
```

**Response:**
```json
{
  "feed_id": "camera_front_door",
  "analyzer": "gemini-2.5-flash",
  "duration_ms": 1843,
  "detections": [
    {
      "type": "person",
      "detected": true,
      "confidence": 0.92,
      "description": "One person in dark clothing near the entrance at 0:03."
    }
  ]
}
```

### `GET /v1/feeds` — list configured feeds
### `GET /v1/health` — liveness check (no auth)

## Configuration

Three YAML files under `configs/` (paths overridable via CLI flags or env):

**`feeds.yaml`** — what to detect and which analyzer to use per feed:
```yaml
feeds:
  - id: camera_front_door
    analyzer: gemini
    analyzer_options:
      model: gemini-2.5-flash
    detections:
      - type: person
        prompt: "Is there a person visible? Answer yes/no, then describe."
      - type: vehicle
```

**`rules.yaml`** — per-camera MQTT-triggered rules with cron time windows:
```yaml
mqtt:
  broker: "mqtt://127.0.0.1:1883"
  topic_pattern: "emd/+/cameras/+/clip"

lgtm:
  loki_url: "http://localhost:3100"
  pushgateway_url: "http://localhost:9091"

prefilter:
  detector: hog          # hog | yolo | yoloe | none
  sample_fps: 1
  scale_width: 640
  confidence_threshold: 0.35

cameras:
  - camera_id: axis_81_1
    feed_id: camera_front_door
    rules:
      - name: person_after_hours
        schedule: "* 22-23,0-5 * * *"    # cron window: active if now matches
        detections:
          - type: person
            condition: detected
        actions:
          - type: alert
            title: "Person after hours"
            level: warning
            tags: ["camera:axis_81_1", "site:au01"]
```

Cron expressions are treated as time-window filters: a rule is active if a cron fire would have occurred within the last 60 seconds.

**`server.yaml`** — listen address, upload limits, file paths. All sensitive values via env vars.

## Pre-filter

Before calling Gemini, a local detector screens each clip. Avoids API calls for empty frames.

| Detector | Speed (10s clip) | Notes |
|---|---|---|
| `hog` | ~600 ms | OpenCV HOG SVM, built-in, no model file needed |
| `yolo` | ~700 ms | YOLOv8n ONNX Runtime, needs `yolov8n.onnx` |
| `yoloe` | ~1 s | Open-vocabulary via CLIP text prompts — can match "person not wearing hi-vis vest" |
| `none` | — | Disabled; always calls Gemini |

Pre-filter failures are non-fatal — the engine falls through to Gemini.

For YOLOE, install deps:
```bash
pip3 install ultralytics git+https://github.com/openai/CLIP.git
```

## PoC batch check

Run detection across a directory of clips and get a results table:

```bash
./bin/check-feed \
  -server http://localhost:18080 \
  -key $VU_API_KEY \
  -feed camera_front_door \
  -v /path/to/clips/
```

## Observability

The LGTM stack in `docker/lgtm/` provides:

- **Loki** — structured log stream per alert event (labels: job, camera, rule, level)
- **Prometheus Pushgateway** — counter `video_understand_detection_total{camera,rule,type,level}`
- **Grafana** (`:3001`) — pre-provisioned dashboard with detection timeline, per-camera breakdown, log tail

Dashboard JSON lives in `docker/grafana/provisioning/dashboards/` and is auto-loaded on container start.

## Adding an analyzer

1. Implement `analyzer.Analyzer` in `internal/analyzer/<name>/` (`Name() string`, `Analyze(ctx, req) (*AnalysisResult, error)`).
2. Register in `cmd/server/main.go`: `analyzer.Register(myanalyzer.New())`.
3. Add a feed in `configs/feeds.yaml` with `analyzer: <name>`.

## Environment variables

| Variable | Description |
|---|---|
| `VU_API_KEY` | Shared API key for all HTTP requests |
| `GOOGLE_API_KEY` | Gemini API key |
| `VU_LISTEN_ADDR` | Listen address (default `:8080`) |
| `VU_MAX_UPLOAD_MB` | Upload size limit (default `100`) |
| `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` | S3 credentials (or use instance role) |
