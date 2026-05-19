#!/usr/bin/env bash
# grab-and-check.sh — PoC script that:
#   1. Grabs a short clip from a camera RTSP stream (or uses an existing file)
#   2. Sends it to the video-understand service for person detection
#
# Usage:
#   export VU_API_KEY=yourkey
#   export GOOGLE_API_KEY=yourkey
#   ./scripts/grab-and-check.sh [rtsp-url] [duration-seconds]
#
# Examples:
#   ./scripts/grab-and-check.sh rtsp://root:pass@192.168.1.7/axis-media/media.amp 10
#   ./scripts/grab-and-check.sh /path/to/existing/clip.ts
#   ./scripts/grab-and-check.sh   # uses default camera from emd config

set -euo pipefail

SERVER="${VU_SERVER:-http://localhost:18080}"
API_KEY="${VU_API_KEY:-}"
FEED="${VU_FEED:-test}"
DURATION="${2:-10}"
TMPDIR="${TMPDIR:-/tmp}"

if [[ -z "$API_KEY" ]]; then
  echo "ERROR: VU_API_KEY must be set"
  exit 1
fi

# Determine video source.
INPUT="${1:-}"
CLIP_PATH=""
CLEANUP=false

if [[ -z "$INPUT" ]]; then
  # Default: use the Tapo camera from worker config (reachable on local network).
  INPUT="rtsp://user:pass@camera-ip:554/stream1"
fi

if [[ "$INPUT" == rtsp://* ]]; then
  # Grab a clip from the RTSP stream.
  CLIP_PATH="${TMPDIR}/vu-poc-$(date +%s).ts"
  echo "Capturing ${DURATION}s from ${INPUT} → ${CLIP_PATH}"
  ffmpeg -y -hide_banner -loglevel warning \
    -rtsp_transport tcp \
    -i "$INPUT" \
    -t "$DURATION" \
    -c copy \
    "$CLIP_PATH"
  CLEANUP=true
else
  # Use the provided local file.
  CLIP_PATH="$INPUT"
fi

if [[ ! -f "$CLIP_PATH" ]]; then
  echo "ERROR: clip not found at $CLIP_PATH"
  exit 1
fi

SIZE=$(du -sh "$CLIP_PATH" | cut -f1)
echo "Analyzing ${CLIP_PATH} (${SIZE}) with feed=${FEED} via ${SERVER}"
echo ""

# Send to service.
RESPONSE=$(curl -sS \
  -X POST \
  -H "X-API-Key: ${API_KEY}" \
  -F "feed_id=${FEED}" \
  -F "video=@${CLIP_PATH}" \
  "${SERVER}/v1/analyze")

# Cleanup captured clip.
if [[ "$CLEANUP" == "true" ]]; then
  rm -f "$CLIP_PATH"
fi

# Pretty-print results.
echo "$RESPONSE" | python3 - <<'PYEOF'
import json, sys

data = json.load(sys.stdin)

if "error" in data:
    print(f"ERROR: {data['error']}")
    sys.exit(1)

print(f"Feed:       {data['feed_id']}")
print(f"Analyzer:   {data['analyzer']}")
print(f"Duration:   {data['duration_ms']}ms")
print()

if data.get("raw_description"):
    print(f"Description: {data['raw_description'].strip()}")
    print()

print("Detections:")
for det in data.get("detections", []):
    status = "✓ YES" if det["detected"] else "✗ no"
    conf   = f"({det['confidence']*100:.0f}%)" if det["detected"] else ""
    desc   = det.get("description", "").strip()
    line   = f"  [{det['type']:12s}] {status} {conf}"
    if desc:
        line += f"\n               {desc}"
    print(line)
PYEOF
