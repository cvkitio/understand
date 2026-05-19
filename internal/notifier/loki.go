package notifier

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cvkitio/video-understand/internal/analyzer"
	"github.com/cvkitio/video-understand/internal/config"
	"github.com/cvkitio/video-understand/internal/rules"
)

// LokiNotifier pushes structured log entries to Loki via the HTTP push API.
// Each rule firing becomes a log stream with labels for camera, rule, and level,
// queryable in Grafana with LogQL and alertable via Grafana Alerting rules.
type LokiNotifier struct {
	cfg    config.LGTMConfig
	client *http.Client
}

func NewLokiNotifier(cfg config.LGTMConfig) *LokiNotifier {
	return &LokiNotifier{
		cfg:    cfg,
		client: &http.Client{Timeout: 5 * time.Second},
	}
}

// lokiPush is the Loki push API body.
type lokiPush struct {
	Streams []lokiStream `json:"streams"`
}

type lokiStream struct {
	Stream map[string]string `json:"stream"`
	Values [][]string        `json:"values"` // [[unix_nano_str, line], ...]
}

// logEntry is what we embed as the log line (JSON).
type logEntry struct {
	Level       string                   `json:"level"`
	CameraID    string                   `json:"camera_id"`
	EventID     string                   `json:"event_id"`
	Rule        string                   `json:"rule"`
	Detections  []analyzer.DetectionResult `json:"detections"`
	Description string                   `json:"description,omitempty"`
}

func (n *LokiNotifier) Send(ctx context.Context, cameraID, eventID string, rule rules.Rule, detections []analyzer.DetectionResult) error {
	action := alertAction(rule)
	if action == nil {
		return nil
	}

	level := action.Level
	if level == "" {
		level = "info"
	}

	entry := logEntry{
		Level:      level,
		CameraID:   cameraID,
		EventID:    eventID,
		Rule:       rule.Name,
		Detections: detections,
	}
	if action.Title != "" {
		entry.Description = action.Title
	}

	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("loki: marshal log entry: %w", err)
	}

	// Build label set: standard labels that make LogQL queries natural.
	labels := map[string]string{
		"job":    "video-understand",
		"camera": cameraID,
		"rule":   rule.Name,
		"level":  level,
	}
	for _, t := range action.Tags {
		if k, v, ok := strings.Cut(t, ":"); ok {
			labels[sanitiseLabel(k)] = v
		}
	}

	nanoTS := strconv.FormatInt(time.Now().UnixNano(), 10)
	push := lokiPush{
		Streams: []lokiStream{{
			Stream: labels,
			Values: [][]string{{nanoTS, string(line)}},
		}},
	}

	body, err := json.Marshal(push)
	if err != nil {
		return fmt.Errorf("loki: marshal push: %w", err)
	}

	url := strings.TrimRight(n.cfg.LokiURL, "/") + "/loki/api/v1/push"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("loki: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := n.client.Do(req)
	if err != nil {
		return fmt.Errorf("loki: push: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("loki: push returned %d", resp.StatusCode)
	}
	return nil
}

// sanitiseLabel replaces characters invalid in Loki label names.
func sanitiseLabel(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}
