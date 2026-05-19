// Package yolo is a stub for the YOLO Python sidecar analyzer.
// It will be wired to a local Unix socket subprocess in a future revision.
package yolo

import (
	"context"

	"github.com/cvkitio/video-understand/internal/analyzer"
)

// Analyzer is the YOLO stub.
type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) Name() string { return "yolo" }

func (a *Analyzer) Analyze(_ context.Context, req analyzer.DetectionRequest) (*analyzer.AnalysisResult, error) {
	// TODO: spawn Python sidecar (ultralytics/yolo) over Unix socket, send video path,
	// receive per-class detections as NDJSON, parse confidence scores.
	return nil, analyzer.ErrNotImplemented
}
