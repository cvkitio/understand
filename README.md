# video-understand

Stage-2 video analysis service for the [cvkitio](https://github.com/cvkitio) platform. Receives MQTT clip events from `emd` (edge-motion-detector), runs a fast local pre-filter, then uses Google Gemini to understand what's in each clip. Fires structured alerts to a local Grafana/Loki/Prometheus stack.

## How it fits in

```
IP camera → emd (motion detection + clip recording)
               → MQTT: emd/{instance}/cameras/{cam_id}/clip
                  → video-understand (this service)
                     → pre-filter sidecar (HOG/YOLO/YOLOE — model loaded once)
                     → Gemini (zero-shot video understanding, only if pre-filter passes)
                     → LGTM stack (Loki logs + Prometheus metrics → Grafana)
```

## Quick start

```bash
export VU_API_KEY=your-api-key
export GOOGLE_API_KEY=your-gemini-key   # from aistudio.google.com

make build
make run

# Observability stack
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

Before calling Gemini, a local detector screens each clip. Avoids API calls for scenes with nothing of interest.

The pre-filter runs as a **persistent sidecar process** (`scripts/detect.py --serve`). The model loads once at server startup and stays in memory. Go dials a Unix socket per clip — no Python startup cost on the hot path.

If the sidecar fails to start, the server falls back to spawning a subprocess per clip automatically.

### Detectors

| Detector | Per-frame (CPU) | Per-frame (MPS) | Notes |
|---|---|---|---|
| `hog` | ~4ms | — | OpenCV HOG SVM, no model file. Good for obvious empty/occupied scenes. |
| `yolo` | ~21ms | — | YOLOv8n ONNX Runtime. Fixed 80 COCO classes. Needs `yolov8n.onnx`. |
| `yoloe` | ~54ms | ~12ms | Open-vocabulary via CLIP. Matches arbitrary text prompts — "person not wearing hi-vis vest", "hard hat", "fire". Auto-selects MPS on Apple Silicon. |
| `none` | — | — | Disabled; every clip goes to Gemini. |

MPS figures are on Apple M-series hardware. YOLOE on MPS is 4.5× faster than CPU.

### YOLOE setup

```bash
pip3 install ultralytics git+https://github.com/openai/CLIP.git
```

Configure in `rules.yaml`:
```yaml
prefilter:
  detector: yoloe
  model_path: /path/to/yoloe-11s-seg.pt
  classes: "person,person not wearing hi-vis vest,vehicle"
```

### ONNX export (Go-native inference, no Python at runtime)

For deployment without Python, the CLIP text embeddings can be baked into the ONNX graph at export time. The resulting model runs with ONNX Runtime alone:

```bash
python3 scripts/export_yoloe_onnx.py \
  --model yoloe-11s-seg.pt \
  --classes "person,person not wearing hi-vis vest,vehicle" \
  --output yoloe_baked.onnx

# Verify
python3 scripts/export_yoloe_onnx.py --verify yoloe_baked.onnx --image frame.jpg
```

The baked model accepts a single `(1, 3, 640, 640)` float32 image input — no text input, no CLIP dependency. Classes are fixed at export time; to change prompts, re-export. Go inference via [`onnxruntime_go`](https://github.com/yalue/onnxruntime_go) links against `libonnxruntime` and needs no Python on the host.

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

- **Loki** — structured log per alert event (stream labels: job, camera, rule, level)
- **Prometheus Pushgateway** — counter `video_understand_detection_total{camera,rule,type,level}`
- **Grafana** (`:3001`) — pre-provisioned dashboard: detection timeline, per-camera breakdown, log tail

```bash
cd docker/lgtm && docker compose up -d
```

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
