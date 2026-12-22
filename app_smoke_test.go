package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"yt-dlp-manager/internal/models"
	"yt-dlp-manager/internal/paths"
	"yt-dlp-manager/internal/procutil"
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

	// Verify media handler serves Cyrillic directory and filename cleanly
	cyrDir := filepath.Join(t.TempDir(), "Загрузки видео")
	if err := os.MkdirAll(cyrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cyrFile := filepath.Join(cyrDir, "Тестовый ролик 100%.mp4")
	if err := os.WriteFile(cyrFile, []byte("hello-cyrillic-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	cyrReq := httptest.NewRequest(http.MethodGet, "/api/media?path="+url.QueryEscape(cyrFile), nil)
	cyrRec := httptest.NewRecorder()
	handler.ServeHTTP(cyrRec, cyrReq)
	if cyrRec.Code != http.StatusOK || cyrRec.Body.String() != "hello-cyrillic-media" {
		t.Fatalf("expected 200 for Cyrillic media file, got %d body=%q", cyrRec.Code, cyrRec.Body.String())
	}

	// Verify theme normalization
	cfgTheme := models.DefaultConfig()
	cfgTheme.Theme = "DARK"
	cfgTheme.Normalize()
	if cfgTheme.Theme != "dark" {
		t.Fatalf("expected normalized dark theme, got %q", cfgTheme.Theme)
	}
	cfgTheme.Theme = "invalid"
	cfgTheme.Normalize()
	if cfgTheme.Theme != "light" {
		t.Fatalf("expected fallback light theme, got %q", cfgTheme.Theme)
	}
}

func TestTrimVideoRemoveFragmentOperations(t *testing.T) {
	ff := paths.ResolveFfmpeg()
	fp := paths.ResolveFfprobe()
	if !ff.Exists || !fp.Exists {
		t.Skip("ffmpeg/ffprobe not available")
	}

	app := NewApp()
	tmpDir := t.TempDir()
	sample := filepath.Join(tmpDir, "sample'clip.mp4")

	// Generate a 10-second synthetic H.264 + AAC clip with keyframes every 2s (gop=50 at 25fps)
	genCmd := procutil.Command(
		ff.Path,
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=10:size=320x240:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=10",
		"-c:v", "mpeg4", "-g", "50", "-sc_threshold", "0", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-shortest",
		sample,
	)
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to generate synthetic test video: %v (%s)", err, string(out))
	}

	// 0. Deleting entire video must fail
	if _, err := app.TrimVideo(models.TrimVideoRequest{
		FilePath:     sample,
		StartSeconds: 0,
		EndSeconds:   10,
		Mode:         "remove",
	}); err == nil {
		t.Fatalf("expected error when deleting entire video")
	}

	// 1. Cut middle [2.1, 6.1] -> split [0..2] + [6..10] -> ~6s
	resMid, err := app.TrimVideo(models.TrimVideoRequest{
		FilePath:     sample,
		StartSeconds: 2.1,
		EndSeconds:   6.1,
		Mode:         "remove",
	})
	if err != nil {
		t.Fatalf("middle cut failed: %v", err)
	}
	if resMid.Operation != "cut_middle" {
		t.Fatalf("expected operation cut_middle, got %q", resMid.Operation)
	}
	if resMid.Duration < 5.0 || resMid.Duration > 7.0 {
		t.Fatalf("expected ~6s duration after middle cut, got %.2fs", resMid.Duration)
	}

	// 2. Cut from start [0, 2.0] -> trim_start -> ~4s
	resStart, err := app.TrimVideo(models.TrimVideoRequest{
		FilePath:     sample,
		StartSeconds: 0,
		EndSeconds:   2.0,
		Mode:         "remove",
	})
	if err != nil {
		t.Fatalf("start cut failed: %v", err)
	}
	if resStart.Operation != "trim_start" {
		t.Fatalf("expected operation trim_start, got %q", resStart.Operation)
	}
	if resStart.Duration < 3.0 || resStart.Duration > 5.0 {
		t.Fatalf("expected ~4s duration after start cut, got %.2fs", resStart.Duration)
	}

	// 3. Cut from end [2.0, resStart.Duration] -> trim_end -> ~2s
	resEnd, err := app.TrimVideo(models.TrimVideoRequest{
		FilePath:     sample,
		StartSeconds: 2.0,
		EndSeconds:   resStart.Duration,
		Mode:         "remove",
	})
	if err != nil {
		t.Fatalf("end cut failed: %v", err)
	}
	if resEnd.Operation != "trim_end" {
		t.Fatalf("expected operation trim_end, got %q", resEnd.Operation)
	}
	if resEnd.Duration < 1.5 || resEnd.Duration > 2.5 {
		t.Fatalf("expected ~2s duration after end cut, got %.2fs", resEnd.Duration)
	}
}
