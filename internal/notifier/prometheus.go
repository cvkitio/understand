package notifier

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cvkitio/video-understand/internal/analyzer"
	"github.com/cvkitio/video-understand/internal/config"
	"github.com/cvkitio/video-understand/internal/rules"
)

// PrometheusNotifier pushes detection event counters to a Prometheus Pushgateway.
// This makes detection rates queryable with PromQL and alertable via Grafana.
//
// Metric: video_understand_detection_total{camera, rule, type, level}
type PrometheusNotifier struct {
	cfg    config.LGTMConfig
	client *http.Client
}

func NewPrometheusNotifier(cfg config.LGTMConfig) *PrometheusNotifier {
	return &PrometheusNotifier{
		cfg:    cfg,
		client: &http.Client{Timeout: 5 * time.Second},
	}
}

func (n *PrometheusNotifier) Send(ctx context.Context, cameraID, eventID string, rule rules.Rule, detections []analyzer.DetectionResult) error {
	action := alertAction(rule)
	if action == nil {
		return nil
	}

	level := action.Level
	if level == "" {
		level = "info"
	}

	// Build the Prometheus text exposition payload.
	// One counter increment per detection type that fired.
	var body strings.Builder
	body.WriteString("# HELP video_understand_detection_total Total detection events fired by rule engine\n")
	body.WriteString("# TYPE video_understand_detection_total counter\n")
	for _, d := range detections {
		if !d.Detected {
			continue
		}
		fmt.Fprintf(&body,
			`video_understand_detection_total{camera=%q,rule=%q,type=%q,level=%q} 1`+"\n",
			cameraID, rule.Name, d.Type, level,
		)
	}

	if body.Len() == 0 {
		return nil // nothing to push
	}

	// Pushgateway URL: POST /metrics/job/<job>/camera/<cam>/rule/<rule>
	job := n.cfg.Job
	if job == "" {
		job = "video-understand"
	}
	url := fmt.Sprintf("%s/metrics/job/%s/camera/%s/rule/%s",
		strings.TrimRight(n.cfg.PushgatewayURL, "/"),
		job, cameraID, sanitiseLabel(rule.Name),
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBufferString(body.String()))
	if err != nil {
		return fmt.Errorf("prometheus: build request: %w", err)
	}
	req.Header.Set("Content-Type", "text/plain")

	resp, err := n.client.Do(req)
	if err != nil {
		return fmt.Errorf("prometheus: push: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("prometheus: pushgateway returned %d", resp.StatusCode)
	}
	return nil
}
