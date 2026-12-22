package manager

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yt-dlp-manager/internal/models"
	"yt-dlp-manager/internal/paths"
	"yt-dlp-manager/internal/ytdlp"
)

func TestUnicodeFormatSelectionAndResumeCheck(t *testing.T) {
	t.Chdir(t.TempDir())
	pm := &ProcessManager{
		jobs:          make(map[string]*DownloadJob),
		reserved:      make(map[string]jobLease),
		partialOwners: make(map[string]string),
		limiter:       newSlotLimiter(2),
	}

	req := models.DownloadRequest{
		AppConfig: models.DefaultConfig(),
		URL:       "https://vkvideo.ru/video-220754053_456248351",
	}
	req.DownloadMode = "manual"
	req.FormatMode = "manual"
	req.SelectedFormat = "dash_sep-6+hls_fmp4-12_2-Оригинал__18__"
	req.Normalize()

	tmpl := `D:\Downloads\Stars3_4(18+).%(ext)s`
	key := paths.WindowsPathKey(tmpl)
	job := &DownloadJob{
		id:             "job-unicode-1",
		request:        req,
		outputTemplate: tmpl,
		status:         "error",
		attempt:        1,
		stage:          "error",
		streamProgress: make(map[string]*streamProgressState),
		cancelCh:       make(chan struct{}),
		retryNowCh:     make(chan struct{}, 1),
	}
	pm.jobs[job.id] = job
	pm.partialOwners[key] = job.id

	// Even before resolvedFormat is set (legacy jobs.json), retry on manual Unicode format must succeed.
	pm.mu.Lock()
	err := pm.checkConflictLocked(key, req, job, tmpl)
	pm.mu.Unlock()
	if err != nil {
		t.Fatalf("expected retry conflict check to succeed for Unicode explicit format, got: %v", err)
	}

	// Selection line with Unicode format ID must populate resolvedFormat & expectedStreams.
	rawSelection := `["dash_sep-6+hls_fmp4-12_2-\u041e\u0440\u0438\u0433\u0438\u043d\u0430\u043b__18__",["dash_sep-6", "hls_fmp4-12_2-\u041e\u0440\u0438\u0433\u0438\u043d\u0430\u043b__18__"]]`
	pm.handleSelectionLine(job, rawSelection)
	if job.resolvedFormat != "dash_sep-6+hls_fmp4-12_2-Оригинал__18__" {
		t.Fatalf("unexpected resolvedFormat: %q", job.resolvedFormat)
	}
	if len(job.expectedStreams) != 2 {
		t.Fatalf("expected 2 expectedStreams, got %v", job.expectedStreams)
	}
}

func TestDiagnosticTailIgnoresProgressFlood(t *testing.T) {
	job := &DownloadJob{}
	job.appendDiag("[download] Got error: HTTPSConnectionPool(host='vk7-14.vkuser.net', port=443): Read timed out.. Giving up after 3 retries")
	job.appendDiag("ERROR:")
	for i := 0; i < 500; i++ {
		job.appendDiag(fmt.Sprintf("__YTM_PROGRESS__%d|154854357|NA|1090568|0|hls_fmp4-12_2-Оригинал__18__", i*1024))
	}

	f := ytdlp.ClassifyFailure("downloading", 1, job.diagnosticTail, false)
	if f.Code != "network" || f.Action != "retry" {
		t.Fatalf("expected network/retry classification after progress flood, got %+v", f)
	}
}

func TestMultiStreamProgressAndLiveSpeedStall(t *testing.T) {
	pm := &ProcessManager{
		jobs:          make(map[string]*DownloadJob),
		reserved:      make(map[string]jobLease),
		partialOwners: make(map[string]string),
		limiter:       newSlotLimiter(2),
	}
	job := &DownloadJob{
		id:              "job-progress-1",
		attemptID:       "att-1",
		status:          "downloading",
		stage:           "downloading",
		expectedStreams: []string{"dash_sep-6", "hls_fmp4-12_2-Оригинал__18__"},
		streamProgress:  make(map[string]*streamProgressState),
		cancelCh:        make(chan struct{}),
		retryNowCh:      make(chan struct{}, 1),
	}

	t0 := time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC)
	// Stream 1: downloads 350 MB of 1500 MB (~23.33%), then stalls/fails.
	pm.handleProgressLineAt(job, "100000000|1500000000|NA|1000000|1400|dash_sep-6", "att-1", t0)
	pm.handleProgressLineAt(job, "350000000|1500000000|NA|1000000|1150|dash_sep-6", "att-1", t0.Add(2*time.Second))

	if job.progress == nil || *job.progress >= 25.0 {
		t.Fatalf("expected partial multi-stream progress < 25%% while only stream 1 reported, got %v", job.progress)
	}
	if job.speed == nil || *job.speed <= 0 {
		t.Fatalf("expected positive live speed during active transfer, got %v", job.speed)
	}

	// Stream 1 stalls: same byte count after > 3s -> speed must drop to 0.
	pm.handleProgressLineAt(job, "350000000|1500000000|NA|1000000|1150|dash_sep-6", "att-1", t0.Add(6*time.Second))
	if job.speed == nil || *job.speed != 0 {
		t.Fatalf("expected live speed 0 when stalled, got %v", job.speed)
	}

	// Stream 2 finishes 150 MB of 150 MB (100% of stream 2).
	// Total across both streams = (350 + 150) / (1500 + 150) = 500 / 1650 = 30.30%, NOT 100%!
	pm.handleProgressLineAt(job, "150000000|150000000|NA|1200000|0|hls_fmp4-12_2-Оригинал__18__", "att-1", t0.Add(10*time.Second))
	if job.progress == nil {
		t.Fatalf("expected non-nil overall progress")
	}
	if *job.progress < 29.0 || *job.progress > 32.0 {
		t.Fatalf("expected overall progress ~30.3%% (not 100%%), got %.2f%%", *job.progress)
	}

	// Resetting attempt runtime state (as on Retry) must clear reason, progress, speed, returnCode.
	rc := 1
	job.reason = "Неизвестная ошибка yt-dlp (код 1)"
	job.returnCode = &rc
	job.resetAttemptRuntimeLocked(true)
	if job.reason != "" || job.returnCode != nil || job.progress != nil || job.speed != nil {
		t.Fatalf("expected clean state after resetAttemptRuntimeLocked, got reason=%q rc=%v progress=%v speed=%v",
			job.reason, job.returnCode, job.progress, job.speed)
	}
}

func TestExistingOutputMatchesCyrillicAndPercent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Папка загрузок")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "Русское видео 100%.mp4")
	if err := os.WriteFile(target, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	tmpl, err := paths.BuildOutputTemplate(dir, "Русское видео 100%")
	if err != nil {
		t.Fatalf("BuildOutputTemplate error: %v", err)
	}
	req := models.DownloadRequest{AppConfig: models.DefaultConfig()}
	got := existingOutput(tmpl, req)
	if got != target {
		t.Fatalf("existingOutput(%q) = %q, want %q", tmpl, got, target)
	}
}
