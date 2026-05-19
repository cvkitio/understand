// Package rules evaluates camera detection rules against analysis results.
package rules

import (
	"github.com/cvkitio/video-understand/internal/config"
)

// Re-export config types as aliases for convenience within this package.
type CameraConfig = config.CameraRuleConfig
type Rule = config.CameraRule
type Detection = config.RuleDetection
type Action = config.RuleAction
