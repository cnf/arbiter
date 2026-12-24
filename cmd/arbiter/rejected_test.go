package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/config"
	arbiterhttp "github.com/cnf/arbiter/internal/http"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/ui"
)

// A rejected reload is shown in the admin UI with the line it is about
// (#107), and a later successful reload clears it.
func TestReloadReportsRejectedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "arbiter.yaml")
	if err := os.WriteFile(path, []byte(validConfigA), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := logging.NewStdoutLogger("error")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPipeline(cfg, logger, store.NoopWriter{}, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := arbiterhttp.NewHandler(arbiterhttp.NewRuntime(p, configuredModels(cfg), ""), logger)
	adminUI := ui.New(nil, logger)
	adminUI.SetConfig(cfg)
	ctx := context.Background()

	// A typo'd key on line 5.
	bad := strings.Replace(validConfigA, "    models:", "    modles: [\"x\"]\n    models:", 1)
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reload(ctx, path, h, logger, store.NoopWriter{}, nil, nil, adminUI, nil, nil); err == nil {
		t.Fatal("bad config reloaded")
	}
	page := configPage(t, adminUI)
	wantLine := 1 + strings.Count(bad[:strings.Index(bad, "modles")], "\n")
	for _, want := range []string{"last change rejected", "modles", "rejected-hit", "the last config change was rejected (line"} {
		if !strings.Contains(page, want) {
			t.Errorf("config page missing %q after a rejected reload", want)
		}
	}
	if !strings.Contains(page, "line "+strconv.Itoa(wantLine)) {
		t.Errorf("rejection should point at line %d", wantLine)
	}

	if err := os.WriteFile(path, []byte(validConfigB), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reload(ctx, path, h, logger, store.NoopWriter{}, nil, nil, adminUI, nil, nil); err != nil {
		t.Fatalf("good config rejected: %v", err)
	}
	if page := configPage(t, adminUI); strings.Contains(page, "last change rejected") {
		t.Error("a successful reload must clear the rejection")
	}
}

func configPage(t *testing.T, adminUI *ui.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	adminUI.ConfigHandler(rec, httptest.NewRequest("GET", "/admin/ui/config", nil))
	return rec.Body.String()
}

// A wrong-indentation key is shown with its hint on its own line (#109).
func TestRejectedConfigShowsIndentHint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "arbiter.yaml")
	if err := os.WriteFile(path, []byte(validConfigA), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := logging.NewStdoutLogger("error")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPipeline(cfg, logger, store.NoopWriter{}, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := arbiterhttp.NewHandler(arbiterhttp.NewRuntime(p, configuredModels(cfg), ""), logger)
	adminUI := ui.New(nil, logger)
	adminUI.SetConfig(cfg)

	// default_provider written next to type: instead of under config:.
	bad := strings.Replace(validConfigA, "    type: \"simple\"\n", "    type: \"simple\"\n    default_provider: \"a\"\n", 1)
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reload(context.Background(), path, h, logger, store.NoopWriter{}, nil, nil, adminUI, nil, nil); err == nil {
		t.Fatal("bad config reloaded")
	}
	page := configPage(t, adminUI)
	if !strings.Contains(page, `class="rejected-hint"`) || !strings.Contains(page, "routers[0].config (type simple), one level deeper") {
		t.Errorf("indent hint missing from the rejected card")
	}
}
