package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/cvkitio/video-understand/internal/analyzer"
	geminianalyzer "github.com/cvkitio/video-understand/internal/analyzer/gemini"
	yoloanalyzer "github.com/cvkitio/video-understand/internal/analyzer/yolo"
	"github.com/cvkitio/video-understand/internal/api"
	"github.com/cvkitio/video-understand/internal/config"
	"github.com/cvkitio/video-understand/internal/mqtt"
	"github.com/cvkitio/video-understand/internal/notifier"
	"github.com/cvkitio/video-understand/internal/prefilter"
	"github.com/cvkitio/video-understand/internal/rules"
)

func main() {
	configPath := flag.String("config", "", "path to server config YAML (optional)")
	feedsPath := flag.String("feeds", "", "path to feeds YAML (overrides config value)")
	rulesPath := flag.String("rules", "", "path to rules YAML (overrides config value)")
	flag.Parse()

	cfg, err := config.LoadServer(*configPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if *feedsPath != "" {
		cfg.FeedsFile = *feedsPath
	}
	if *rulesPath != "" {
		cfg.RulesFile = *rulesPath
	}
	if cfg.APIKey == "" {
		log.Fatal("API key is not set; use VU_API_KEY env var or api_key in config")
	}

	feeds, err := config.LoadFeeds(cfg.FeedsFile)
	if err != nil {
		log.Fatalf("load feeds: %v", err)
	}
	log.Printf("loaded %d feeds from %s", len(feeds.Feeds), cfg.FeedsFile)

	// Register analyzers.
	analyzer.Register(geminianalyzer.New(""))
	analyzer.Register(yoloanalyzer.New())

	// Load camera rules (optional — service works without this).
	var mqttSub *mqtt.Subscriber
	var sidecar *prefilter.Sidecar
	if ruleCfg, err := config.LoadRules(cfg.RulesFile); err != nil {
		log.Printf("no rules config loaded (%v); MQTT subscriber disabled", err)
	} else {
		log.Printf("loaded %d camera rule configs from %s", len(ruleCfg.Cameras), cfg.RulesFile)
		mqttSub, sidecar = startMQTTSubscriber(ruleCfg)
	}

	// Wire up HTTP router.
	r := chi.NewRouter()
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(5 * time.Minute))
	r.Use(api.APIKeyMiddleware(cfg.APIKey))

	h := api.NewHandler(feeds, cfg.MaxUploadMB, cfg.TempDir)
	h.Register(r)

	srv := &http.Server{
		Addr:         cfg.ListenAddr,
		Handler:      r,
		ReadTimeout:  10 * time.Minute,
		WriteTimeout: 10 * time.Minute,
		IdleTimeout:  60 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		log.Printf("video-understand listening on %s", cfg.ListenAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server: %v", err)
		}
	}()

	<-stop
	log.Println("shutting down...")

	if mqttSub != nil {
		mqttSub.Disconnect()
	}
	if sidecar != nil {
		sidecar.Stop()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("shutdown error: %v", err)
	}
}

// startMQTTSubscriber wires up the MQTT subscriber, rule engine, and pre-filter sidecar.
// Returns the subscriber and the sidecar (either may be nil on failure).
func startMQTTSubscriber(ruleCfg *config.RulesConfig) (*mqtt.Subscriber, *prefilter.Sidecar) {
	lgtm := notifier.NewLGTMNotifier(ruleCfg.LGTM)

	cameras := make([]rules.CameraConfig, len(ruleCfg.Cameras))
	copy(cameras, ruleCfg.Cameras)

	pf := prefilter.Config{
		Detector:            ruleCfg.Prefilter.Detector,
		ModelPath:           ruleCfg.Prefilter.ModelPath,
		Classes:             ruleCfg.Prefilter.Classes,
		SampleFPS:           ruleCfg.Prefilter.SampleFPS,
		ScaleWidth:          ruleCfg.Prefilter.ScaleWidth,
		ConfidenceThreshold: ruleCfg.Prefilter.ConfidenceThreshold,
	}
	if pf.Detector == "" {
		pf.Detector = "hog"
	}
	log.Printf("prefilter: detector=%s", pf.Detector)

	// Start the persistent sidecar — model loads once at boot, all clips share it.
	// Falls back to spawning a subprocess per clip if the sidecar can't start.
	var sidecar *prefilter.Sidecar
	if pf.Detector != "none" {
		s, err := prefilter.StartSidecar(pf)
		if err != nil {
			log.Printf("prefilter: sidecar start failed (%v) — will spawn subprocess per clip", err)
		} else {
			sidecar = s
		}
	}

	engine := rules.NewEngine(cameras, pf, sidecar, func(ctx context.Context, cameraID, eventID string, rule rules.Rule, dets []analyzer.DetectionResult) {
		if err := lgtm.Send(ctx, cameraID, eventID, rule, dets); err != nil {
			log.Printf("lgtm: send failed for rule %q camera %s: %v", rule.Name, cameraID, err)
		} else {
			log.Printf("lgtm: event sent for rule %q camera %s", rule.Name, cameraID)
		}
	})

	sub, err := mqtt.NewSubscriber(
		mqtt.Config{
			BrokerURL:    ruleCfg.MQTT.BrokerURL,
			ClientID:     ruleCfg.MQTT.ClientID,
			Username:     ruleCfg.MQTT.Username,
			Password:     ruleCfg.MQTT.Password,
			TopicPattern: ruleCfg.MQTT.TopicPattern,
		},
		func(topic string, ev *mqtt.ClipEvent) {
			if !engine.HasCamera(ev.CamID) {
				return // no rules configured for this camera
			}
			log.Printf("mqtt: clip event for camera %s event %s path %s", ev.CamID, ev.EventID, ev.Path)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			engine.Evaluate(ctx, ev.CamID, ev.EventID, ev.Path)
		},
	)
	if err != nil {
		log.Printf("mqtt: create subscriber: %v", err)
		return nil, sidecar
	}

	if err := sub.Connect(); err != nil {
		log.Printf("mqtt: connect failed: %v — will retry automatically", err)
		// Don't fatal: paho auto-reconnects, this is normal on cold start.
	}

	return sub, sidecar
}
