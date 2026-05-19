package notifier

import (
	"context"
	"log"

	"github.com/cvkitio/video-understand/internal/analyzer"
	"github.com/cvkitio/video-understand/internal/config"
	"github.com/cvkitio/video-understand/internal/rules"
)

// LGTMNotifier fans out to Loki and the Prometheus Pushgateway.
type LGTMNotifier struct {
	loki   *LokiNotifier
	prom   *PrometheusNotifier
}

func NewLGTMNotifier(cfg config.LGTMConfig) *LGTMNotifier {
	return &LGTMNotifier{
		loki: NewLokiNotifier(cfg),
		prom: NewPrometheusNotifier(cfg),
	}
}

func (n *LGTMNotifier) Send(ctx context.Context, cameraID, eventID string, rule rules.Rule, detections []analyzer.DetectionResult) error {
	if err := n.loki.Send(ctx, cameraID, eventID, rule, detections); err != nil {
		log.Printf("lgtm: loki send error: %v", err)
	}
	if err := n.prom.Send(ctx, cameraID, eventID, rule, detections); err != nil {
		log.Printf("lgtm: prometheus push error: %v", err)
	}
	return nil
}

// alertAction returns the first "alert" action from the rule, or nil.
// Rules use action type "alert" — the LGTM notifier handles delivery.
func alertAction(rule rules.Rule) *rules.Action {
	for i := range rule.Actions {
		if rule.Actions[i].Type == "alert" {
			return &rule.Actions[i]
		}
	}
	return nil
}
