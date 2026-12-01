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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"yt-dlp-manager/internal/manager"
	"yt-dlp-manager/internal/models"
	"yt-dlp-manager/internal/paths"
	"yt-dlp-manager/internal/procutil"
	"yt-dlp-manager/internal/store"
	"yt-dlp-manager/internal/ytdlp"
)

type App struct {
	ctx     context.Context
	manager *manager.ProcessManager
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

	a.manager.SetEventSink(func(eventType string, payload map[string]any) {
		if a.ctx != nil {
			wailsRuntime.EventsEmit(a.ctx, eventType, payload)
		}
	})
}

func (a *App) shutdown(ctx context.Context) {
	a.manager.Shutdown()
}

func (a *App) emitEvent(eventType string, payload map[string]any) {
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, eventType, payload)
	}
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
	ytPath := paths.YtDlpPath()
	if !paths.FileExists(ytPath) {
		return models.ImpersonateTargetsResponse{Targets: ytdlp.FallbackImpersonateTargets, Fallback: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	cmd := procutil.CommandContext(ctx, ytPath, "--list-impersonate-targets")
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
		text := strings.TrimSpace(line)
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
	prefix := strings.ToLower(strings.TrimSuffix(filepath.Base(template), "%(ext)s"))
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

	cfg := req.AppConfig
	cfg.LastURL = req.URL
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

		thumbURL := ""
		if isVideo {
			thumbURL = "/api/thumb?path=" + url.QueryEscape(resolved)
		}

		fileName := filepath.Base(resolved)
		title := strings.TrimSpace(entry.Title)
		if title == "" {
			title = ytdlp.TemplateNameFromPath(resolved)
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
			Format:       entry.Format,
			URL:          entry.URL,
			PreviewType:  previewType,
			PreviewURL:   "/api/media?path=" + url.QueryEscape(resolved),
			ThumbnailURL: thumbURL,
			IsVideo:      isVideo,
			IsAudio:      isAudio,
		})
	}

	return models.AvailableResultsResponse{Items: items}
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
	checkBinary := false

	switch action {
	case "yt-dlp-version":
		command = []string{paths.YtDlpPath(), "--version"}
		checkBinary = true
	case "ffmpeg-version":
		command = []string{paths.FfmpegPath(), "-version"}
		checkBinary = true
	case "deno-version":
		deno := paths.FindDenoPath()
		if deno == "" {
			deno = paths.DenoPath()
		}
		command = []string{deno, "--version"}
		checkBinary = true
	case "yt-dlp-update":
		command = []string{paths.YtDlpPath(), "-U"}
		checkBinary = true
	case "project-check":
		command = []string{"git", "fetch", "--quiet"}
	case "project-update":
		command = []string{"git", "pull", "--ff-only"}
	default:
		return models.ToolResponse{}, fmt.Errorf("Неизвестное действие: %s", action)
	}

	if checkBinary && !paths.FileExists(command[0]) {
		return models.ToolResponse{}, fmt.Errorf("Инструмент не найден: %s", command[0])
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

	if action == "project-check" && code == 0 {
		cmpCtx, cmpCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cmpCancel()
		cmpCmd := procutil.CommandContext(cmpCtx, "git", "rev-list", "--count", "HEAD..@{upstream}")
		cmpCmd.Dir = paths.ProjectRoot()
		cmpOut, _ := cmpCmd.Output()
		count := strings.TrimSpace(procutil.DecodeProcessOutput(cmpOut))
		if count == "" {
			count = "?"
		}
		summaryLine := "HEAD..@{upstream}: " + count
		outputLines = append(outputLines, summaryLine)
		a.emitEvent("tool_log", map[string]any{
			"stage":  "line",
			"action": action,
			"line":   summaryLine,
		})
		a.manager.Emit("log", summaryLine, "", nil)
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
