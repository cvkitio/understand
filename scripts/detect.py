#!/usr/bin/env python3
"""
detect.py — fast local pre-filter for video-understand.

Extracts frames from a video clip (via ffmpeg), runs the chosen detector,
and prints a single JSON result to stdout:

    {"detected": true, "detector": "hog", "confidence": 0.82, "duration_ms": 567}

Called by the Go prefilter package as a subprocess. Stderr is relayed to Go logs.

Detectors
---------
hog    OpenCV HOG SVM person detector. Built-in, no model file, ~12ms/frame at 640px.
       Best for: gating obviously-empty scenes cheaply.
       Weakness: needs 640px scale; false positives at full resolution.

yolo   YOLOv8n via ONNX Runtime (~21ms/frame at 640px). Fixed 80 COCO classes.
       Best for: person/vehicle gating without open-vocabulary needs.
       Get model: python3 -c "from ultralytics import YOLO; YOLO('yolov8n.pt').export(format='onnx')"

yoloe  YOLOE-11 with open-vocabulary text prompts via CLIP (~100ms/frame).
       Detects arbitrary concepts: "person not wearing hi-vis", "hard hat", "fire".
       Best for: replacing or heavily reducing Gemini calls on well-defined rules.
       Needs: pip install ultralytics git+https://github.com/openai/CLIP.git
       Use --classes to set the text prompts (comma-separated).
       Model: yoloe-11s-seg.pt (small) or yoloe-11l-seg.pt (large).
"""

import argparse
import json
import os
import subprocess
import sys
import tempfile
import time
import glob

import cv2
import numpy as np


PERSON_COCO_CLASS = 0  # COCO class index for "person" in YOLOv8


def extract_frames(video_path: str, fps: int, scale_width: int, tmpdir: str) -> list[str]:
    """Use ffmpeg to extract frames at the given fps and width."""
    pattern = os.path.join(tmpdir, "frame_%04d.jpg")
    cmd = [
        "ffmpeg", "-y", "-hide_banner", "-loglevel", "warning",
        "-i", video_path,
        "-vf", f"fps={fps},scale={scale_width}:-1",
        pattern,
    ]
    subprocess.run(cmd, check=True)
    return sorted(glob.glob(os.path.join(tmpdir, "frame_*.jpg")))


def detect_hog(frames: list[str], confidence: float) -> tuple[bool, float]:
    """Run OpenCV HOG person detector. Returns (detected, max_confidence)."""
    hog = cv2.HOGDescriptor()
    hog.setSVMDetector(cv2.HOGDescriptor_getDefaultPeopleDetector())

    max_weight = 0.0
    for f in frames:
        img = cv2.imread(f)
        if img is None:
            continue
        rects, weights = hog.detectMultiScale(
            img, winStride=(8, 8), padding=(4, 4), scale=1.05,
        )
        if len(weights):
            pos_weights = [float(w[0]) for w in weights if w[0] > 0]
            if pos_weights:
                normalised = min(max(pos_weights) / 1.5, 1.0)
                max_weight = max(max_weight, normalised)

    detected = max_weight >= confidence
    return detected, max_weight


def detect_yolo(frames: list[str], model_path: str, confidence: float) -> tuple[bool, float]:
    """Run YOLOv8n ONNX via onnxruntime. Returns (detected, max_confidence)."""
    try:
        import onnxruntime as ort
    except ImportError:
        print("onnxruntime not installed. Run: pip install onnxruntime", file=sys.stderr)
        sys.exit(1)

    sess = ort.InferenceSession(model_path, providers=["CPUExecutionProvider"])
    input_name = sess.get_inputs()[0].name

    max_conf = 0.0
    for f in frames:
        img = cv2.imread(f)
        if img is None:
            continue
        rgb = cv2.cvtColor(img, cv2.COLOR_BGR2RGB)
        resized = cv2.resize(rgb, (640, 640))
        inp = (resized.astype(np.float32) / 255.0).transpose(2, 0, 1)[None]
        out = sess.run(None, {input_name: inp})[0]  # (1, 84, 8400)
        person_scores = out[0][4 + PERSON_COCO_CLASS]
        frame_max = float(np.max(person_scores))
        max_conf = max(max_conf, frame_max)

    detected = max_conf >= confidence
    return detected, max_conf


def detect_yoloe(frames: list[str], model_path: str, classes: list[str], confidence: float) -> tuple[bool, float, list[str]]:
    """
    Run YOLOE open-vocabulary detection with text prompts.
    Returns (detected, max_confidence, matched_classes).

    YOLOE uses CLIP text embeddings, so classes can be arbitrary text:
      "person", "person not wearing hi-vis vest", "hard hat", "fire"
    """
    try:
        from ultralytics import YOLOE
    except ImportError:
        print("ultralytics not installed. Run: pip install ultralytics", file=sys.stderr)
        sys.exit(1)

    model = YOLOE(model_path)
    model.set_classes(classes, model.get_text_pe(classes))

    max_conf = 0.0
    matched = []

    results = model(frames, verbose=False, conf=confidence)
    for r in results:
        if r.boxes is None:
            continue
        for box in r.boxes:
            conf = float(box.conf[0])
            cls_name = classes[int(box.cls[0])]
            if conf > max_conf:
                max_conf = conf
            if cls_name not in matched:
                matched.append(cls_name)

    detected = max_conf >= confidence
    return detected, max_conf, matched


def main() -> None:
    parser = argparse.ArgumentParser(description="Fast local person pre-filter")
    parser.add_argument("--detector", required=True, choices=["hog", "yolo", "yoloe"])
    parser.add_argument("--video", required=True)
    parser.add_argument("--fps", type=int, default=1)
    parser.add_argument("--scale-width", type=int, default=640)
    parser.add_argument("--confidence", type=float, default=0.35)
    parser.add_argument("--model", default="", help="Path to model file (yolo/yoloe)")
    parser.add_argument(
        "--classes",
        default="person",
        help="Comma-separated text prompts for yoloe (e.g. 'person,vehicle,person not wearing hi-vis')",
    )
    args = parser.parse_args()

    t_start = time.perf_counter()

    with tempfile.TemporaryDirectory(prefix="vu-prefilter-") as tmpdir:
        try:
            frames = extract_frames(args.video, args.fps, args.scale_width, tmpdir)
        except subprocess.CalledProcessError as e:
            print(f"ffmpeg failed: {e}", file=sys.stderr)
            sys.exit(1)

        if not frames:
            result = {"detected": False, "detector": args.detector,
                      "confidence": 0.0, "duration_ms": 0, "classes": []}
            print(json.dumps(result))
            return

        matched_classes = []

        if args.detector == "hog":
            detected, conf = detect_hog(frames, args.confidence)

        elif args.detector == "yolo":
            if not args.model:
                print("--model required for yolo detector", file=sys.stderr)
                sys.exit(1)
            detected, conf = detect_yolo(frames, args.model, args.confidence)

        elif args.detector == "yoloe":
            if not args.model:
                print("--model required for yoloe detector", file=sys.stderr)
                sys.exit(1)
            classes = [c.strip() for c in args.classes.split(",") if c.strip()]
            detected, conf, matched_classes = detect_yoloe(frames, args.model, classes, args.confidence)

        else:
            print(f"Unknown detector: {args.detector}", file=sys.stderr)
            sys.exit(1)

    duration_ms = int((time.perf_counter() - t_start) * 1000)
    result = {
        "detected": detected,
        "detector": args.detector,
        "confidence": round(conf, 4),
        "duration_ms": duration_ms,
        "classes": matched_classes,
    }
    print(json.dumps(result))


if __name__ == "__main__":
    main()
