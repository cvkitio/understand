package rules

import (
	"context"
	"log"
	"time"

	"github.com/gorhill/cronexpr"

	"github.com/cvkitio/video-understand/internal/analyzer"
	"github.com/cvkitio/video-understand/internal/prefilter"
)

// Action callback — called when a rule fires.
type FireFunc func(ctx context.Context, cameraID, eventID string, rule Rule, results []analyzer.DetectionResult)

// Engine evaluates rules for incoming clip events.
type Engine struct {
	cameras   map[string]*CameraConfig
	fire      FireFunc
	prefilter prefilter.Config
	sidecar   *prefilter.Sidecar // optional; nil falls back to subprocess
}

// NewEngine constructs a rule engine. Pass a non-nil sidecar to use the
// persistent Python process instead of spawning a new subprocess per clip.
func NewEngine(cameras []CameraConfig, pf prefilter.Config, sidecar *prefilter.Sidecar, fire FireFunc) *Engine {
	idx := make(map[string]*CameraConfig, len(cameras))
	for i := range cameras {
		idx[cameras[i].CameraID] = &cameras[i]
	}
	return &Engine{cameras: idx, fire: fire, prefilter: pf, sidecar: sidecar}
}

// Evaluate runs the rule engine for a clip event from the given camera.
// videoPath is the local path to the clip file.
// It runs the analyzer for each unique detection type needed by active rules,
// then evaluates rule conditions and fires actions.
func (e *Engine) Evaluate(ctx context.Context, cameraID, eventID, videoPath string) {
	cam, ok := e.cameras[cameraID]
	if !ok {
		log.Printf("rules: no config for camera %q, skipping", cameraID)
		return
	}

	now := time.Now()

	// Filter to rules whose schedule is active right now.
	activeRules := activeRules(cam.Rules, now)
	if len(activeRules) == 0 {
		log.Printf("rules: no active rules for camera %s at %s", cameraID, now.Format("15:04 Mon"))
		return
	}

	// Collect all unique detection types needed across active rules.
	needed := neededDetections(activeRules)
	if len(needed) == 0 {
		return
	}

	// Pre-filter: run fast local detection before calling Gemini.
	// Uses the persistent sidecar if available, otherwise spawns a subprocess.
	// Failure is non-fatal — falls through to Gemini.
	if e.prefilter.Detector != "" && e.prefilter.Detector != "none" {
		var pfResult *prefilter.Result
		var pfErr error
		if e.sidecar != nil {
			pfResult, pfErr = e.sidecar.Run(ctx, e.prefilter, videoPath)
		} else {
			pfResult, pfErr = prefilter.Run(ctx, e.prefilter, videoPath)
		}
		if pfErr != nil {
			log.Printf("rules: prefilter error for camera %s, falling through to Gemini: %v", cameraID, pfErr)
		} else if pfResult != nil && !pfResult.Detected {
			log.Printf("rules: prefilter=%s nothing detected in %s (conf=%.2f, %dms) — skipping Gemini",
				pfResult.Detector, videoPath, pfResult.Confidence, pfResult.DurationMS)
			return
		} else if pfResult != nil {
			log.Printf("rules: prefilter=%s detected (conf=%.2f, %dms) — proceeding to Gemini",
				pfResult.Detector, pfResult.Confidence, pfResult.DurationMS)
		}
	}

	// Run the analyzer once for all needed detections.
	a, err := analyzer.Get("gemini") // TODO: read from cam feed config
	if err != nil {
		log.Printf("rules: get analyzer: %v", err)
		return
	}

	req := analyzer.DetectionRequest{
		FeedID:    cam.FeedID,
		VideoPath: videoPath,
		Detections: needed,
	}

	log.Printf("rules: analyzing %s for camera %s (event %s), %d detection types",
		videoPath, cameraID, eventID, len(needed))

	result, err := a.Analyze(ctx, req)
	if err != nil {
		log.Printf("rules: analysis failed for camera %s event %s: %v", cameraID, eventID, err)
		return
	}

	// Index results by type for fast lookup.
	resultByType := make(map[string]analyzer.DetectionResult, len(result.Detections))
	for _, r := range result.Detections {
		resultByType[r.Type] = r
	}

	// Evaluate each active rule.
	for _, rule := range activeRules {
		if !ruleMatches(rule, resultByType) {
			log.Printf("rules: rule %q did not match for camera %s", rule.Name, cameraID)
			continue
		}
		log.Printf("rules: RULE FIRED: %q for camera %s event %s", rule.Name, cameraID, eventID)

		// Collect the relevant detection results for this rule.
		var matched []analyzer.DetectionResult
		for _, det := range rule.Detections {
			if r, ok := resultByType[det.Type]; ok {
				matched = append(matched, r)
			}
		}

		e.fire(ctx, cameraID, eventID, rule, matched)
	}
}

// activeRules returns the subset of rules whose schedule matches now.
// A cron expression like "* 6-22 * * 1-5" is treated as a time-window:
// if there was a scheduled minute at or before now (within the last 60s),
// the rule is considered active.
func activeRules(rules []Rule, now time.Time) []Rule {
	var active []Rule
	for _, r := range rules {
		if r.Schedule == "" || r.Schedule == "* * * * *" {
			active = append(active, r)
			continue
		}
		expr, err := cronexpr.Parse(r.Schedule)
		if err != nil {
			log.Printf("rules: invalid schedule %q for rule %q: %v", r.Schedule, r.Name, err)
			continue
		}
		// Check if there is a cron fire time within the last 60 seconds.
		// This is what makes the cron expression act as a time-window filter.
		prev := now.Add(-60 * time.Second)
		next := expr.Next(prev)
		if !next.IsZero() && !next.After(now) {
			active = append(active, r)
		}
	}
	return active
}

// neededDetections deduplicates detection types across rules.
func neededDetections(rules []Rule) []analyzer.DetectionConfig {
	seen := make(map[string]string) // type → prompt (last one wins)
	for _, r := range rules {
		for _, d := range r.Detections {
			seen[d.Type] = d.Prompt
		}
	}
	out := make([]analyzer.DetectionConfig, 0, len(seen))
	for typ, prompt := range seen {
		out = append(out, analyzer.DetectionConfig{Type: typ, Prompt: prompt})
	}
	return out
}

// ruleMatches checks that every detection condition in the rule is satisfied.
func ruleMatches(rule Rule, results map[string]analyzer.DetectionResult) bool {
	for _, det := range rule.Detections {
		r, ok := results[det.Type]
		if !ok {
			return false // detection not run — shouldn't happen
		}
		condition := det.Condition
		if condition == "" {
			condition = "detected"
		}
		switch condition {
		case "detected":
			if !r.Detected {
				return false
			}
		case "not_detected":
			if r.Detected {
				return false
			}
		default:
			return false // unknown condition
		}
	}
	return len(rule.Detections) > 0
}

// FeedIDFor returns the feed ID configured for a camera, or "".
func (e *Engine) FeedIDFor(cameraID string) string {
	if cam, ok := e.cameras[cameraID]; ok {
		return cam.FeedID
	}
	return ""
}

// HasCamera reports whether the engine has any config for this camera.
func (e *Engine) HasCamera(cameraID string) bool {
	_, ok := e.cameras[cameraID]
	return ok
}

// AnalyzerFor returns the analyzer name to use for a camera (from its feed config).
func (e *Engine) AnalyzerFor(cameraID string, feeds map[string]string) string {
	feedID := e.FeedIDFor(cameraID)
	if feedID == "" {
		return "gemini"
	}
	if a, ok := feeds[feedID]; ok {
		return a
	}
	return "gemini"
}

