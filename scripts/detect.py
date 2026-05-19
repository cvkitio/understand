#!/usr/bin/env python3
"""
detect.py — fast local pre-filter for video-understand.

Two modes:
  One-shot:  python3 detect.py --detector hog --video clip.ts
             Prints one JSON result to stdout and exits.

  Sidecar:   python3 detect.py --detector yoloe --model model.pt --serve /tmp/vu.sock
             Loads model once, listens on a Unix socket.
             Go side dials the socket, sends one JSON line per clip, reads one JSON line back.
             Sidecar request:  {"video": "/path/clip.ts", "fps": 1, "scale_width": 640, "confidence": 0.35}
             Sidecar response: {"detected": true, "detector": "yoloe", "confidence": 0.82,
                                "duration_ms": 120, "classes": ["person"]}

Detectors
---------
hog    OpenCV HOG SVM person detector. Built-in, no model file.
       ~4ms/frame at 640px on Apple M-series.

yolo   YOLOv8n via ONNX Runtime. Fixed 80 COCO classes.
       --model yolov8n.onnx

yoloe  YOLOE-11 with open-vocabulary text prompts via CLIP.
       --model yoloe-11s-seg.pt --classes "person,person not wearing hi-vis vest"
       Automatically uses MPS (Apple Silicon) if available.
       ~12ms/frame on MPS, ~54ms/frame on CPU.
"""

import argparse
import glob
import json
import os
import signal
import subprocess
import sys
import tempfile
import time

import cv2
import numpy as np


PERSON_COCO_CLASS = 0


# ── frame extraction ──────────────────────────────────────────────────────────

def extract_frames(video_path: str, fps: int, scale_width: int, tmpdir: str) -> list[str]:
    pattern = os.path.join(tmpdir, "frame_%04d.jpg")
    subprocess.run(
        [
            "ffmpeg", "-y", "-hide_banner", "-loglevel", "warning",
            "-i", video_path,
            "-vf", f"fps={fps},scale={scale_width}:-1",
            pattern,
        ],
        check=True,
    )
    return sorted(glob.glob(os.path.join(tmpdir, "frame_*.jpg")))


# ── detector state (loaded once in sidecar mode) ──────────────────────────────

class DetectorState:
    """Holds a loaded model/detector ready for repeated inference."""

    def __init__(self, detector: str):
        self.detector = detector
        # HOG
        self.hog = None
        # YOLO (ONNX)
        self.ort_session = None
        # YOLOE
        self.yoloe_model = None
        self.classes: list[str] = []
        self.device: str = "cpu"


def load_state(detector: str, model_path: str, classes_str: str) -> DetectorState:
    """Load model into memory. Called once at startup in sidecar mode."""
    state = DetectorState(detector)

    if detector == "hog":
        state.hog = cv2.HOGDescriptor()
        state.hog.setSVMDetector(cv2.HOGDescriptor_getDefaultPeopleDetector())
        print(f"[detect.py] HOG loaded", file=sys.stderr, flush=True)

    elif detector == "yolo":
        try:
            import onnxruntime as ort
        except ImportError:
            print("onnxruntime not installed: pip install onnxruntime", file=sys.stderr)
            sys.exit(1)
        state.ort_session = ort.InferenceSession(
            model_path, providers=["CPUExecutionProvider"]
        )
        print(f"[detect.py] YOLOv8n ONNX loaded: {model_path}", file=sys.stderr, flush=True)

    elif detector == "yoloe":
        try:
            from ultralytics import YOLOE
            import torch
        except ImportError:
            print("ultralytics not installed: pip install ultralytics", file=sys.stderr)
            sys.exit(1)

        state.classes = [c.strip() for c in classes_str.split(",") if c.strip()]
        model = YOLOE(model_path)

        # Compute text embeddings; cast to float32 (MPS doesn't support float64).
        text_pe = model.get_text_pe(state.classes)
        if isinstance(text_pe, torch.Tensor):
            text_pe = text_pe.float()
        model.set_classes(state.classes, text_pe)

        # Use MPS on Apple Silicon if available — 4.5× faster than CPU.
        if torch.backends.mps.is_available():
            try:
                model.to("mps")
                state.device = "mps"
            except Exception as e:
                print(f"[detect.py] MPS unavailable ({e}), using CPU", file=sys.stderr)
                state.device = "cpu"

        state.yoloe_model = model
        print(
            f"[detect.py] YOLOE loaded: {model_path} device={state.device} classes={state.classes}",
            file=sys.stderr,
            flush=True,
        )

    return state


# ── per-detector inference (operates on already-extracted frame paths) ────────

def infer_hog(state: DetectorState, frames: list[str], confidence: float) -> tuple[bool, float, list[str]]:
    max_weight = 0.0
    for f in frames:
        img = cv2.imread(f)
        if img is None:
            continue
        _, weights = state.hog.detectMultiScale(img, winStride=(8, 8), padding=(4, 4), scale=1.05)
        if len(weights):
            pos = [float(w[0]) for w in weights if w[0] > 0]
            if pos:
                normalised = min(max(pos) / 1.5, 1.0)
                max_weight = max(max_weight, normalised)
    return max_weight >= confidence, max_weight, []


def infer_yolo(state: DetectorState, frames: list[str], confidence: float) -> tuple[bool, float, list[str]]:
    input_name = state.ort_session.get_inputs()[0].name
    max_conf = 0.0
    for f in frames:
        img = cv2.imread(f)
        if img is None:
            continue
        rgb = cv2.cvtColor(img, cv2.COLOR_BGR2RGB)
        resized = cv2.resize(rgb, (640, 640))
        inp = (resized.astype(np.float32) / 255.0).transpose(2, 0, 1)[None]
        out = state.ort_session.run(None, {input_name: inp})[0]
        person_scores = out[0][4 + PERSON_COCO_CLASS]
        max_conf = max(max_conf, float(np.max(person_scores)))
    return max_conf >= confidence, max_conf, []


def infer_yoloe(state: DetectorState, frames: list[str], confidence: float) -> tuple[bool, float, list[str]]:
    max_conf = 0.0
    matched: list[str] = []
    results = state.yoloe_model(frames, verbose=False, conf=confidence)
    for r in results:
        if r.boxes is None:
            continue
        for box in r.boxes:
            c = float(box.conf[0])
            cls_name = state.classes[int(box.cls[0])]
            if c > max_conf:
                max_conf = c
            if cls_name not in matched:
                matched.append(cls_name)
    return max_conf >= confidence, max_conf, matched


def run_inference(state: DetectorState, video: str, fps: int, scale_width: int, confidence: float) -> dict:
    t0 = time.perf_counter()
    result = {
        "detected": False,
        "detector": state.detector,
        "confidence": 0.0,
        "duration_ms": 0,
        "classes": [],
    }

    with tempfile.TemporaryDirectory(prefix="vu-prefilter-") as tmpdir:
        try:
            frames = extract_frames(video, fps, scale_width, tmpdir)
        except subprocess.CalledProcessError as e:
            result["error"] = f"ffmpeg failed: {e}"
            return result

        if not frames:
            return result

        if state.detector == "hog":
            det, conf, cls = infer_hog(state, frames, confidence)
        elif state.detector == "yolo":
            det, conf, cls = infer_yolo(state, frames, confidence)
        elif state.detector == "yoloe":
            det, conf, cls = infer_yoloe(state, frames, confidence)
        else:
            result["error"] = f"unknown detector: {state.detector}"
            return result

    result["detected"] = det
    result["confidence"] = round(conf, 4)
    result["classes"] = cls
    result["duration_ms"] = int((time.perf_counter() - t0) * 1000)
    return result


# ── sidecar server ────────────────────────────────────────────────────────────

def serve(args) -> None:
    """
    Unix socket server mode.
    Loads model once, then handles one request per connection until SIGTERM.
    Each request is a JSON line; each response is a JSON line.
    """
    import socket as sock_mod

    state = load_state(args.detector, args.model, args.classes)

    # Remove stale socket from a previous crash.
    try:
        os.unlink(args.serve)
    except FileNotFoundError:
        pass

    srv = sock_mod.socket(sock_mod.AF_UNIX, sock_mod.SOCK_STREAM)
    srv.setsockopt(sock_mod.SOL_SOCKET, sock_mod.SO_REUSEADDR, 1)
    srv.bind(args.serve)
    srv.listen(8)

    def _shutdown(signum, frame):
        srv.close()
        try:
            os.unlink(args.serve)
        except FileNotFoundError:
            pass
        sys.exit(0)

    signal.signal(signal.SIGTERM, _shutdown)
    signal.signal(signal.SIGINT, _shutdown)

    # Signal readiness — Go polls for the socket file to appear.
    print(f"[detect.py] sidecar listening on {args.serve}", file=sys.stderr, flush=True)

    while True:
        try:
            conn, _ = srv.accept()
        except OSError:
            break

        response = {}
        try:
            line = conn.makefile("r").readline()
            if not line.strip():
                conn.close()
                continue
            req = json.loads(line)
            fps = int(req.get("fps", args.fps))
            scale_width = int(req.get("scale_width", args.scale_width))
            confidence = float(req.get("confidence", args.confidence))
            response = run_inference(state, req["video"], fps, scale_width, confidence)
        except Exception as e:
            print(f"[detect.py] request error: {e}", file=sys.stderr, flush=True)
            response = {
                "detected": False,
                "detector": args.detector,
                "confidence": 0.0,
                "duration_ms": 0,
                "classes": [],
                "error": str(e),
            }
        finally:
            try:
                conn.sendall((json.dumps(response) + "\n").encode())
            except Exception:
                pass
            conn.close()


# ── one-shot mode ─────────────────────────────────────────────────────────────

def oneshot(args) -> None:
    state = load_state(args.detector, args.model, args.classes)
    result = run_inference(state, args.video, args.fps, args.scale_width, args.confidence)
    print(json.dumps(result))


# ── CLI ───────────────────────────────────────────────────────────────────────

def main() -> None:
    parser = argparse.ArgumentParser(description="Fast local video pre-filter")
    parser.add_argument("--detector", required=True, choices=["hog", "yolo", "yoloe"])
    parser.add_argument("--model", default="", help="Path to model file (yolo/yoloe)")
    parser.add_argument(
        "--classes",
        default="person",
        help="Comma-separated text prompts for yoloe",
    )
    parser.add_argument("--fps", type=int, default=1)
    parser.add_argument("--scale-width", dest="scale_width", type=int, default=640)
    parser.add_argument("--confidence", type=float, default=0.35)

    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--video", help="One-shot: path to video clip")
    mode.add_argument("--serve", metavar="SOCKET", help="Sidecar: Unix socket path to listen on")

    args = parser.parse_args()

    if args.serve:
        serve(args)
    else:
        oneshot(args)


if __name__ == "__main__":
    main()
