// Package prefilter runs fast local detection on a clip before sending it to
// a heavyweight analyzer like Gemini. It extracts a sample of frames with
// ffmpeg and runs the configured detector on them.
//
// Supported detectors:
//   - "hog"   — OpenCV HOG person detector (no model file, CPU-only, ~600ms for a 10s clip)
//   - "yolo"  — YOLOv8n via ONNX Runtime (needs yolov8n.onnx, ~700ms for a 10s clip)
//   - "none"  — disabled; always passes through to the main analyzer
//
// The Python sidecar is invoked once per clip via exec.CommandContext.
// It writes a single JSON result to stdout:
//
//	{"detected": true, "detector": "hog", "confidence": 0.82, "duration_ms": 567}
package prefilter

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Config configures the pre-filter stage.
type Config struct {
	// Detector selects the algorithm: "hog", "yolo", "yoloe", or "none".
	Detector string `yaml:"detector"`
	// ModelPath is the path to the model file (required for "yolo" and "yoloe").
	ModelPath string `yaml:"model_path"`
	// Classes is the comma-separated list of text prompts for the yoloe detector.
	// E.g. "person,vehicle,person not wearing hi-vis vest"
	// Ignored by hog and yolo detectors.
	Classes string `yaml:"classes"`
	// SampleFPS is how many frames per second to sample from the clip. Default: 1.
	SampleFPS int `yaml:"sample_fps"`
	// ScaleWidth is the width to scale frames to before inference. Default: 640.
	ScaleWidth int `yaml:"scale_width"`
	// ConfidenceThreshold for detection. Default: 0.35.
	ConfidenceThreshold float64 `yaml:"confidence_threshold"`
}

// Result is the pre-filter verdict.
type Result struct {
	Detected   bool     `json:"detected"`
	Detector   string   `json:"detector"`
	Confidence float64  `json:"confidence"`
	DurationMS int64    `json:"duration_ms"`
	// Classes lists the text prompts that were matched (yoloe only).
	Classes    []string `json:"classes"`
}

// Run executes the pre-filter on the given video file.
// Returns (nil, nil) if the detector is "none" — the caller should treat nil as "pass through".
func Run(ctx context.Context, cfg Config, videoPath string) (*Result, error) {
	if cfg.Detector == "" || cfg.Detector == "none" {
		return nil, nil
	}

	scriptPath, err := resolveScript()
	if err != nil {
		return nil, err
	}

	fps := cfg.SampleFPS
	if fps <= 0 {
		fps = 1
	}
	scaleW := cfg.ScaleWidth
	if scaleW <= 0 {
		scaleW = 640
	}
	conf := cfg.ConfidenceThreshold
	if conf <= 0 {
		conf = 0.35
	}

	args := []string{
		scriptPath,
		"--detector", cfg.Detector,
		"--video", videoPath,
		"--fps", fmt.Sprintf("%d", fps),
		"--scale-width", fmt.Sprintf("%d", scaleW),
		"--confidence", fmt.Sprintf("%.2f", conf),
	}
	if cfg.ModelPath != "" {
		args = append(args, "--model", cfg.ModelPath)
	}
	if cfg.Classes != "" {
		args = append(args, "--classes", cfg.Classes)
	}

	cmd := exec.CommandContext(ctx, pythonExec(), args...)
	cmd.Stderr = os.Stderr // surface Python errors in Go logs

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("prefilter: run %s detector: %w", cfg.Detector, err)
	}

	var result Result
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, fmt.Errorf("prefilter: parse output %q: %w", string(out), err)
	}
	return &result, nil
}

// resolveScript returns the absolute path to detect.py next to this binary.
func resolveScript() (string, error) {
	// 1. Next to the running binary.
	exe, err := os.Executable()
	if err == nil {
		p := filepath.Join(filepath.Dir(exe), "detect.py")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	// 2. In scripts/ relative to the repo root (dev mode).
	candidates := []string{
		"scripts/detect.py",
		"../scripts/detect.py",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			abs, _ := filepath.Abs(c)
			return abs, nil
		}
	}
	return "", fmt.Errorf("prefilter: cannot find detect.py (expected next to binary or in scripts/)")
}

func pythonExec() string {
	if runtime.GOOS == "windows" {
		return "python"
	}
	return "python3"
}
