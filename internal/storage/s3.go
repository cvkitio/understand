// Package storage handles fetching video files from remote sources.
package storage

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// FetchS3 downloads an S3 object to a local temp file and returns its path.
// The caller is responsible for removing the file after use.
func FetchS3(ctx context.Context, rawURL, tempDir string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "s3" {
		return "", fmt.Errorf("invalid S3 URL %q: expected s3://bucket/key", rawURL)
	}

	bucket := u.Host
	key := strings.TrimPrefix(u.Path, "/")
	if bucket == "" || key == "" {
		return "", fmt.Errorf("S3 URL %q: bucket or key is empty", rawURL)
	}

	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("load AWS config: %w", err)
	}

	client := s3.NewFromConfig(cfg)
	out, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return "", fmt.Errorf("S3 GetObject s3://%s/%s: %w", bucket, key, err)
	}
	defer out.Body.Close()

	ext := filepath.Ext(key)
	if ext == "" {
		ext = ".bin"
	}

	tmp, err := os.CreateTemp(tempDir, "vu-s3-*"+ext)
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}

	if _, err := io.Copy(tmp, out.Body); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return "", fmt.Errorf("copy S3 body: %w", err)
	}
	tmp.Close()

	return tmp.Name(), nil
}
