package prefilter

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Sidecar manages a long-running detect.py process that holds the model in
// memory. The Go side dials a Unix socket per clip, sends one JSON line, and
// reads one JSON line back. Model load cost is paid once at startup rather
// than per clip.
type Sidecar struct {
	sockPath string
	cmd      *exec.Cmd
}

// SockPath returns the Unix socket path the sidecar is listening on.
func (s *Sidecar) SockPath() string { return s.sockPath }

// StartSidecar launches detect.py in sidecar mode and waits for it to be ready.
// It blocks until the socket file appears (model load) or the timeout expires.
// Startup timeout is 60 seconds to allow for large model loads on first run.
func StartSidecar(cfg Config) (*Sidecar, error) {
	if cfg.Detector == "" || cfg.Detector == "none" {
		return nil, fmt.Errorf("sidecar: detector is %q — nothing to start", cfg.Detector)
	}

	script, err := resolveScript()
	if err != nil {
		return nil, err
	}

	sockPath := filepath.Join(os.TempDir(), "vu-prefilter.sock")
	// Remove stale socket from a previous run.
	_ = os.Remove(sockPath)

	fps := cfg.SampleFPS
	if fps <= 0 {
		fps = 1
	}
	scaleW := cfg.ScaleWidth
	if scaleW <= 0 {
		scaleW = 640
	}
	conf := cfg.ConfidenceThreshold
	if conf <= 0 {
		conf = 0.35
	}

	args := []string{
		script,
		"--detector", cfg.Detector,
		"--serve", sockPath,
		"--fps", fmt.Sprintf("%d", fps),
		"--scale-width", fmt.Sprintf("%d", scaleW),
		"--confidence", fmt.Sprintf("%.2f", conf),
	}
	if cfg.ModelPath != "" {
		args = append(args, "--model", cfg.ModelPath)
	}
	if cfg.Classes != "" {
		args = append(args, "--classes", cfg.Classes)
	}

	cmd := exec.Command(pythonExec(), args...)
	cmd.Stderr = os.Stderr // surface Python logs in the Go process output

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("sidecar: start detect.py: %w", err)
	}

	s := &Sidecar{sockPath: sockPath, cmd: cmd}

	// Poll for the socket file — appears once Python has finished loading the model.
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sockPath); err == nil {
			log.Printf("prefilter: sidecar ready (detector=%s device=auto socket=%s)", cfg.Detector, sockPath)
			return s, nil
		}
		// Check if the process exited unexpectedly before the socket appeared.
		if s.cmd.ProcessState != nil {
			return nil, fmt.Errorf("sidecar: process exited before socket appeared (code %d)", s.cmd.ProcessState.ExitCode())
		}
		time.Sleep(200 * time.Millisecond)
	}

	s.Stop()
	return nil, fmt.Errorf("sidecar: socket %s did not appear within 60s — model load timeout", sockPath)
}

// sidecarRequest is sent to the sidecar per clip.
type sidecarRequest struct {
	Video      string  `json:"video"`
	FPS        int     `json:"fps,omitempty"`
	ScaleWidth int     `json:"scale_width,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
}

// Run sends a clip to the sidecar and returns the detection result.
// It dials a fresh connection per call; the sidecar handles one request per connection.
func (s *Sidecar) Run(ctx context.Context, cfg Config, videoPath string) (*Result, error) {
	conn, err := net.DialTimeout("unix", s.sockPath, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("sidecar: dial %s: %w", s.sockPath, err)
	}
	defer conn.Close()

	// Propagate context deadline to the socket read.
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return nil, fmt.Errorf("sidecar: set deadline: %w", err)
		}
	}

	req := sidecarRequest{
		Video:      videoPath,
		FPS:        cfg.SampleFPS,
		ScaleWidth: cfg.ScaleWidth,
		Confidence: cfg.ConfidenceThreshold,
	}
	enc := json.NewEncoder(conn)
	if err := enc.Encode(req); err != nil {
		return nil, fmt.Errorf("sidecar: send request: %w", err)
	}

	var result Result
	dec := json.NewDecoder(bufio.NewReader(conn))
	if err := dec.Decode(&result); err != nil {
		return nil, fmt.Errorf("sidecar: read response: %w", err)
	}
	return &result, nil
}

// Stop sends SIGINT to the sidecar process and removes the socket file.
func (s *Sidecar) Stop() {
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Signal(os.Interrupt)
		_ = s.cmd.Wait()
	}
	_ = os.Remove(s.sockPath)
}
