// check-feed is a CLI that submits local video clips to the video-understand
// service and prints a table of detection results. It is the PoC integration
// test for the camera pipeline.
//
// Usage:
//
//	check-feed [flags] <file-or-directory> [file-or-directory ...]
//
// Examples:
//
//	check-feed -feed camera_front_door /var/clips/2026-05-19/
//	check-feed -feed camera_parking /tmp/clip_001.ts /tmp/clip_002.ts
//	check-feed -server http://localhost:8080 -key mykey -feed cam1 ./testclips/
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"
)

var videoExts = map[string]bool{
	".ts": true, ".mp4": true, ".mkv": true, ".avi": true,
	".mov": true, ".fmp4": true, ".m4v": true,
}

type analysisResult struct {
	FeedID         string            `json:"feed_id"`
	Analyzer       string            `json:"analyzer"`
	DurationMS     int64             `json:"duration_ms"`
	RawDescription string            `json:"raw_description"`
	Detections     []detectionResult `json:"detections"`
}

type detectionResult struct {
	Type        string  `json:"type"`
	Detected    bool    `json:"detected"`
	Confidence  float64 `json:"confidence"`
	Description string  `json:"description"`
}

func main() {
	serverURL := flag.String("server", "http://localhost:8080", "video-understand server URL")
	apiKey := flag.String("key", "", "API key (or set VU_API_KEY env var)")
	feedID := flag.String("feed", "", "feed ID to use for analysis (required)")
	verbose := flag.Bool("v", false, "print raw descriptions")
	flag.Parse()

	if *apiKey == "" {
		*apiKey = os.Getenv("VU_API_KEY")
	}
	if *apiKey == "" {
		log.Fatal("API key required: use -key flag or VU_API_KEY env var")
	}
	if *feedID == "" {
		log.Fatal("feed ID required: use -feed flag")
	}
	if flag.NArg() == 0 {
		log.Fatal("at least one file or directory argument required")
	}

	// Collect all video files.
	var files []string
	for _, arg := range flag.Args() {
		info, err := os.Stat(arg)
		if err != nil {
			log.Printf("warn: stat %s: %v", arg, err)
			continue
		}
		if info.IsDir() {
			entries, err := os.ReadDir(arg)
			if err != nil {
				log.Printf("warn: readdir %s: %v", arg, err)
				continue
			}
			for _, e := range entries {
				if !e.IsDir() && videoExts[strings.ToLower(filepath.Ext(e.Name()))] {
					files = append(files, filepath.Join(arg, e.Name()))
				}
			}
		} else {
			files = append(files, arg)
		}
	}

	if len(files) == 0 {
		log.Fatal("no video files found")
	}

	fmt.Printf("Checking %d clips against feed %q on %s\n\n", len(files), *feedID, *serverURL)

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "FILE\tTYPE\tDETECTED\tCONFIDENCE\tDURATION\tDESCRIPTION")
	fmt.Fprintln(w, "----\t----\t--------\t----------\t--------\t-----------")

	client := &http.Client{Timeout: 10 * time.Minute}

	for _, file := range files {
		result, err := analyzeFile(client, *serverURL, *apiKey, *feedID, file)
		if err != nil {
			fmt.Fprintf(w, "%s\tERROR\t-\t-\t-\t%v\n", filepath.Base(file), err)
			continue
		}

		if *verbose {
			fmt.Printf("\n[%s] %s\n", filepath.Base(file), result.RawDescription)
		}

		for _, det := range result.Detections {
			detected := "no"
			if det.Detected {
				detected = "YES"
			}
			conf := fmt.Sprintf("%.0f%%", det.Confidence*100)
			dur := fmt.Sprintf("%dms", result.DurationMS)
			desc := truncate(det.Description, 60)
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
				filepath.Base(file), det.Type, detected, conf, dur, desc)
		}
	}

	w.Flush()
}

func analyzeFile(client *http.Client, serverURL, apiKey, feedID, path string) (*analysisResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	if err := mw.WriteField("feed_id", feedID); err != nil {
		return nil, err
	}

	part, err := mw.CreateFormFile("video", filepath.Base(path))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return nil, err
	}
	mw.Close()

	req, err := http.NewRequest(http.MethodPost, serverURL+"/v1/analyze", &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-API-Key", apiKey)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("server returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var result analysisResult
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &result, nil
}

func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}
