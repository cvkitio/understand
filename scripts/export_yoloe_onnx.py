#!/usr/bin/env python3
"""
export_yoloe_onnx.py — bake CLIP text embeddings into a YOLOE ONNX model.

The idea
--------
YOLOE has two stages:
  1. CLIP text encoder  — maps your class strings to embedding vectors
  2. YOLO visual backbone — runs on each frame, uses the embeddings to score detections

The text encoder only needs to run once per class list (your prompts don't change
between clips). So we can:
  a) Pre-compute the text embeddings in Python using the full CLIP stack.
  b) Export the visual backbone to ONNX.
  c) Patch the ONNX graph so the embeddings are baked in as constants.

The result is a standalone .onnx file with no Python, no CLIP, and no ultralytics
dependency at inference time. Any ONNX Runtime binding can run it — including Go
via onnxruntime_go, or the ONNX Runtime C API directly.

Usage
-----
  python3 scripts/export_yoloe_onnx.py \
    --model  /path/to/yoloe-11s-seg.pt \
    --classes "person,person not wearing hi-vis vest,vehicle" \
    --output  yoloe_baked.onnx

  # Verify
  python3 scripts/export_yoloe_onnx.py --verify yoloe_baked.onnx --image frame.jpg

Go integration
--------------
  go get github.com/yalue/onnxruntime_go
  # See onnx_infer_example.go alongside this file for a drop-in prefilter.

Notes
-----
- The baked model accepts a single input: image tensor (1, 3, H, W) float32, normalised 0-1.
- Output is the standard YOLO detection tensor: (1, num_classes+4, num_anchors).
- Image size must match the export size (default 640×640). Resize frames before inference.
- Classes are fixed at export time. To change prompts, re-export.
"""

import argparse
import sys
import numpy as np


def export(model_path: str, classes: list[str], output: str, imgsz: int) -> None:
    try:
        import torch
        from ultralytics import YOLOE
        import onnx
        import onnx.numpy_helper
    except ImportError as e:
        print(f"Missing dependency: {e}")
        print("pip install ultralytics onnx onnxruntime")
        print("pip install git+https://github.com/openai/CLIP.git")
        sys.exit(1)

    print(f"Loading YOLOE from {model_path} ...")
    model = YOLOE(model_path)

    print(f"Computing CLIP text embeddings for: {classes}")
    text_pe = model.get_text_pe(classes)
    if isinstance(text_pe, torch.Tensor):
        text_pe = text_pe.float()
    text_pe_np = text_pe.detach().cpu().numpy().astype(np.float32)
    print(f"  text_pe shape: {text_pe_np.shape}")

    model.set_classes(classes, text_pe)

    # Export the visual backbone to ONNX.
    # ultralytics' built-in exporter handles the tracing.
    tmp_onnx = output.replace(".onnx", "_tmp.onnx")
    print(f"Exporting backbone to {tmp_onnx} (imgsz={imgsz}) ...")
    model.export(format="onnx", imgsz=imgsz, opset=17, simplify=True)

    # ultralytics writes the file next to the .pt by default — find it.
    import os, glob
    candidates = glob.glob(os.path.join(os.path.dirname(model_path), "*.onnx"))
    if not candidates:
        print("ultralytics did not produce an .onnx file — check export output above")
        sys.exit(1)
    exported = max(candidates, key=os.path.getmtime)
    print(f"Found exported ONNX: {exported}")

    # Load the ONNX graph and find the text embedding input.
    print("Patching ONNX graph: baking text embeddings as constants ...")
    m = onnx.load(exported)

    # Find the input node that carries text prompts/embeddings.
    txt_input_name = None
    for inp in m.graph.input:
        n = inp.name.lower()
        if any(k in n for k in ("txt", "text", "pe", "cls_feat", "prompt")):
            txt_input_name = inp.name
            print(f"  Found text embedding input: {inp.name}")
            break

    if txt_input_name is None:
        # Fall back: list all inputs and let the user identify the right one.
        print("Could not auto-detect text embedding input. Inputs found:")
        for inp in m.graph.input:
            shape = [d.dim_value for d in inp.type.tensor_type.shape.dim]
            print(f"  {inp.name}  shape={shape}")
        print("\nRe-run with --text-input-name <name> to specify manually.")
        sys.exit(1)

    # Add text_pe as an initializer (constant) in the graph.
    initializer = onnx.numpy_helper.from_array(text_pe_np, name=txt_input_name)
    m.graph.initializer.append(initializer)

    # Remove it from the graph inputs so ONNX Runtime doesn't expect it at inference time.
    txt_input_node = next(i for i in m.graph.input if i.name == txt_input_name)
    m.graph.input.remove(txt_input_node)

    onnx.checker.check_model(m)
    onnx.save(m, output)
    print(f"Saved baked model: {output}")
    print(f"  Classes baked in: {classes}")
    print(f"  Image input: (1, 3, {imgsz}, {imgsz}) float32, values 0-1")

    # Save class list alongside the model for inference-time decoding.
    classes_path = output.replace(".onnx", "_classes.txt")
    with open(classes_path, "w") as f:
        f.write("\n".join(classes))
    print(f"  Classes file:     {classes_path}")

    # Clean up temp file.
    if os.path.exists(tmp_onnx):
        os.remove(tmp_onnx)


def verify(onnx_path: str, image_path: str, imgsz: int) -> None:
    """Quick smoke-test: run the baked model on a single frame."""
    try:
        import onnxruntime as ort
        import cv2
    except ImportError as e:
        print(f"Missing: {e} — pip install onnxruntime opencv-python")
        sys.exit(1)

    classes_path = onnx_path.replace(".onnx", "_classes.txt")
    classes = []
    if import_ok := __import__("os").path.exists(classes_path):
        classes = open(classes_path).read().splitlines()

    print(f"Loading {onnx_path} ...")
    sess = ort.InferenceSession(onnx_path, providers=["CPUExecutionProvider"])
    inputs = [i.name for i in sess.get_inputs()]
    print(f"  Inputs: {inputs}")
    print(f"  Classes: {classes}")

    img = cv2.imread(image_path)
    rgb = cv2.cvtColor(img, cv2.COLOR_BGR2RGB)
    resized = cv2.resize(rgb, (imgsz, imgsz))
    tensor = (resized.astype(np.float32) / 255.0).transpose(2, 0, 1)[None]

    import time
    t0 = time.perf_counter()
    outputs = sess.run(None, {inputs[0]: tensor})
    ms = (time.perf_counter() - t0) * 1000
    print(f"  Inference: {ms:.1f}ms")
    print(f"  Output shape: {outputs[0].shape}")

    # Decode boxes: output is (1, num_classes+4, anchors)
    pred = outputs[0][0]  # (num_classes+4, anchors)
    boxes = pred[:4, :]   # xywh
    scores = pred[4:, :]  # per-class scores (num_classes, anchors)

    # Find best detection per class
    for ci, cls_name in enumerate(classes):
        if ci >= scores.shape[0]:
            break
        best_conf = float(scores[ci].max())
        print(f"  class={cls_name!r:40s}  best_conf={best_conf:.3f}")


def main() -> None:
    parser = argparse.ArgumentParser(description="Bake CLIP queries into YOLOE ONNX")
    sub = parser.add_subparsers(dest="cmd")

    ex = sub.add_parser("export", help="Export and bake")
    ex.add_argument("--model", required=True, help="Path to yoloe-*.pt")
    ex.add_argument("--classes", required=True, help="Comma-separated class prompts")
    ex.add_argument("--output", default="yoloe_baked.onnx")
    ex.add_argument("--imgsz", type=int, default=640)

    vf = sub.add_parser("verify", help="Smoke-test a baked model")
    vf.add_argument("onnx_path")
    vf.add_argument("--image", required=True)
    vf.add_argument("--imgsz", type=int, default=640)

    # Also support flat flags for convenience
    parser.add_argument("--model")
    parser.add_argument("--classes")
    parser.add_argument("--output", default="yoloe_baked.onnx")
    parser.add_argument("--imgsz", type=int, default=640)
    parser.add_argument("--verify", metavar="ONNX_PATH")
    parser.add_argument("--image")

    args = parser.parse_args()

    if args.verify:
        verify(args.verify, args.image, args.imgsz)
    elif args.model and args.classes:
        cls_list = [c.strip() for c in args.classes.split(",") if c.strip()]
        export(args.model, cls_list, args.output, args.imgsz)
    else:
        parser.print_help()


if __name__ == "__main__":
    main()
