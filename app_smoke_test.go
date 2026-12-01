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

	locales := app.GetAvailableLocales()
	hasRU, hasEN := false, false
	for _, loc := range locales {
		if loc.Code == "ru" {
			hasRU = true
		}
		if loc.Code == "en" {
			hasEN = true
		}
	}
	if !hasRU || !hasEN {
		t.Fatalf("expected ru and en locales, got %+v", locales)
	}

	histResp := app.GetHistory()
	if histResp.History == nil {
		t.Fatalf("expected non-nil history slice")
	}

	resultsResp := app.GetAvailableResults()
	if resultsResp.Items == nil {
		t.Fatalf("expected non-nil available results slice")
	}
	for _, item := range resultsResp.Items {
		if _, err := os.Stat(item.File); err != nil {
			t.Errorf("GetAvailableResults returned missing file: %s", item.File)
		}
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

	// Verify embedded favicon
	icoReq := httptest.NewRequest(http.MethodGet, "/favicon.ico", nil)
	icoRec := httptest.NewRecorder()
	handler.ServeHTTP(icoRec, icoReq)
	if icoRec.Code != http.StatusOK || icoRec.Body.Len() == 0 {
		t.Fatalf("expected embedded favicon 200 OK, got %d (len=%d)", icoRec.Code, icoRec.Body.Len())
	}

	// Verify HTTP Range preview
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

	// Verify thumbnail handler rejects missing/non-video files cleanly
	thumbReq := httptest.NewRequest(http.MethodGet, "/api/thumb?path="+url.QueryEscape(filepath.Join(t.TempDir(), "missing.mp4")), nil)
	thumbRec := httptest.NewRecorder()
	handler.ServeHTTP(thumbRec, thumbReq)
	if thumbRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing thumb target, got %d", thumbRec.Code)
	}
}
