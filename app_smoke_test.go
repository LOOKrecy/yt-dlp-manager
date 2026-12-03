package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestAppEnvironmentDataCompatibilityAndMediaHandler(t *testing.T) {
	app := NewApp()

	if ver := app.GetAppVersion(); ver == "" {
		t.Fatalf("expected non-empty app version")
	}
	if !isNewerVersion("v0.2.0", "0.1.0") || isNewerVersion("0.1.0", "0.1.0") || isNewerVersion("0.0.9", "0.1.0") {
		t.Fatalf("unexpected semver comparison results")
	}

	cfgResp := app.GetConfig()
	if cfgResp.Config.SchemaVersion != 2 || cfgResp.Config.DownloadDir == "" {
		t.Fatalf("unexpected config loaded: %+v", cfgResp.Config)
	}

	toolsStatus := app.CheckToolsStatus()
	for _, key := range []string{"yt_dlp", "ffmpeg", "ffprobe", "deno"} {
		if _, ok := toolsStatus[key]; !ok {
			t.Fatalf("missing CheckToolsStatus entry %s", key)
		}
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

	handler := newMediaHandler()

	// Verify embedded favicon
	icoReq := httptest.NewRequest(http.MethodGet, "/favicon.ico", nil)
	icoRec := httptest.NewRecorder()
	handler.ServeHTTP(icoRec, icoReq)
	if icoRec.Code != http.StatusOK || icoRec.Body.Len() == 0 {
		t.Fatalf("expected embedded favicon 200 OK, got %d (len=%d)", icoRec.Code, icoRec.Body.Len())
	}

	// Verify bounded chunked streaming for large files on open-ended Range: bytes=0-
	largeSize := maxMediaChunk*2 + 12345
	largeFile := filepath.Join(t.TempDir(), "large.mp4")
	largeBuf := make([]byte, largeSize)
	for i := range largeBuf {
		largeBuf[i] = byte(i % 251)
	}
	if err := os.WriteFile(largeFile, largeBuf, 0o644); err != nil {
		t.Fatal(err)
	}

	openRangeReq := httptest.NewRequest(http.MethodGet, "/api/media?path="+url.QueryEscape(largeFile), nil)
	openRangeReq.Header.Set("Range", "bytes=0-")
	openRangeRec := httptest.NewRecorder()
	handler.ServeHTTP(openRangeRec, openRangeReq)

	if openRangeRec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content for open-ended Range, got %d", openRangeRec.Code)
	}
	if int64(openRangeRec.Body.Len()) != maxMediaChunk {
		t.Fatalf("expected response capped to maxMediaChunk (%d), got %d", maxMediaChunk, openRangeRec.Body.Len())
	}
	wantCR := fmt.Sprintf("bytes 0-%d/%d", maxMediaChunk-1, largeSize)
	if gotCR := openRangeRec.Header().Get("Content-Range"); gotCR != wantCR {
		t.Fatalf("Content-Range = %q, want %q", gotCR, wantCR)
	}
	if cc := openRangeRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control=no-store, got %q", cc)
	}

	// Verify suffix range (e.g., moov atom at end of MP4)
	suffixReq := httptest.NewRequest(http.MethodGet, "/api/media?path="+url.QueryEscape(largeFile), nil)
	suffixReq.Header.Set("Range", "bytes=-100")
	suffixRec := httptest.NewRecorder()
	handler.ServeHTTP(suffixRec, suffixReq)
	if suffixRec.Code != http.StatusPartialContent || suffixRec.Body.Len() != 100 {
		t.Fatalf("expected 206 with 100 bytes for suffix range, got %d len=%d", suffixRec.Code, suffixRec.Body.Len())
	}

	// Verify HEAD returns total size with empty body
	headReq := httptest.NewRequest(http.MethodHead, "/api/media?path="+url.QueryEscape(largeFile), nil)
	headRec := httptest.NewRecorder()
	handler.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("expected HEAD 200 with empty body, got %d len=%d", headRec.Code, headRec.Body.Len())
	}

	// Verify thumbnail handler rejects missing/non-video files cleanly
	thumbReq := httptest.NewRequest(http.MethodGet, "/api/thumb?path="+url.QueryEscape(filepath.Join(t.TempDir(), "missing.mp4")), nil)
	thumbRec := httptest.NewRecorder()
	handler.ServeHTTP(thumbRec, thumbReq)
	if thumbRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing thumb target, got %d", thumbRec.Code)
	}
}
