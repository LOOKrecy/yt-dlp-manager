package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	selected, err := wailsRuntime.OpenDirectoryDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title:            "Выберите папку сохранения",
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
	selected, err := wailsRuntime.OpenFileDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title:            "Выберите cookies-файл",
		DefaultDirectory: startDir,
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "Cookies (*.txt)", Pattern: "*.txt"},
			{DisplayName: "Все файлы (*.*)", Pattern: "*.*"},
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

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	cmd := procutil.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = paths.ProjectRoot()
	outBytes, runErr := cmd.CombinedOutput()
	output := procutil.DecodeProcessOutput(outBytes)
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
			count = "не удалось определить"
		}
		output = "Доступно новых коммитов: " + count
	}

	a.manager.Emit("log", "Команда инструмента: "+ytdlp.QuoteCommand(command), "", nil)
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) != "" {
			a.manager.Emit("log", strings.TrimRight(line, "\r"), "", nil)
		}
	}

	return models.ToolResponse{
		Success:    code == 0,
		Output:     output,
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
