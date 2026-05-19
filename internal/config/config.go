package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// ServerConfig is the top-level configuration for the service.
type ServerConfig struct {
	ListenAddr  string `yaml:"listen_addr"`
	APIKey      string `yaml:"api_key"`
	MaxUploadMB int64  `yaml:"max_upload_mb"`
	TempDir     string `yaml:"temp_dir"`
	FeedsFile   string `yaml:"feeds_file"`
	RulesFile   string `yaml:"rules_file"`
}

// RulesConfig is the top-level structure of rules.yaml.
type RulesConfig struct {
	MQTT      MQTTConfig      `yaml:"mqtt"`
	LGTM      LGTMConfig      `yaml:"lgtm"`
	Prefilter PrefilterConfig `yaml:"prefilter"`
	Cameras   []CameraRuleConfig `yaml:"cameras"`
}

// LGTMConfig holds endpoints for the local Grafana / Loki / Prometheus stack.
type LGTMConfig struct {
	LokiURL        string `yaml:"loki_url"`         // e.g. "http://localhost:3100"
	PushgatewayURL string `yaml:"pushgateway_url"`  // e.g. "http://localhost:9091"
	Job            string `yaml:"job"`              // Prometheus job label, default "video-understand"
}

// PrefilterConfig controls the fast local detection stage.
type PrefilterConfig struct {
	// Detector: "hog", "yolo", "yoloe", or "none". Default: "hog".
	Detector            string  `yaml:"detector"`
	// ModelPath is the path to the model file (required for "yolo" and "yoloe").
	ModelPath           string  `yaml:"model_path"`
	// Classes is comma-separated text prompts for the yoloe detector.
	Classes             string  `yaml:"classes"`
	// SampleFPS is frames per second to sample from the clip. Default: 1.
	SampleFPS           int     `yaml:"sample_fps"`
	// ScaleWidth is the width to resize frames to before inference. Default: 640.
	ScaleWidth          int     `yaml:"scale_width"`
	// ConfidenceThreshold for a positive detection. Default: 0.35.
	ConfidenceThreshold float64 `yaml:"confidence_threshold"`
}

// MQTTConfig holds broker connection settings.
type MQTTConfig struct {
	BrokerURL    string `yaml:"broker"`
	ClientID     string `yaml:"client_id"`
	Username     string `yaml:"username"`
	Password     string `yaml:"password"`
	TopicPattern string `yaml:"topic_pattern"`
}

// CameraRuleConfig maps a camera ID to a feed and a list of rules.
type CameraRuleConfig struct {
	CameraID string       `yaml:"camera_id"`
	FeedID   string       `yaml:"feed_id"`
	Rules    []CameraRule `yaml:"rules"`
}

// CameraRule is a single conditional rule for a camera.
type CameraRule struct {
	Name       string          `yaml:"name"`
	Schedule   string          `yaml:"schedule"`
	Detections []RuleDetection `yaml:"detections"`
	Actions    []RuleAction    `yaml:"actions"`
}

// RuleDetection specifies one detection check within a rule.
type RuleDetection struct {
	Type      string `yaml:"type"`
	Condition string `yaml:"condition"` // "detected" | "not_detected"
	Prompt    string `yaml:"prompt"`
}

// RuleAction defines what to do when a rule matches.
// Type "alert" is handled by the LGTM notifier (Loki + Prometheus).
type RuleAction struct {
	Type  string   `yaml:"type"`  // "alert"
	Title string   `yaml:"title"`
	Level string   `yaml:"level"` // "info" | "warning" | "critical"
	Tags  []string `yaml:"tags"`
}

// FeedsConfig holds all feed definitions.
type FeedsConfig struct {
	Feeds []FeedConfig `yaml:"feeds"`
}

// FeedConfig defines per-feed analysis behaviour.
type FeedConfig struct {
	ID              string            `yaml:"id"`
	Name            string            `yaml:"name"`
	Analyzer        string            `yaml:"analyzer"`
	AnalyzerOptions map[string]any    `yaml:"analyzer_options"`
	Detections      []DetectionConfig `yaml:"detections"`
}

// DetectionConfig specifies one detection type within a feed.
type DetectionConfig struct {
	Type   string `yaml:"type"`
	Prompt string `yaml:"prompt"`
}

func LoadServer(path string) (*ServerConfig, error) {
	cfg := &ServerConfig{
		ListenAddr:  ":8080",
		MaxUploadMB: 100,
		TempDir:     os.TempDir(),
		FeedsFile:   "configs/feeds.yaml",
		RulesFile:   "configs/rules.yaml",
	}

	if path != "" {
		f, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", path, err)
		}
		if err := yaml.Unmarshal(f, cfg); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}

	if v := os.Getenv("VU_API_KEY"); v != "" {
		cfg.APIKey = v
	}
	if v := os.Getenv("VU_LISTEN_ADDR"); v != "" {
		cfg.ListenAddr = v
	}

	return cfg, nil
}

func LoadRules(path string) (*RulesConfig, error) {
	f, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read rules %s: %w", path, err)
	}
	var cfg RulesConfig
	if err := yaml.Unmarshal(f, &cfg); err != nil {
		return nil, fmt.Errorf("parse rules %s: %w", path, err)
	}
	return &cfg, nil
}

func LoadFeeds(path string) (*FeedsConfig, error) {
	f, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read feeds %s: %w", path, err)
	}
	var cfg FeedsConfig
	if err := yaml.Unmarshal(f, &cfg); err != nil {
		return nil, fmt.Errorf("parse feeds %s: %w", path, err)
	}
	return &cfg, nil
}

// Index returns a map of feed ID → FeedConfig for O(1) lookup.
func (fc *FeedsConfig) Index() map[string]*FeedConfig {
	idx := make(map[string]*FeedConfig, len(fc.Feeds))
	for i := range fc.Feeds {
		idx[fc.Feeds[i].ID] = &fc.Feeds[i]
	}
	return idx
}
