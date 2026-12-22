package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"yt-dlp-manager/internal/manager"
	"yt-dlp-manager/internal/models"
	"yt-dlp-manager/internal/paths"
	"yt-dlp-manager/internal/procutil"
	"yt-dlp-manager/internal/store"
	"yt-dlp-manager/internal/updater"
	"yt-dlp-manager/internal/ytdlp"
)

const (
	appRepositoryURL    = "https://github.com/LOOKrecy/yt-dlp-manager"
	appLatestReleaseAPI = "https://api.github.com/repos/LOOKrecy/yt-dlp-manager/releases/latest"
)

var versionDigitsRe = regexp.MustCompile(`\d+`)

type App struct {
	ctx      context.Context
	manager  *manager.ProcessManager
	updating atomic.Bool
}

func NewApp() *App {
	return &App{
		manager: manager.NewProcessManager(),
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	cfg := store.LoadConfig()
	a.manager.Configure(cfg.MaxConcurrent)
	_ = paths.EnvironmentStatus(false)

	a.fitWindowToScreen(ctx)
	a.SetWindowTheme(cfg.Theme)

	a.manager.SetEventSink(func(eventType string, payload map[string]any) {
		if a.ctx != nil {
			wailsRuntime.EventsEmit(a.ctx, eventType, payload)
		}
	})
}

func (a *App) fitWindowToScreen(ctx context.Context) {
	screens, err := wailsRuntime.ScreenGetAll(ctx)
	if err != nil || len(screens) == 0 {
		return
	}
	targetScreen := screens[0]
	for _, sc := range screens {
		if sc.IsCurrent || sc.IsPrimary {
			targetScreen = sc
			if sc.IsCurrent {
				break
			}
		}
	}
	sw := targetScreen.Size.Width
	sh := targetScreen.Size.Height
	if sw <= 0 || sh <= 0 {
		return
	}
	maxW := sw - 48
	maxH := sh - 88
	if maxW < 640 {
		maxW = sw
	}
	if maxH < 480 {
		maxH = sh
	}
	w, h := 1240, 800
	if w > maxW {
		w = maxW
	}
	if h > maxH {
		h = maxH
	}
	minW, minH := 720, 520
	if minW > maxW {
		minW = maxW
	}
	if minH > maxH {
		minH = maxH
	}
	wailsRuntime.WindowSetMinSize(ctx, minW, minH)
	wailsRuntime.WindowSetSize(ctx, w, h)
	wailsRuntime.WindowCenter(ctx)
}

func (a *App) shutdown(ctx context.Context) {
	a.manager.Shutdown()
}

func (a *App) emitEvent(eventType string, payload map[string]any) {
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, eventType, payload)
	}
}

func (a *App) SetWindowTheme(theme string) {
	if a.ctx == nil {
		return
	}
	if strings.EqualFold(strings.TrimSpace(theme), "dark") {
		wailsRuntime.WindowSetDarkTheme(a.ctx)
		wailsRuntime.WindowSetBackgroundColour(a.ctx, 15, 23, 42, 255)
	} else {
		wailsRuntime.WindowSetLightTheme(a.ctx)
		wailsRuntime.WindowSetBackgroundColour(a.ctx, 241, 245, 249, 255)
	}
}

func (a *App) GetAppVersion() string {
	v := strings.TrimSpace(embeddedVersion)
	if v == "" {
		return "0.1.0"
	}
	return v
}

func versionParts(v string) []int {
	cleaned := strings.TrimLeft(strings.TrimSpace(v), "vV")
	matches := versionDigitsRe.FindAllString(cleaned, -1)
	parts := make([]int, 0, len(matches))
	for _, m := range matches {
		n, err := strconv.Atoi(m)
		if err == nil {
			parts = append(parts, n)
		}
	}
	return parts
}

func isNewerVersion(remote, local string) bool {
	rp := versionParts(remote)
	lp := versionParts(local)
	if len(rp) == 0 || len(lp) == 0 {
		return false
	}
	width := len(rp)
	if len(lp) > width {
		width = len(lp)
	}
	for i := 0; i < width; i++ {
		rv, lv := 0, 0
		if i < len(rp) {
			rv = rp[i]
		}
		if i < len(lp) {
			lv = lp[i]
		}
		if rv != lv {
			return rv > lv
		}
	}
	return false
}

func (a *App) CheckAppUpdate() models.AppUpdateResponse {
	current := a.GetAppVersion()
	resp := models.AppUpdateResponse{
		CurrentVersion: current,
		RepositoryURL:  appRepositoryURL,
		ReleaseURL:     appRepositoryURL + "/releases",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, appLatestReleaseAPI, nil)
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "yt-dlp-manager/"+current)

	client := &http.Client{Timeout: 10 * time.Second}
	httpResp, err := client.Do(req)
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode == http.StatusNotFound {
		resp.NoReleases = true
		return resp
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		resp.Error = fmt.Sprintf("GitHub API HTTP %d", httpResp.StatusCode)
		return resp
	}

	var release struct {
		TagName     string `json:"tag_name"`
		Name        string `json:"name"`
		HTMLURL     string `json:"html_url"`
		PublishedAt string `json:"published_at"`
		Assets      []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Size               int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(httpResp.Body, 1<<20)).Decode(&release); err != nil {
		resp.Error = err.Error()
		return resp
	}

	latest := strings.TrimSpace(release.TagName)
	if latest == "" {
		latest = strings.TrimSpace(release.Name)
	}
	if latest == "" {
		resp.NoReleases = true
		return resp
	}
	resp.LatestVersion = latest
	if release.HTMLURL != "" {
		resp.ReleaseURL = release.HTMLURL
	}
	resp.PublishedAt = release.PublishedAt
	resp.UpdateAvailable = isNewerVersion(latest, current)

	for _, asset := range release.Assets {
		lowerName := strings.ToLower(strings.TrimSpace(asset.Name))
		switch lowerName {
		case "yt-dlp-manager.exe":
			if updater.IsAllowedDownloadURL(asset.BrowserDownloadURL) {
				resp.AssetName = asset.Name
				resp.AssetURL = asset.BrowserDownloadURL
				resp.AssetSize = asset.Size
			}
		case "sha256sums.txt":
			if updater.IsAllowedDownloadURL(asset.BrowserDownloadURL) {
				resp.ChecksumURL = asset.BrowserDownloadURL
			}
		}
	}
	resp.CanSelfUpdate = resp.UpdateAvailable && resp.AssetURL != "" && resp.ChecksumURL != ""
	return resp
}

func (a *App) StartAppUpdate() error {
	if !a.updating.CompareAndSwap(false, true) {
		return errors.New("Обновление уже выполняется")
	}

	release := a.CheckAppUpdate()
	if release.Error != "" {
		a.updating.Store(false)
		return fmt.Errorf("Не удалось проверить релиз на GitHub: %s", release.Error)
	}
	if !release.UpdateAvailable {
		a.updating.Store(false)
		return errors.New("У вас уже установлена актуальная версия")
	}
	if !release.CanSelfUpdate {
		a.updating.Store(false)
		return errors.New("В релизе отсутствуют yt-dlp-manager.exe или SHA256SUMS.txt для безопасного автообновления")
	}

	err := updater.ApplyUpdate(context.Background(), updater.ApplyOptions{
		AssetName:   release.AssetName,
		AssetURL:    release.AssetURL,
		AssetSize:   release.AssetSize,
		ChecksumURL: release.ChecksumURL,
		UserAgent:   "yt-dlp-manager/" + release.CurrentVersion,
		OnProgress: func(ev updater.ProgressEvent) {
			a.emitEvent("app_update", map[string]any{
				"stage":      ev.Stage,
				"downloaded": ev.Downloaded,
				"total":      ev.Total,
				"percent":    ev.Percent,
				"message":    ev.Message,
			})
		},
	})
	if err != nil {
		a.updating.Store(false)
		a.emitEvent("app_update", map[string]any{
			"stage":   "error",
			"message": err.Error(),
		})
		return err
	}

	// New verified binary has already been swapped in and launched.
	// Gracefully shut down current instance after UI receives the restarting event.
	go func() {
		time.Sleep(250 * time.Millisecond)
		a.manager.Shutdown()
		if a.ctx != nil {
			wailsRuntime.Quit(a.ctx)
		}
	}()
	return nil
}

func (a *App) GetConfig() models.ConfigResponse {
	return models.ConfigResponse{
		Config:  store.LoadConfig(),
		Notices: store.Notices(),
	}
}

func (a *App) SaveConfig(cfg models.AppConfig) (models.ConfigResponse, error) {
	cfg.Normalize()
	if err := store.SaveConfig(cfg); err != nil {
		return models.ConfigResponse{}, err
	}
	a.manager.Configure(cfg.MaxConcurrent)
	return models.ConfigResponse{
		Config:  cfg,
		Notices: store.Notices(),
	}, nil
}

func (a *App) CheckToolsStatus() map[string]any {
	return paths.ToolsStatus()
}

func (a *App) OpenBinFolder() error {
	_ = paths.EnsureProjectDirs()
	return paths.OpenWithSystem(paths.BinDir())
}

func (a *App) SelectToolExecutable(toolKey string) (string, error) {
	if a.ctx == nil {
		return "", errors.New("Окно приложения ещё не инициализировано")
	}
	cfg := store.LoadConfig()
	isEN := cfg.Language == "en"

	var exePattern, title string
	switch toolKey {
	case "yt_dlp":
		exePattern = "yt-dlp*.exe;*.exe"
		title = "Укажите расположение yt-dlp.exe"
		if isEN {
			title = "Locate yt-dlp.exe"
		}
	case "ffmpeg":
		exePattern = "ffmpeg*.exe;*.exe"
		title = "Укажите расположение ffmpeg.exe"
		if isEN {
			title = "Locate ffmpeg.exe"
		}
	case "ffprobe":
		exePattern = "ffprobe*.exe;*.exe"
		title = "Укажите расположение ffprobe.exe"
		if isEN {
			title = "Locate ffprobe.exe"
		}
	case "deno":
		exePattern = "deno*.exe;*.exe"
		title = "Укажите расположение deno.exe"
		if isEN {
			title = "Locate deno.exe"
		}
	default:
		return "", fmt.Errorf("Неизвестный инструмент: %s", toolKey)
	}

	allLabel := "Все файлы (*.*)"
	if isEN {
		allLabel = "All files (*.*)"
	}

	selected, err := wailsRuntime.OpenFileDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title:            title,
		DefaultDirectory: paths.BinDir(),
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "Executable (" + exePattern + ")", Pattern: exePattern},
			{DisplayName: allLabel, Pattern: "*.*"},
		},
	})
	if err != nil || strings.TrimSpace(selected) == "" {
		return "", err
	}
	if !paths.FileExists(selected) {
		return "", fmt.Errorf("Файл не найден: %s", selected)
	}

	switch toolKey {
	case "yt_dlp":
		cfg.YtDlpPath = selected
	case "ffmpeg":
		cfg.FfmpegPath = selected
		// Auto-detect sibling ffprobe.exe in the same directory if ffprobe is missing.
		if !paths.ResolveFfprobe().Exists {
			sibling := filepath.Join(filepath.Dir(selected), "ffprobe.exe")
			if paths.FileExists(sibling) {
				cfg.FfprobePath = sibling
			}
		}
	case "ffprobe":
		cfg.FfprobePath = selected
		if !paths.ResolveFfmpeg().Exists {
			sibling := filepath.Join(filepath.Dir(selected), "ffmpeg.exe")
			if paths.FileExists(sibling) {
				cfg.FfmpegPath = sibling
			}
		}
	case "deno":
		cfg.DenoPath = selected
	}

	if err := store.SaveConfig(cfg); err != nil {
		return "", err
	}
	return selected, nil
}

func (a *App) ClearToolPath(toolKey string) (models.ConfigResponse, error) {
	cfg := store.LoadConfig()
	switch toolKey {
	case "yt_dlp":
		cfg.YtDlpPath = ""
	case "ffmpeg":
		cfg.FfmpegPath = ""
	case "ffprobe":
		cfg.FfprobePath = ""
	case "deno":
		cfg.DenoPath = ""
	default:
		return models.ConfigResponse{}, fmt.Errorf("Неизвестный инструмент: %s", toolKey)
	}
	if err := store.SaveConfig(cfg); err != nil {
		return models.ConfigResponse{}, err
	}
	return models.ConfigResponse{
		Config:  cfg,
		Notices: store.Notices(),
	}, nil
}

func (a *App) GetAvailableLocales() []models.LocaleInfo {
	entries, err := fs.ReadDir(embeddedAssets, "frontend/locales")
	if err != nil {
		return []models.LocaleInfo{{Code: "ru", Name: "Russian", NativeName: "Русский"}}
	}

	type localeMetaEnvelope struct {
		Meta struct {
			Code       string `json:"code"`
			Name       string `json:"name"`
			NativeName string `json:"native_name"`
		} `json:"_meta"`
	}

	locales := make([]models.LocaleInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		raw, readErr := fs.ReadFile(embeddedAssets, "frontend/locales/"+entry.Name())
		if readErr != nil {
			continue
		}
		var env localeMetaEnvelope
		if jsonErr := json.Unmarshal(raw, &env); jsonErr != nil {
			continue
		}
		code := strings.TrimSpace(strings.ToLower(env.Meta.Code))
		if code == "" {
			code = strings.TrimSuffix(strings.ToLower(entry.Name()), ".json")
		}
		name := strings.TrimSpace(env.Meta.Name)
		if name == "" {
			name = strings.ToUpper(code)
		}
		nativeName := strings.TrimSpace(env.Meta.NativeName)
		if nativeName == "" {
			nativeName = name
		}
		locales = append(locales, models.LocaleInfo{
			Code:       code,
			Name:       name,
			NativeName: nativeName,
		})
	}

	sort.Slice(locales, func(i, j int) bool {
		priority := func(code string) int {
			switch code {
			case "ru":
				return 0
			case "en":
				return 1
			default:
				return 2
			}
		}
		pi, pj := priority(locales[i].Code), priority(locales[j].Code)
		if pi != pj {
			return pi < pj
		}
		return locales[i].Code < locales[j].Code
	})
	return locales
}

func (a *App) GetEnvironment(includeVersions bool) map[string]any {
	return paths.EnvironmentStatus(includeVersions)
}

func (a *App) GetImpersonateTargets() models.ImpersonateTargetsResponse {
	ytRes := paths.ResolveYtDlp()
	if !ytRes.Exists {
		return models.ImpersonateTargetsResponse{Targets: ytdlp.FallbackImpersonateTargets, Fallback: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	cmd := procutil.CommandContext(ctx, ytRes.Path, "--list-impersonate-targets")
	out, err := cmd.Output()
	if err != nil {
		return models.ImpersonateTargetsResponse{Targets: ytdlp.FallbackImpersonateTargets, Fallback: true}
	}
	stdout := procutil.DecodeProcessOutput(out)
	var targets []string
	for _, line := range strings.Split(stdout, "\n") {
		text := strings.TrimSpace(line)
		lower := strings.ToLower(text)
		if text != "" && !strings.HasPrefix(text, "-") && !strings.Contains(text, " ") &&
			lower != "available" && lower != "impersonate" && lower != "targets:" {
			targets = append(targets, strings.TrimRight(text, ":"))
		}
	}
	if len(targets) == 0 {
		return models.ImpersonateTargetsResponse{Targets: ytdlp.FallbackImpersonateTargets, Fallback: true}
	}
	return models.ImpersonateTargetsResponse{Targets: targets, Fallback: false}
}

func (a *App) GetFormats(req models.FormatRequest) (models.FormatResponse, error) {
	command, err := ytdlp.BuildFormatCommand(req)
	if err != nil {
		a.manager.Emit("log", fmt.Sprintf("Ошибка запроса форматов: %v", err), "", nil)
		return models.FormatResponse{}, err
	}
	safeCommand := ytdlp.QuoteCommand(ytdlp.RedactArgs(command))
	a.manager.Emit("log", "Команда запроса форматов: "+safeCommand, "", nil)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	cmd := procutil.CommandContext(ctx, command[0], command[1:]...)
	var stderrBuf strings.Builder
	stdoutBytes, runErr := runCaptureSeparate(cmd, &stderrBuf)

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return models.FormatResponse{}, errors.New("yt-dlp не ответил за 120 секунд")
	}

	stdout := procutil.DecodeProcessOutput(stdoutBytes)
	stderr := ytdlp.RedactDiagnosticText(stderrBuf.String())
	diagTail := lastLines(stderr, 40)

	if runErr != nil {
		code := exitCode(runErr)
		if code == 127 {
			return models.FormatResponse{}, runErr
		}
		return models.FormatResponse{
			Success:    false,
			Formats:    []models.FormatItem{},
			Diagnostic: map[string]any{},
			Stderr:     diagTail,
			Command:    safeCommand,
			Error:      fmt.Sprintf("yt-dlp metadata завершился с кодом %d: %s", code, diagTail),
		}, nil
	}

	formats, diagnostic, parseErr := ytdlp.ParseFormatsMetadata(stdout)
	if parseErr != nil {
		return models.FormatResponse{}, parseErr
	}
	return models.FormatResponse{
		Success:    true,
		Formats:    formats,
		Diagnostic: diagnostic,
		Command:    safeCommand,
		Stderr:     diagTail,
		Error:      "",
	}, nil
}

func (a *App) probeOutputPath(req models.DownloadRequest) (string, string, string) {
	if strings.TrimSpace(req.FilenameTemplate) != "" {
		if dir, err := paths.EnsureWritableDirectory(req.DownloadDir); err == nil {
			if tmpl, err := paths.BuildOutputTemplate(dir, req.FilenameTemplate); err == nil {
				if existing := findExistingByTemplate(tmpl, req); existing != "" {
					return existing, "", ""
				}
				return "", "", ""
			}
		}
	}

	command, err := ytdlp.BuildOutputProbeCommand(req)
	if err != nil {
		return "", "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	cmd := procutil.CommandContext(ctx, command[0], command[1:]...)
	var stderrBuf strings.Builder
	stdoutBytes, runErr := runCaptureSeparate(cmd, &stderrBuf)
	stdout := procutil.DecodeProcessOutput(stdoutBytes)
	rawOutput := stdout + stderrBuf.String()
	quoted := ytdlp.QuoteCommand(ytdlp.RedactArgs(command))

	if runErr != nil {
		return "", rawOutput, quoted
	}
	for _, line := range strings.Split(stdout, "\n") {
		text := ytdlp.DecodePrintedPath(line)
		if text != "" {
			return text, rawOutput, quoted
		}
	}
	return "", rawOutput, quoted
}

func findExistingByTemplate(template string, req models.DownloadRequest) string {
	dir := filepath.Dir(template)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	prefix := strings.ToLower(strings.ReplaceAll(strings.TrimSuffix(filepath.Base(template), "%(ext)s"), "%%", "%"))
	allowedExts := map[string]bool{}
	if req.DownloadMode == "audio" {
		allowedExts[strings.ToLower(req.AudioFormat)] = true
	} else {
		for _, ext := range []string{"mp4", "m4a", "mkv", "webm", "mp3", "opus", "wav", "ogg", "mov", "avi", "flac", "aac"} {
			allowedExts[ext] = true
		}
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := strings.ToLower(entry.Name())
		if strings.HasPrefix(name, prefix) && allowedExts[name[len(prefix):]] {
			return filepath.Join(dir, entry.Name())
		}
	}
	return ""
}

func (a *App) StartDownload(req models.DownloadRequest) (models.StartDownloadResponse, error) {
	req.Normalize()
	if err := ytdlp.ValidateDownloadRequest(req); err != nil {
		a.manager.Emit("log", fmt.Sprintf("Ошибка запуска загрузки: %v", err), "", nil)
		return models.StartDownloadResponse{}, err
	}

	if req.ConflictPolicy == "ask" || req.ConflictPolicy == "rename" {
		probedPath, rawOutput, cmdStr := a.probeOutputPath(req)
		if probedPath != "" && paths.FileExists(probedPath) {
			suggested, err := ytdlp.SuggestNonConflictingFilename(probedPath)
			if err != nil {
				return models.StartDownloadResponse{}, err
			}
			suggestedTemplate := ytdlp.TemplateNameFromPath(suggested)
			if req.ConflictPolicy == "ask" {
				return models.StartDownloadResponse{
					Success:           false,
					Conflict:          true,
					Path:              probedPath,
					SuggestedPath:     suggested,
					SuggestedTemplate: suggestedTemplate,
					RawOutput:         rawOutput,
					Command:           cmdStr,
				}, nil
			}
			req.FilenameTemplate = suggestedTemplate
		}
	}

	existing := store.LoadConfig()
	cfg := req.AppConfig
	cfg.LastURL = req.URL
	if cfg.YtDlpPath == "" {
		cfg.YtDlpPath = existing.YtDlpPath
	}
	if cfg.FfmpegPath == "" {
		cfg.FfmpegPath = existing.FfmpegPath
	}
	if cfg.FfprobePath == "" {
		cfg.FfprobePath = existing.FfprobePath
	}
	if cfg.DenoPath == "" {
		cfg.DenoPath = existing.DenoPath
	}
	_ = store.SaveConfig(cfg)
	a.manager.Configure(cfg.MaxConcurrent)

	jobID, err := a.manager.StartDownload(req)
	if err != nil {
		var conflictErr *manager.ConflictError
		if errors.As(err, &conflictErr) {
			return models.StartDownloadResponse{
				Success:     false,
				JobConflict: &conflictErr.Detail,
			}, nil
		}
		a.manager.Emit("log", fmt.Sprintf("Ошибка запуска загрузки: %v", err), "", nil)
		return models.StartDownloadResponse{}, err
	}
	return models.StartDownloadResponse{
		Success:  true,
		JobID:    jobID,
		Conflict: false,
	}, nil
}

func (a *App) StopDownload(jobID string) models.ActionResponse {
	stopped := a.manager.Stop(jobID)
	msg := "Нет активной загрузки"
	if stopped {
		msg = "Загрузка остановлена"
	}
	return models.ActionResponse{Success: stopped, Message: msg}
}

func (a *App) RetryDownload(jobID string) (models.ActionResponse, error) {
	ok, err := a.manager.Retry(jobID)
	if err != nil {
		var conflictErr *manager.ConflictError
		if errors.As(err, &conflictErr) {
			return models.ActionResponse{
				Success:     false,
				JobConflict: &conflictErr.Detail,
			}, nil
		}
		return models.ActionResponse{}, err
	}
	msg := "Повтор сейчас недоступен"
	if ok {
		msg = "Повтор запрошен"
	}
	return models.ActionResponse{Success: ok, Message: msg}, nil
}

func (a *App) GetJobs() models.JobsSnapshot {
	return a.manager.Snapshot()
}

func (a *App) GetJobLog(jobID string, limit int, offset int) (models.LogTailResponse, error) {
	if !a.manager.HasJob(jobID) {
		return models.LogTailResponse{}, errors.New("Задание не найдено")
	}
	return a.manager.LogTail(jobID, limit, offset), nil
}

func (a *App) ClearLogs() models.ActionResponse {
	a.manager.ClearLogs()
	return models.ActionResponse{Success: true}
}

func (a *App) GetHistory() models.HistoryResponse {
	return models.HistoryResponse{History: store.LoadHistory()}
}

func (a *App) GetAvailableResults() models.AvailableResultsResponse {
	history := store.LoadHistory()
	items := make([]models.AvailableResultItem, 0, len(history))
	seen := make(map[string]bool)

	for _, entry := range history {
		if entry.Status != "success" || strings.TrimSpace(entry.OutputFile) == "" {
			continue
		}
		resolved := paths.ResolveUserPath(entry.OutputFile, "")
		stat, err := os.Stat(resolved)
		if err != nil || stat.IsDir() {
			continue
		}
		pathKey := paths.WindowsPathKey(resolved)
		if seen[pathKey] {
			continue
		}
		seen[pathKey] = true

		ext := strings.ToLower(filepath.Ext(resolved))
		previewType := ""
		isVideo := videoExts[ext]
		isAudio := audioExts[ext]
		if playableVideoExts[ext] {
			previewType = "video"
		} else if isAudio {
			previewType = "audio"
		} else if isVideo {
			previewType = "video"
		}

		ver := stat.ModTime().UnixNano()
		thumbURL := ""
		if isVideo {
			thumbURL = fmt.Sprintf("/api/thumb?path=%s&v=%d", url.QueryEscape(resolved), ver)
		}

		fileName := filepath.Base(resolved)
		title := strings.TrimSpace(entry.Title)
		if title == "" {
			title = ytdlp.TemplateNameFromPath(resolved)
		}

		fmtDisplay := entry.Format
		if entry.ResolvedFormat != "" && entry.ResolvedFormat != entry.Format {
			if fmtDisplay != "" {
				fmtDisplay = fmtDisplay + " (" + entry.ResolvedFormat + ")"
			} else {
				fmtDisplay = entry.ResolvedFormat
			}
		}

		items = append(items, models.AvailableResultItem{
			ID:           entry.ID,
			Title:        title,
			File:         resolved,
			FileName:     fileName,
			Folder:       filepath.Dir(resolved),
			Size:         stat.Size(),
			Datetime:     entry.Datetime,
			Mode:         entry.Mode,
			Format:       fmtDisplay,
			URL:          entry.URL,
			PreviewType:  previewType,
			PreviewURL:   fmt.Sprintf("/api/media?path=%s&v=%d", url.QueryEscape(resolved), ver),
			ThumbnailURL: thumbURL,
			IsVideo:      isVideo,
			IsAudio:      isAudio,
		})
	}

	return models.AvailableResultsResponse{Items: items}
}

func (a *App) ProbeMediaInfo(targetPath string) (models.MediaProbeResponse, error) {
	resolved := paths.ResolveUserPath(targetPath, "")
	stat, err := os.Stat(resolved)
	if err != nil || stat.IsDir() {
		return models.MediaProbeResponse{}, fmt.Errorf("Файл не найден: %s", resolved)
	}
	probeRes := paths.ResolveFfprobe()
	if !probeRes.Exists {
		return models.MediaProbeResponse{}, errors.New("ffprobe.exe не найден")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := procutil.CommandContext(
		ctx,
		probeRes.Path,
		"-v", "error",
		"-show_entries", "format=duration,size:stream=codec_type,width,height",
		"-of", "json",
		resolved,
	)
	out, runErr := cmd.Output()
	if runErr != nil {
		return models.MediaProbeResponse{}, fmt.Errorf("Не удалось получить метаданные видео: %v", runErr)
	}

	var parsed struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			CodecType string `json:"codec_type"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return models.MediaProbeResponse{}, fmt.Errorf("Некорректный ответ ffprobe: %v", err)
	}

	dur, _ := strconv.ParseFloat(strings.TrimSpace(parsed.Format.Duration), 64)
	resp := models.MediaProbeResponse{
		Duration: dur,
		Size:     stat.Size(),
	}
	for _, st := range parsed.Streams {
		if st.CodecType == "video" {
			resp.HasVideo = true
			resp.Width = st.Width
			resp.Height = st.Height
			break
		}
	}
	return resp, nil
}

const (
	fragmentEdgeToleranceSec = 0.05
	minFragmentDurationSec   = 0.05
)

func runFfmpegCommand(ctx context.Context, args []string) error {
	cmd := procutil.CommandContext(ctx, args[0], args[1:]...)
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(procutil.DecodeProcessOutput(out))
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}

func probeNearestKeyframeInRange(filePath string, targetSec, minSec, maxSec float64) (float64, bool) {
	if maxSec < minSec {
		return targetSec, false
	}
	kfCtx, kfCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer kfCancel()
	kfCmdArgs := ytdlp.BuildKeyframeWindowProbeCommand(filePath, targetSec)
	kfCmd := procutil.CommandContext(kfCtx, kfCmdArgs[0], kfCmdArgs[1:]...)
	kfOut, kfErr := kfCmd.Output()
	if kfErr != nil {
		return targetSec, false
	}
	snapped, ok, parseErr := ytdlp.FindNearestKeyframeInRange(procutil.DecodeProcessOutput(kfOut), targetSec, minSec, maxSec)
	if parseErr != nil || !ok {
		return targetSec, false
	}
	return snapped, true
}

func ensureLeadingKeyframe(filePath string) float64 {
	probeCtx, probeCancel := context.WithTimeout(context.Background(), 30*time.Second)
	probeArgs := ytdlp.BuildFrameProbeCommand(filePath)
	probeCmd := procutil.CommandContext(probeCtx, probeArgs[0], probeArgs[1:]...)
	probeOut, probeErr := probeCmd.Output()
	probeCancel()
	if probeErr != nil {
		return 0
	}
	firstTS, _, err := ytdlp.FindFirstDecodedKeyframe(procutil.DecodeProcessOutput(probeOut))
	if err != nil || !ytdlp.NeedsKeyframeTrim(firstTS) {
		return 0
	}
	fixArgs, fixTmp := ytdlp.BuildKeyframeTrimCommand(filePath, *firstTS)
	defer func() { _ = os.Remove(fixTmp) }()
	fixCtx, fixCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	fixErr := runFfmpegCommand(fixCtx, fixArgs)
	fixCancel()
	if fixErr != nil {
		return 0
	}
	if fixStat, sErr := os.Stat(fixTmp); sErr == nil && fixStat.Size() > 0 {
		if os.Rename(fixTmp, filePath) == nil {
			return *firstTS
		}
	}
	return 0
}

func (a *App) TrimVideo(req models.TrimVideoRequest) (models.TrimVideoResponse, error) {
	resolved := paths.ResolveUserPath(req.FilePath, "")
	if !paths.FileExists(resolved) {
		return models.TrimVideoResponse{}, fmt.Errorf("Файл не найден: %s", resolved)
	}
	if !paths.ResolveFfmpeg().Exists {
		return models.TrimVideoResponse{}, errors.New("ffmpeg.exe не найден")
	}
	if !paths.ResolveFfprobe().Exists {
		return models.TrimVideoResponse{}, errors.New("ffprobe.exe не найден")
	}

	mediaInfo, probeErr := a.ProbeMediaInfo(resolved)
	if probeErr != nil {
		return models.TrimVideoResponse{}, probeErr
	}
	totalDur := mediaInfo.Duration

	if req.StartSeconds < 0 {
		req.StartSeconds = 0
	}
	if totalDur > 0 && req.EndSeconds > totalDur {
		req.EndSeconds = totalDur
	}
	if req.EndSeconds <= req.StartSeconds+minFragmentDurationSec {
		return models.TrimVideoResponse{}, errors.New("Конец фрагмента должен быть больше начала")
	}

	dir := filepath.Dir(resolved)
	ext := filepath.Ext(resolved)
	nonce := time.Now().UnixNano()
	tmpPath := filepath.Join(dir, fmt.Sprintf(".ytm-trim-%d%s", nonce, ext))
	defer func() { _ = os.Remove(tmpPath) }()

	trimCtx, trimCancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer trimCancel()

	mode := strings.TrimSpace(strings.ToLower(req.Mode))
	if mode == "" {
		mode = "remove"
	}

	var effectiveStart, effectiveEnd float64
	var operation string

	if mode == "remove" {
		if totalDur <= minFragmentDurationSec {
			return models.TrimVideoResponse{}, errors.New("Не удалось определить длительность видео")
		}
		cutStart := req.StartSeconds
		cutEnd := req.EndSeconds

		atStart := cutStart <= fragmentEdgeToleranceSec
		atEnd := cutEnd >= totalDur-fragmentEdgeToleranceSec
		if atStart && atEnd {
			return models.TrimVideoResponse{}, errors.New("Нельзя удалить всё видео целиком")
		}

		effectiveStart = cutStart
		effectiveEnd = cutEnd

		if !atEnd {
			minEndKF := minFragmentDurationSec
			if !atStart {
				minEndKF = cutStart + minFragmentDurationSec
			}
			maxEndKF := totalDur - minFragmentDurationSec
			if snappedEnd, ok := probeNearestKeyframeInRange(resolved, cutEnd, minEndKF, maxEndKF); ok {
				effectiveEnd = snappedEnd
			}
			if effectiveEnd >= totalDur-fragmentEdgeToleranceSec {
				atEnd = true
			}
		}

		if !atStart && !atEnd {
			maxStartKF := effectiveEnd - minFragmentDurationSec
			if snappedStart, ok := probeNearestKeyframeInRange(resolved, cutStart, minFragmentDurationSec, maxStartKF); ok {
				effectiveStart = snappedStart
			}
			if effectiveStart <= fragmentEdgeToleranceSec {
				atStart = true
			}
		}

		if atStart && atEnd {
			return models.TrimVideoResponse{}, errors.New("После выравнивания по опорным кадрам не остаётся видео для сохранения. Уменьшите удаляемый фрагмент.")
		}
		if !atStart && !atEnd && effectiveEnd <= effectiveStart+minFragmentDurationSec {
			return models.TrimVideoResponse{}, errors.New("Выделенный фрагмент слишком короткий между опорными кадрами для удаления без перекодирования. Расширьте границы выделения.")
		}

		switch {
		case atStart && !atEnd:
			// Delete from start -> keep [effectiveEnd, totalDur]
			operation = "trim_start"
			args := ytdlp.BuildLosslessTrimToEndCommand(resolved, effectiveEnd, tmpPath)
			if err := runFfmpegCommand(trimCtx, args); err != nil {
				return models.TrimVideoResponse{}, fmt.Errorf("Ошибка обрезки ffmpeg: %v", err)
			}
			effectiveEnd += ensureLeadingKeyframe(tmpPath)

		case !atStart && atEnd:
			// Delete from end -> keep [0, effectiveStart]
			operation = "trim_end"
			if effectiveStart < minFragmentDurationSec {
				return models.TrimVideoResponse{}, errors.New("Остающийся фрагмент слишком короткий")
			}
			args := ytdlp.BuildLosslessTrimCommand(resolved, 0, effectiveStart, tmpPath)
			if err := runFfmpegCommand(trimCtx, args); err != nil {
				return models.TrimVideoResponse{}, fmt.Errorf("Ошибка обрезки ffmpeg: %v", err)
			}

		default:
			// Delete from middle -> split into [0, effectiveStart) and [effectiveEnd, totalDur], then concat
			operation = "cut_middle"
			tmpPart1 := filepath.Join(dir, fmt.Sprintf(".ytm-part1-%d%s", nonce, ext))
			tmpPart2 := filepath.Join(dir, fmt.Sprintf(".ytm-part2-%d%s", nonce, ext))
			tmpList := filepath.Join(dir, fmt.Sprintf(".ytm-concat-%d.txt", nonce))
			defer func() {
				_ = os.Remove(tmpPart1)
				_ = os.Remove(tmpPart2)
				_ = os.Remove(tmpList)
			}()

			part1Dur := math.Max(minFragmentDurationSec, effectiveStart-0.001)
			args1 := ytdlp.BuildLosslessTrimCommand(resolved, 0, part1Dur, tmpPart1)
			if err := runFfmpegCommand(trimCtx, args1); err != nil {
				return models.TrimVideoResponse{}, fmt.Errorf("Ошибка нарезки первой части ffmpeg: %v", err)
			}
			if st, err := os.Stat(tmpPart1); err != nil || st.Size() == 0 {
				return models.TrimVideoResponse{}, errors.New("Первая часть видео пуста или не создана")
			}

			args2 := ytdlp.BuildLosslessTrimToEndCommand(resolved, effectiveEnd, tmpPart2)
			if err := runFfmpegCommand(trimCtx, args2); err != nil {
				return models.TrimVideoResponse{}, fmt.Errorf("Ошибка нарезки второй части ffmpeg: %v", err)
			}
			if st, err := os.Stat(tmpPart2); err != nil || st.Size() == 0 {
				return models.TrimVideoResponse{}, errors.New("Вторая часть видео пуста или не создана")
			}
			effectiveEnd += ensureLeadingKeyframe(tmpPart2)

			listContent := ytdlp.FormatConcatFileList([]string{tmpPart1, tmpPart2})
			if err := os.WriteFile(tmpList, []byte(listContent), 0o644); err != nil {
				return models.TrimVideoResponse{}, fmt.Errorf("Не удалось создать список склейки: %v", err)
			}

			concatArgs := ytdlp.BuildLosslessConcatCommand(tmpList, ext, tmpPath)
			if err := runFfmpegCommand(trimCtx, concatArgs); err != nil {
				return models.TrimVideoResponse{}, fmt.Errorf("Ошибка склейки фрагментов ffmpeg: %v", err)
			}
		}
	} else {
		// Legacy "keep" mode: keep [start, end]
		operation = "keep"
		effectiveStart = req.StartSeconds
		effectiveEnd = req.EndSeconds
		if req.StartSeconds > 0 {
			if snapped, ok := probeNearestKeyframeInRange(resolved, req.StartSeconds, 0, req.EndSeconds-minFragmentDurationSec); ok {
				effectiveStart = snapped
			}
		}
		durationSec := req.EndSeconds - effectiveStart
		if durationSec < minFragmentDurationSec {
			return models.TrimVideoResponse{}, errors.New("Слишком короткий интервал после выравнивания по ключевому кадру")
		}
		trimArgs := ytdlp.BuildLosslessTrimCommand(resolved, effectiveStart, durationSec, tmpPath)
		if err := runFfmpegCommand(trimCtx, trimArgs); err != nil {
			return models.TrimVideoResponse{}, fmt.Errorf("Ошибка обрезки ffmpeg: %v", err)
		}
		effectiveStart += ensureLeadingKeyframe(tmpPath)
	}

	tmpStat, statErr := os.Stat(tmpPath)
	if statErr != nil || tmpStat.Size() == 0 {
		return models.TrimVideoResponse{}, errors.New("Итоговый файл пуст или не создан")
	}

	// Atomically replace original file (short retries in case AV/indexer holds a brief lock)
	var replaceErr error
	for attempt := 0; attempt < 4; attempt++ {
		replaceErr = os.Rename(tmpPath, resolved)
		if replaceErr == nil {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if replaceErr != nil {
		return models.TrimVideoResponse{}, fmt.Errorf("Не удалось перезаписать исходный файл (возможно, он открыт в другой программе): %v", replaceErr)
	}

	newStat, _ := os.Stat(resolved)
	var newSize, mtime int64
	if newStat != nil {
		newSize = newStat.Size()
		mtime = newStat.ModTime().UnixNano()
	}
	newDur := totalDur - (effectiveEnd - effectiveStart)
	if mode == "keep" {
		newDur = effectiveEnd - effectiveStart
	}
	if info, err := a.ProbeMediaInfo(resolved); err == nil && info.Duration > 0 {
		newDur = info.Duration
	}

	return models.TrimVideoResponse{
		Success:        true,
		File:           resolved,
		Size:           newSize,
		Duration:       newDur,
		EffectiveStart: effectiveStart,
		EffectiveEnd:   effectiveEnd,
		Operation:      operation,
		PreviewURL:     fmt.Sprintf("/api/media?path=%s&v=%d", url.QueryEscape(resolved), mtime),
		ThumbnailURL:   fmt.Sprintf("/api/thumb?path=%s&v=%d", url.QueryEscape(resolved), mtime),
	}, nil
}

func (a *App) ClearHistory() models.ActionResponse {
	_ = store.ClearHistory()
	return models.ActionResponse{Success: true}
}

func (a *App) OpenFile(targetPath string) error {
	resolved := paths.ResolveUserPath(targetPath, "")
	return paths.OpenWithSystem(resolved)
}

func (a *App) OpenFolder(targetPath string) error {
	resolved := paths.ResolveUserPath(targetPath, "")
	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("Путь не найден: %s", resolved)
	}
	folder := resolved
	if !info.IsDir() {
		folder = filepath.Dir(resolved)
	}
	return paths.OpenWithSystem(folder)
}

func (a *App) SelectDownloadDir(current string) (string, error) {
	if a.ctx == nil {
		return "", errors.New("Окно приложения ещё не инициализировано")
	}
	startDir := paths.ResolveUserPath(current, paths.DownloadsDir())
	if info, err := os.Stat(startDir); err != nil || !info.IsDir() {
		startDir = paths.ProjectRoot()
	}
	title := "Выберите папку сохранения"
	if store.LoadConfig().Language == "en" {
		title = "Select download folder"
	}
	selected, err := wailsRuntime.OpenDirectoryDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title:            title,
		DefaultDirectory: startDir,
	})
	if err != nil || strings.TrimSpace(selected) == "" {
		return "", err
	}
	return paths.DisplayPath(selected), nil
}

func (a *App) SelectCookiesFile(current string) (string, error) {
	if a.ctx == nil {
		return "", errors.New("Окно приложения ещё не инициализировано")
	}
	startDir := paths.ProjectRoot()
	if strings.TrimSpace(current) != "" {
		candidate := filepath.Dir(paths.ResolveUserPath(current, ""))
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			startDir = candidate
		}
	}
	cfg := store.LoadConfig()
	title := "Выберите cookies-файл"
	allFilesLabel := "Все файлы (*.*)"
	if cfg.Language == "en" {
		title = "Select cookies file"
		allFilesLabel = "All files (*.*)"
	}
	selected, err := wailsRuntime.OpenFileDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title:            title,
		DefaultDirectory: startDir,
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "Cookies (*.txt)", Pattern: "*.txt"},
			{DisplayName: allFilesLabel, Pattern: "*.*"},
		},
	})
	if err != nil || strings.TrimSpace(selected) == "" {
		return "", err
	}
	return selected, nil
}

func (a *App) OpenExternalURL(rawURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(trimmed, "https://") && !strings.HasPrefix(trimmed, "http://") {
		return errors.New("Разрешены только http/https ссылки")
	}
	if a.ctx != nil {
		wailsRuntime.BrowserOpenURL(a.ctx, trimmed)
	}
	return nil
}

func splitToolLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i := 0; i < len(data); i++ {
		if data[i] == '\n' {
			return i + 1, bytes.TrimRight(data[:i], "\r"), nil
		}
		if data[i] == '\r' {
			if i+1 < len(data) && data[i+1] == '\n' {
				return i + 2, data[:i], nil
			}
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (a *App) RunTool(action string) (models.ToolResponse, error) {
	var command []string
	var res paths.ToolResolution

	switch action {
	case "yt-dlp-version":
		res = paths.ResolveYtDlp()
		command = []string{res.Path, "--version"}
	case "ffmpeg-version":
		res = paths.ResolveFfmpeg()
		command = []string{res.Path, "-version"}
	case "deno-version":
		res = paths.ResolveDeno()
		command = []string{res.Path, "--version"}
	case "yt-dlp-update":
		res = paths.ResolveYtDlp()
		command = []string{res.Path, "-U"}
	default:
		return models.ToolResponse{}, fmt.Errorf("Неизвестное действие: %s", action)
	}

	if !res.Exists {
		return models.ToolResponse{}, fmt.Errorf("Инструмент не найден для действия: %s", action)
	}

	quotedCmd := ytdlp.QuoteCommand(command)
	a.emitEvent("tool_log", map[string]any{
		"stage":   "start",
		"action":  action,
		"command": quotedCmd,
	})
	a.manager.Emit("log", "Команда инструмента: "+quotedCmd, "", nil)

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	cmd := procutil.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = paths.ProjectRoot()

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if startErr := cmd.Start(); startErr != nil {
		_ = pw.Close()
		_ = pr.Close()
		a.emitEvent("tool_log", map[string]any{
			"stage":       "done",
			"action":      action,
			"success":     false,
			"return_code": 127,
		})
		return models.ToolResponse{}, startErr
	}

	var outputLines []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		scanner.Split(splitToolLines)
		for scanner.Scan() {
			line := procutil.DecodeProcessOutput(scanner.Bytes())
			if strings.TrimSpace(line) == "" {
				continue
			}
			outputLines = append(outputLines, line)
			a.emitEvent("tool_log", map[string]any{
				"stage":  "line",
				"action": action,
				"line":   line,
			})
			a.manager.Emit("log", line, "", nil)
		}
	}()

	runErr := cmd.Wait()
	_ = pw.Close()
	<-done
	_ = pr.Close()

	code := 0
	if runErr != nil {
		code = exitCode(runErr)
	}

	a.emitEvent("tool_log", map[string]any{
		"stage":       "done",
		"action":      action,
		"success":     code == 0,
		"return_code": code,
	})

	return models.ToolResponse{
		Success:    code == 0,
		Output:     strings.Join(outputLines, "\n"),
		ReturnCode: code,
	}, nil
}

func runCaptureSeparate(cmd *exec.Cmd, stderrBuf *strings.Builder) ([]byte, error) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if stderrBuf != nil {
		stderrBuf.WriteString(procutil.DecodeProcessOutput(stderr.Bytes()))
	}
	return stdout.Bytes(), err
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return 127
}

func lastLines(text string, maxLines int) string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(strings.TrimSpace(normalized), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return ""
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}
