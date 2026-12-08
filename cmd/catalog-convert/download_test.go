package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A sources: entry may be a URL (#66): it is downloaded and converted exactly
// like a local file, mixed freely with file entries, and the download dir is
// gone after the run.
func TestURLSourceIsDownloadedAndConverted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prices.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(sampleLitellm))
	}))
	defer srv.Close()

	dir := t.TempDir()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	mapPath := filepath.Join(dir, "mapping.yaml")
	if err := os.WriteFile(mapPath, []byte(`
sources:
  - `+srv.URL+`/prices.json
providers:
  claude:
    litellm_provider: anthropic
`), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "catalog.yaml")
	var stdout, stderr bytes.Buffer
	if err := run([]string{"-mapping", mapPath, "-out", outPath}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v\nstderr:\n%s", err, stderr.String())
	}
	written, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read catalog: %v", err)
	}
	if !strings.Contains(string(written), "claude-3-haiku") {
		t.Errorf("catalog from a URL source is missing the source's models:\n%s", written)
	}
	if !strings.Contains(stderr.String(), "downloaded "+srv.URL+"/prices.json") {
		t.Errorf("stderr does not report the download:\n%s", stderr.String())
	}
	left, _ := filepath.Glob(filepath.Join(tmp, "catalog-convert-*"))
	if len(left) != 0 {
		t.Errorf("download dir left behind: %v", left)
	}
}

// A URL that does not answer 200 fails the run and leaves the existing
// catalog untouched: converting an error page or nothing would silently drop
// every model that source carried.
func TestFailedDownloadKeepsExistingCatalog(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	dir := t.TempDir()
	mapPath := filepath.Join(dir, "mapping.yaml")
	if err := os.WriteFile(mapPath, []byte(`
sources:
  - `+srv.URL+`/gone.json
providers:
  claude:
    litellm_provider: anthropic
`), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "catalog.yaml")
	if err := os.WriteFile(outPath, []byte("previous\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := run([]string{"-mapping", mapPath, "-out", outPath}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("run error = %v, want a 404 download failure", err)
	}
	if got, _ := os.ReadFile(outPath); string(got) != "previous\n" {
		t.Errorf("existing catalog was overwritten after a failed download: %q", got)
	}
}
