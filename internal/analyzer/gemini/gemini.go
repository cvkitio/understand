// Package gemini implements an Analyzer backed by Google Gemini's File API.
package gemini

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/generative-ai-go/genai"
	"google.golang.org/api/option"

	"github.com/cvkitio/video-understand/internal/analyzer"
)

// mimeForExt maps common video file extensions to MIME types Gemini accepts.
var mimeForExt = map[string]string{
	".ts":   "video/mp2t",
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".fmp4": "video/mp4",
	".mov":  "video/quicktime",
	".avi":  "video/x-msvideo",
	".mkv":  "video/x-matroska",
	".webm": "video/webm",
	".mpg":  "video/mpeg",
	".mpeg": "video/mpeg",
	".flv":  "video/x-flv",
	".wmv":  "video/x-ms-wmv",
	".3gp":  "video/3gpp",
}

func mimeType(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	if m, ok := mimeForExt[ext]; ok {
		return m
	}
	return "video/mp4" // safe default
}

const defaultModel = "gemini-2.5-flash"

// Analyzer is the Gemini implementation.
type Analyzer struct {
	apiKey string
}

// New creates a Gemini analyzer. The API key is read from the GOOGLE_API_KEY
// environment variable if apiKey is empty.
func New(apiKey string) *Analyzer {
	if apiKey == "" {
		apiKey = os.Getenv("GOOGLE_API_KEY")
	}
	return &Analyzer{apiKey: apiKey}
}

func (a *Analyzer) Name() string { return "gemini" }

func (a *Analyzer) Analyze(ctx context.Context, req analyzer.DetectionRequest) (*analyzer.AnalysisResult, error) {
	start := time.Now()

	model := defaultModel
	if m, ok := req.Options["model"].(string); ok && m != "" {
		model = m
	}

	client, err := genai.NewClient(ctx, option.WithAPIKey(a.apiKey))
	if err != nil {
		return nil, fmt.Errorf("gemini: create client: %w", err)
	}
	defer client.Close()

	// Upload the video file via the File API.
	f, err := os.Open(req.VideoPath)
	if err != nil {
		return nil, fmt.Errorf("gemini: open video: %w", err)
	}
	defer f.Close()

	uploadedFile, err := client.UploadFile(ctx, "", f, &genai.UploadFileOptions{
		MIMEType: mimeType(req.VideoPath),
	})
	if err != nil {
		return nil, fmt.Errorf("gemini: upload file: %w", err)
	}
	if uploadedFile == nil {
		return nil, fmt.Errorf("gemini: upload returned nil file")
	}
	uploadedName := uploadedFile.Name
	defer func() { _ = client.DeleteFile(ctx, uploadedName) }()

	// Poll until the file is ACTIVE (Gemini processes it asynchronously).
	uploadedFile, err = waitForFileActive(ctx, client, uploadedName)
	if err != nil {
		return nil, err
	}

	gm := client.GenerativeModel(model)
	gm.SetTemperature(0.1)

	// First pass: get a general description of the video.
	rawDesc, err := describeVideo(ctx, gm, uploadedFile)
	if err != nil {
		return nil, err
	}

	// Second pass: run each detection type as a targeted question.
	results := make([]analyzer.DetectionResult, 0, len(req.Detections))
	for _, det := range req.Detections {
		prompt := det.Prompt
		if prompt == "" {
			prompt = analyzer.BuiltinPrompt(det.Type)
		}

		dr, err := detectSingle(ctx, gm, uploadedFile, det.Type, prompt)
		if err != nil {
			// Log and continue rather than failing the whole request.
			dr = analyzer.DetectionResult{
				Type:        det.Type,
				Description: fmt.Sprintf("error: %v", err),
			}
		}
		results = append(results, dr)
	}

	return &analyzer.AnalysisResult{
		FeedID:         req.FeedID,
		Analyzer:       model,
		DurationMS:     time.Since(start).Milliseconds(),
		Detections:     results,
		RawDescription: rawDesc,
	}, nil
}

func waitForFileActive(ctx context.Context, client *genai.Client, name string) (*genai.File, error) {
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		f, err := client.GetFile(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("gemini: get file status: %w", err)
		}
		switch f.State {
		case genai.FileStateActive:
			return f, nil
		case genai.FileStateFailed:
			return nil, fmt.Errorf("gemini: file processing failed")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return nil, fmt.Errorf("gemini: file did not become active within timeout")
}

func describeVideo(ctx context.Context, model *genai.GenerativeModel, file *genai.File) (string, error) {
	resp, err := model.GenerateContent(ctx,
		genai.FileData{URI: file.URI, MIMEType: file.MIMEType},
		genai.Text("Briefly describe what you see in this video in 2-3 sentences."),
	)
	if err != nil {
		return "", fmt.Errorf("gemini: describe video: %w", err)
	}
	return responseText(resp), nil
}

func detectSingle(ctx context.Context, model *genai.GenerativeModel, file *genai.File, detType, prompt string) (analyzer.DetectionResult, error) {
	resp, err := model.GenerateContent(ctx,
		genai.FileData{URI: file.URI, MIMEType: file.MIMEType},
		genai.Text(prompt),
	)
	if err != nil {
		return analyzer.DetectionResult{Type: detType}, fmt.Errorf("gemini detect %s: %w", detType, err)
	}

	text := strings.TrimSpace(responseText(resp))
	lower := strings.ToLower(text)

	detected := strings.HasPrefix(lower, "yes")
	confidence := 0.0
	if detected {
		confidence = 0.9 // Gemini doesn't return a numeric confidence; use a fixed value for yes.
	}

	desc := ""
	if i := strings.Index(text, "."); i >= 0 && i < len(text)-1 {
		desc = strings.TrimSpace(text[i+1:])
	}

	return analyzer.DetectionResult{
		Type:        detType,
		Detected:    detected,
		Confidence:  confidence,
		Description: desc,
	}, nil
}

func responseText(resp *genai.GenerateContentResponse) string {
	var sb strings.Builder
	for _, cand := range resp.Candidates {
		if cand.Content == nil {
			continue
		}
		for _, part := range cand.Content.Parts {
			if t, ok := part.(genai.Text); ok {
				sb.WriteString(string(t))
			}
		}
	}
	return sb.String()
}
