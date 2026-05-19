// Package mqtt handles subscription to emd MQTT clip events.
package mqtt

import "encoding/json"

// ClipEvent is the payload published to emd/{instance}/cameras/{cam_id}/clip.
// Fields match the JSON produced by emd_mqtt_build_clip_payload.
type ClipEvent struct {
	Version    int    `json:"v"`
	Instance   string `json:"instance"`
	EventID    string `json:"event_id"`
	CamID      string `json:"cam_id"`
	Container  string `json:"container"` // "mpegts" | "fmp4"
	Codec      string `json:"codec"`     // "h264" | "h265"
	Path       string `json:"path"`      // absolute path on the edge node
	SizeBytes  uint64 `json:"size_bytes"`
	DurationMS uint64 `json:"duration_ms"`
	PreRollMS  uint64 `json:"pre_roll_ms"`
	PostRollMS uint64 `json:"post_roll_ms"`
	SHA256     string `json:"sha256"`
}

func ParseClipEvent(payload []byte) (*ClipEvent, error) {
	var ev ClipEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}
