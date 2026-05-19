package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/go-chi/chi/v5"

	"github.com/cvkitio/video-understand/internal/analyzer"
	"github.com/cvkitio/video-understand/internal/config"
	"github.com/cvkitio/video-understand/internal/storage"
)

const defaultMaxMemory = 32 << 20 // 32 MB multipart memory buffer

// Handler holds the dependencies for all HTTP handlers.
type Handler struct {
	feeds       map[string]*config.FeedConfig
	feedsList   []config.FeedConfig
	maxUploadB  int64
	tempDir     string
}

func NewHandler(feeds *config.FeedsConfig, maxUploadMB int64, tempDir string) *Handler {
	return &Handler{
		feeds:      feeds.Index(),
		feedsList:  feeds.Feeds,
		maxUploadB: maxUploadMB * 1024 * 1024,
		tempDir:    tempDir,
	}
}

// Register mounts all routes onto r.
func (h *Handler) Register(r chi.Router) {
	r.Get("/v1/health", h.health)
	r.Get("/v1/feeds", h.listFeeds)
	r.Post("/v1/analyze", h.analyze)
}

func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) listFeeds(w http.ResponseWriter, _ *http.Request) {
	type feedSummary struct {
		ID         string   `json:"id"`
		Name       string   `json:"name"`
		Analyzer   string   `json:"analyzer"`
		Detections []string `json:"detections"`
	}

	out := make([]feedSummary, 0, len(h.feedsList))
	for _, f := range h.feedsList {
		types := make([]string, len(f.Detections))
		for i, d := range f.Detections {
			types[i] = d.Type
		}
		out = append(out, feedSummary{
			ID:         f.ID,
			Name:       f.Name,
			Analyzer:   f.Analyzer,
			Detections: types,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"feeds": out})
}

// analyzeRequest is the JSON body for S3-URL submissions.
type analyzeRequest struct {
	FeedID string `json:"feed_id"`
	S3URL  string `json:"s3_url"`
}

func (h *Handler) analyze(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var feedID string
	var videoPath string
	var cleanup func()

	ct := r.Header.Get("Content-Type")

	switch {
	case isMultipart(ct):
		// File upload path.
		if err := r.ParseMultipartForm(defaultMaxMemory); err != nil {
			writeError(w, http.StatusBadRequest, "parse multipart: "+err.Error())
			return
		}
		feedID = r.FormValue("feed_id")
		file, header, err := r.FormFile("video")
		if err != nil {
			writeError(w, http.StatusBadRequest, "missing video field: "+err.Error())
			return
		}
		defer file.Close()

		if h.maxUploadB > 0 && header.Size > h.maxUploadB {
			writeError(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("file size %d exceeds limit %d bytes", header.Size, h.maxUploadB))
			return
		}

		ext := filepath.Ext(header.Filename)
		if ext == "" {
			ext = ".bin"
		}
		tmp, err := os.CreateTemp(h.tempDir, "vu-upload-*"+ext)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "create temp file: "+err.Error())
			return
		}
		if _, err := io.Copy(tmp, file); err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			writeError(w, http.StatusInternalServerError, "write temp file: "+err.Error())
			return
		}
		tmp.Close()
		videoPath = tmp.Name()
		cleanup = func() { os.Remove(videoPath) }

	case isJSON(ct):
		// S3 URL path.
		var req analyzeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "decode JSON: "+err.Error())
			return
		}
		feedID = req.FeedID
		if req.S3URL == "" {
			writeError(w, http.StatusBadRequest, "s3_url is required for JSON requests")
			return
		}
		path, err := storage.FetchS3(ctx, req.S3URL, h.tempDir)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, "fetch S3: "+err.Error())
			return
		}
		videoPath = path
		cleanup = func() { os.Remove(videoPath) }

	default:
		writeError(w, http.StatusBadRequest, "Content-Type must be multipart/form-data or application/json")
		return
	}

	defer cleanup()

	if feedID == "" {
		writeError(w, http.StatusBadRequest, "feed_id is required")
		return
	}

	feed, ok := h.feeds[feedID]
	if !ok {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown feed_id %q", feedID))
		return
	}

	a, err := analyzer.Get(feed.Analyzer)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	dets := make([]analyzer.DetectionConfig, len(feed.Detections))
	for i, d := range feed.Detections {
		dets[i] = analyzer.DetectionConfig{Type: d.Type, Prompt: d.Prompt}
	}

	result, err := a.Analyze(ctx, analyzer.DetectionRequest{
		FeedID:     feedID,
		VideoPath:  videoPath,
		Detections: dets,
		Options:    feed.AnalyzerOptions,
	})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "analyzer error: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func isMultipart(ct string) bool {
	return len(ct) >= 19 && ct[:19] == "multipart/form-data"
}

func isJSON(ct string) bool {
	return len(ct) >= 16 && ct[:16] == "application/json"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
