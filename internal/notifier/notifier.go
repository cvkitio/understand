// Package notifier sends detection alert events to observability back-ends.
package notifier

import (
	"context"

	"github.com/cvkitio/video-understand/internal/analyzer"
	"github.com/cvkitio/video-understand/internal/rules"
)

// Notifier is the single interface all back-ends implement.
type Notifier interface {
	Send(ctx context.Context, cameraID, eventID string, rule rules.Rule, detections []analyzer.DetectionResult) error
}
