// Package analyzer defines the pluggable analysis interface and registry.
package analyzer

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// DetectionRequest is passed to every analyzer.
type DetectionRequest struct {
	FeedID     string
	VideoPath  string // local temp file path
	Detections []DetectionConfig
	Options    map[string]any
}

// DetectionConfig mirrors config.DetectionConfig but is defined here to avoid
// an import cycle between analyzer implementations and the config package.
type DetectionConfig struct {
	Type   string
	Prompt string // optional override; empty means use built-in template
}

// DetectionResult is the result for one detection type.
type DetectionResult struct {
	Type        string  `json:"type"`
	Detected    bool    `json:"detected"`
	Confidence  float64 `json:"confidence"`
	Description string  `json:"description,omitempty"`
}

// AnalysisResult is returned by every successful Analyzer.Analyze call.
type AnalysisResult struct {
	FeedID         string            `json:"feed_id"`
	Analyzer       string            `json:"analyzer"`
	DurationMS     int64             `json:"duration_ms"`
	Detections     []DetectionResult `json:"detections"`
	RawDescription string            `json:"raw_description,omitempty"`
}

// Analyzer is the single interface that all back-ends implement.
type Analyzer interface {
	// Name returns the registered name (e.g. "gemini", "yolo").
	Name() string
	// Analyze runs detection on the video file at req.VideoPath.
	Analyze(ctx context.Context, req DetectionRequest) (*AnalysisResult, error)
}

// ErrNotImplemented is returned by stub analyzers.
var ErrNotImplemented = errors.New("analyzer not implemented in this build")

// Registry maps name → Analyzer.
type Registry struct {
	mu        sync.RWMutex
	analyzers map[string]Analyzer
}

var defaultRegistry = &Registry{analyzers: make(map[string]Analyzer)}

// Register adds an analyzer to the default registry.
func Register(a Analyzer) {
	defaultRegistry.Register(a)
}

// Get retrieves an analyzer by name from the default registry.
func Get(name string) (Analyzer, error) {
	return defaultRegistry.Get(name)
}

func (r *Registry) Register(a Analyzer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.analyzers[a.Name()] = a
}

func (r *Registry) Get(name string) (Analyzer, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.analyzers[name]
	if !ok {
		return nil, fmt.Errorf("unknown analyzer %q; register it at startup", name)
	}
	return a, nil
}

// BuiltinPrompt returns a sensible default prompt for common detection types.
func BuiltinPrompt(detectionType string) string {
	switch detectionType {
	case "person":
		return "Is there a person or people visible anywhere in this video? Respond with 'yes' or 'no', followed by a brief one-sentence description if yes."
	case "vehicle", "car":
		return "Is there a vehicle (car, truck, motorcycle, bicycle) visible anywhere in this video? Respond with 'yes' or 'no', followed by a brief description if yes."
	case "animal":
		return "Is there an animal visible anywhere in this video? Respond with 'yes' or 'no', followed by a brief description if yes."
	case "fire", "smoke":
		return "Is there visible fire or smoke in this video? Respond with 'yes' or 'no', followed by a brief description if yes."
	default:
		return fmt.Sprintf("Is there a %s visible anywhere in this video? Respond with 'yes' or 'no', followed by a brief description if yes.", detectionType)
	}
}
