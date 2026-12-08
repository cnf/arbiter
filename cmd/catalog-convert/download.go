package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// maxSourceBytes caps one downloaded source. The real ones are a few MB
// (models.dev api.json is ~7MB); the cap only stops a wrong URL from filling
// the disk.
const maxSourceBytes = 256 << 20

// downloadTimeout bounds one source download, so a scheduled run that hits a
// stalled server fails instead of hanging.
const downloadTimeout = 2 * time.Minute

// isURL reports whether a sources: entry names a URL rather than a file.
func isURL(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

// download fetches url into dir and returns the file's path. index keeps two
// URLs with the same base name (two "api.json"s) from overwriting each other.
// Any non-200 answer is an error: a source that silently came back empty or as
// an error page would otherwise drop every model it carried from the catalog.
func download(url, dir string, index int) (string, error) {
	client := &http.Client{Timeout: downloadTimeout}
	resp, err := client.Get(url)
	if err != nil {
		return "", fmt.Errorf("download source %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download source %s: %s", url, resp.Status)
	}

	path := filepath.Join(dir, fmt.Sprintf("%d-%s", index, sourceLabel(strings.SplitN(url, "?", 2)[0])))
	f, err := os.Create(path)
	if err != nil {
		return "", fmt.Errorf("download source %s: %w", url, err)
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxSourceBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("download source %s: %w", url, err)
	}
	if n > maxSourceBytes {
		return "", fmt.Errorf("download source %s: larger than %d MB", url, maxSourceBytes>>20)
	}
	return path, nil
}
