package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestAppEnvironmentDataCompatibilityAndMediaHandler(t *testing.T) {
	app := NewApp()

	cfgResp := app.GetConfig()
	if cfgResp.Config.SchemaVersion != 2 || cfgResp.Config.DownloadDir == "" {
		t.Fatalf("unexpected config loaded: %+v", cfgResp.Config)
	}

	histResp := app.GetHistory()
	if histResp.History == nil {
		t.Fatalf("expected non-nil history slice")
	}

	jobsSnap := app.GetJobs()
	if jobsSnap.Jobs == nil {
		t.Fatalf("expected non-nil jobs slice")
	}

	env := app.GetEnvironment(true)
	for _, key := range []string{"yt_dlp", "ffmpeg", "ffprobe", "deno"} {
		item, ok := env[key].(map[string]any)
		if !ok {
			t.Fatalf("missing environment entry %s", key)
		}
		if exists, _ := item["exists"].(bool); !exists {
			t.Logf("note: %s not present in test environment (%v)", key, item["path"])
		} else if ver, _ := item["version"].(string); ver == "" {
			t.Errorf("expected non-empty version string for existing tool %s", key)
		}
	}

	tmpFile := filepath.Join(t.TempDir(), "sample.mp4")
	content := []byte("0123456789abcdef0123456789abcdef")
	if err := os.WriteFile(tmpFile, content, 0o644); err != nil {
		t.Fatal(err)
	}

	handler := newMediaHandler()

	req := httptest.NewRequest(http.MethodGet, "/api/media?path="+url.QueryEscape(tmpFile), nil)
	req.Header.Set("Range", "bytes=0-9")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content for Range request, got %d", rec.Code)
	}
	if rec.Body.Len() != 10 {
		t.Fatalf("expected 10 bytes in Range response, got %d", rec.Body.Len())
	}
}
