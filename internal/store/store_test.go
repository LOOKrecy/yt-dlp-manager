package store

import (
	"os"
	"path/filepath"
	"testing"

	"yt-dlp-manager/internal/models"
	"yt-dlp-manager/internal/paths"
)

func TestStoreConfigHistoryAndCorruptBackup(t *testing.T) {
	tmp := t.TempDir()
	paths.SetRootForTest(tmp)

	cfg := LoadConfig()
	if cfg.DownloadDir != "Downloads" || cfg.MaxConcurrent != 5 || cfg.Language != "ru" || cfg.SectionTimeUnit != "minutes" {
		t.Fatalf("unexpected default config: %+v", cfg)
	}

	cfg.LastURL = "https://example.com/test"
	cfg.Language = "en"
	cfg.ProxyEnabled = true
	cfg.Proxy = "127.0.0.1:2080"
	cfg.ProxyAuthEnabled = true
	cfg.ProxyUsername = "alice"
	cfg.ProxyPassword = "p@ss:word"
	cfg.SectionTimeUnit = "hours"
	cfg.SectionShowMillis = true
	cfg.MaxConcurrent = 20
	cfg.YtDlpPath = `C:\Tools\yt-dlp.exe`
	cfg.FfmpegPath = `C:\Tools\ffmpeg.exe`
	cfg.FfprobePath = `C:\Tools\ffprobe.exe`
	cfg.DenoPath = `C:\Tools\deno.exe`
	if err := SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}

	reloaded := LoadConfig()
	if reloaded.LastURL != "https://example.com/test" || !reloaded.ProxyEnabled || !reloaded.ProxyAuthEnabled ||
		reloaded.ProxyUsername != "alice" || reloaded.ProxyPassword != "p@ss:word" ||
		reloaded.Language != "en" || reloaded.SectionTimeUnit != "hours" || !reloaded.SectionShowMillis ||
		reloaded.MaxConcurrent != 20 || reloaded.YtDlpPath != `C:\Tools\yt-dlp.exe` ||
		reloaded.FfmpegPath != `C:\Tools\ffmpeg.exe` || reloaded.FfprobePath != `C:\Tools\ffprobe.exe` ||
		reloaded.DenoPath != `C:\Tools\deno.exe` {
		t.Fatalf("reloaded config mismatch: %+v", reloaded)
	}

	if err := AddHistory(models.HistoryEntry{
		ID:            "1",
		JobID:         "job-1",
		URL:           "https://example.com/test",
		Status:        "success",
		SchemaVersion: 2,
	}); err != nil {
		t.Fatalf("AddHistory failed: %v", err)
	}
	hist := LoadHistory()
	if len(hist) != 1 || hist[0].JobID != "job-1" {
		t.Fatalf("unexpected history: %+v", hist)
	}

	if err := os.WriteFile(paths.ConfigPath(), []byte("{broken json"), 0o644); err != nil {
		t.Fatal(err)
	}
	fallback := LoadConfig()
	if fallback.DownloadDir != "Downloads" || fallback.MaxConcurrent != 5 {
		t.Fatalf("expected fallback config after corruption, got %+v", fallback)
	}
	matches, _ := filepath.Glob(filepath.Join(paths.DataDir(), "config.json.corrupt-*"))
	if len(matches) == 0 {
		t.Fatalf("expected corrupt backup file to be created")
	}
}
