# video-understand — Service Specification

Status: Draft  
Last updated: 2026-05-19

---

## 1. Problem

The edge motion detector (`emd`) cuts clips reliably but the Stage-2 validation pipeline needs to understand *what is in the clip* — not just that bytes moved. Clips are small H.264/H.265 files already on disk (or in S3). We need a service that accepts them, applies configurable per-feed detection rules, and returns structured results.

The first target is person detection on existing camera feeds. The architecture must stay flexible: early iterations use Gemini for zero-shot description; later iterations will plug in local YOLO inference, OpenCV feature extraction, or CUDA-accelerated models without changing the API contract.

---

## 2. Goals

1. Accept video clips via HTTP POST (direct file upload) or S3 URL reference.
2. Protect all endpoints with an API key (bearer header).
3. Support per-feed configuration that declares which detection types to run and which analyzer back-end to use.
4. Initial analyzer: Gemini (1.5 Flash / 2.0 Flash) — zero-shot via the File API.
5. Pluggable analyzer interface so YOLO, OpenCV, CUDA-based detectors can be registered without API contract changes.
6. Return structured detection results (detected bool, confidence float, description string per type).
7. Fit the existing cvkitio deployment model: Go binary, single config file, runs as a systemd service or container.

---

## 3. Non-goals (v1)

- Real-time streaming analysis (per-frame, not per-clip).
- Multi-tenant key management (one shared key per deployment is fine for now).
- Fine-tuning or model training.
- On-device GPU inference at the edge (v2 concern).

---

## 4. API

### Authentication

All requests must carry:

```
X-API-Key: <key>
```

Returns `401 Unauthorized` if missing or incorrect.

---

### POST /v1/analyze

Submit a clip for analysis against a named feed's detection config.

**Request — file upload:**
```
Content-Type: multipart/form-data

feed_id   (string, required)  — which feed config to apply
video     (file, required*)   — the video file bytes
```

**Request — S3 URL:**
```json
Content-Type: application/json

{
  "feed_id": "camera_front_door",
  "s3_url": "s3://mybucket/clips/2026-05-19/clip_0001.ts"
}
```

S3 URLs are resolved using standard AWS credential chain (env vars → EC2 instance role).

**Response 200:**
```json
{
  "feed_id": "camera_front_door",
  "analyzer": "gemini-2.0-flash",
  "duration_ms": 1843,
  "detections": [
    {
      "type": "person",
      "detected": true,
      "confidence": 0.92,
      "description": "A person in dark clothing walks past the entrance at approximately 0:03."
    }
  ],
  "raw_description": "The video is approximately 8 seconds long and shows..."
}
```

**Response 400:** Malformed request (missing feed_id, unrecognised feed, bad S3 URL).  
**Response 413:** Video file exceeds configured size limit (default 100 MB).  
**Response 422:** Analyzer back-end rejected the file (unsupported codec, corrupt file).  
**Response 503:** Analyzer back-end temporarily unavailable.

---

### GET /v1/feeds

List all configured feeds.

**Response 200:**
```json
{
  "feeds": [
    {
      "id": "camera_front_door",
      "name": "Front Door Camera",
      "analyzer": "gemini",
      "detections": ["person", "vehicle"]
    }
  ]
}
```

---

### GET /v1/health

Returns `{"status": "ok"}` with 200. No auth required.

---

## 5. Feed Configuration

Feeds are declared in a YAML config file (default: `configs/feeds.yaml`).

```yaml
feeds:
  - id: camera_front_door
    name: "Front Door Camera"
    analyzer: gemini                 # which back-end to use
    analyzer_options:
      model: gemini-2.0-flash-exp    # override model per-feed
    detections:
      - type: person
        prompt: "Is there a person visible anywhere in this video? Answer yes or no, then give a one-sentence description if yes."
      - type: vehicle
        prompt: "Is there a vehicle visible anywhere in this video? Answer yes or no."

  - id: camera_parking
    name: "Parking Lot"
    analyzer: gemini
    detections:
      - type: vehicle
      - type: person

  - id: camera_entrance_yolo
    name: "Entrance (YOLO)"
    analyzer: yolo                   # future: local YOLO inference
    analyzer_options:
      model_path: /models/yolov8n.pt
      confidence_threshold: 0.5
    detections:
      - type: person
      - type: car
```

Detection types that don't supply a `prompt` fall back to a built-in prompt template for that type.

---

## 6. Architecture

```
              ┌─────────────────────────────────────────┐
              │           video-understand              │
              │                                         │
  HTTP POST   │  ┌──────────┐    ┌──────────────────┐  │
  (file/S3)──▶│  │  API     │───▶│  AnalyzerRouter   │  │
              │  │  Handler │    │  (picks by feed)  │  │
              │  └──────────┘    └────────┬─────────┘  │
              │                          │              │
              │            ┌─────────────┼──────────┐   │
              │            ▼             ▼          ▼   │
              │        ┌───────┐  ┌──────────┐  ┌──────┐│
              │        │Gemini │  │  YOLO    │  │OpenCV││
              │        │Analyzer  │ (Python  │  │/CUDA ││
              │        │       │  │sidecar)  │  │stub) ││
              │        └───────┘  └──────────┘  └──────┘│
              │                                         │
              │  ┌──────────┐   ┌──────────────────┐   │
              │  │ S3 fetch │   │ Temp file manager │   │
              │  └──────────┘   └──────────────────┘   │
              └─────────────────────────────────────────┘
```

### Analyzer Interface (Go)

```go
type DetectionRequest struct {
    FeedID    string
    VideoPath string    // local temp path
    Detections []DetectionConfig
    Options   map[string]any
}

type DetectionResult struct {
    Type        string
    Detected    bool
    Confidence  float64
    Description string
}

type AnalysisResult struct {
    FeedID         string
    Analyzer       string
    DurationMS     int64
    Detections     []DetectionResult
    RawDescription string
}

type Analyzer interface {
    Name() string
    Analyze(ctx context.Context, req DetectionRequest) (*AnalysisResult, error)
}
```

New analyzers register themselves at startup:
```go
analyzer.Register("gemini", gemini.New(cfg))
analyzer.Register("yolo", yolo.New(cfg))
```

---

## 7. Language/Runtime Strategy

| Concern | Technology | Rationale |
|---|---|---|
| HTTP service, routing, S3 | **Go** | Matches existing stack; fast, small binary |
| Video file I/O, temp management | **Go** | Straightforward |
| Gemini API | **Go** (`google/generative-ai-go`) | First-class SDK |
| YOLO / PyTorch inference | **Python subprocess** | YOLO's Python API is most mature; isolates heavy deps from Go binary |
| OpenCV pixel operations | **Go/cgo** (`gocv.io/x/gocv`) | Binding to libopencv; same pattern as emd C integration |
| CUDA acceleration | **Go/cgo** or **C11** | Custom C kernels called via cgo, same as emd pattern |

The Python sidecar for YOLO communicates over a local Unix socket (newline-delimited JSON). The Go service spawns it on startup if a YOLO feed is configured, and health-checks it. This keeps the Go binary deployable without Python on machines that only use Gemini.

---

## 8. Deployment

```
/etc/video-understand/
    config.yaml          # server config (listen addr, API key, etc.)
    feeds.yaml           # feed definitions

/var/lib/video-understand/
    tmp/                 # temp video files (auto-cleaned)
```

Environment variables override config file values (12-factor):
- `VU_API_KEY`
- `GOOGLE_API_KEY` (for Gemini)
- `AWS_*` (standard AWS SDK vars for S3)
- `VU_LISTEN_ADDR` (default `:8080`)
- `VU_MAX_UPLOAD_MB` (default `100`)

---

## 9. PoC Scope

The PoC implements:
1. Go HTTP server with the full `/v1/analyze` and `/v1/feeds` endpoints.
2. Gemini analyzer only (no YOLO).
3. S3 URL support + direct file upload.
4. `cmd/check-feed` — a CLI tool that reads a directory of clip files (or a single file), submits them to the service, and prints a table of results. This is the camera integration test.

YOLO sidecar, OpenCV, and CUDA are specced but stubbed with a `NotImplemented` error in the PoC.
