package paths

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"yt-dlp-manager/internal/procutil"
)

type ToolResolution struct {
	Path       string
	Source     string // "local", "custom", "path", "missing"
	IsLocal    bool
	Exists     bool
	CustomPath string
}

var (
	rootOnce    sync.Once
	projectRoot string

	toolMu        sync.RWMutex
	customToolMap = map[string]string{}

	forbiddenCharsRe = regexp.MustCompile(`[<>:"/\\|?*]`)
	reservedNames    = map[string]bool{
		"CON": true, "PRN": true, "AUX": true, "NUL": true,
		"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
		"COM6": true, "COM7": true, "COM8": true, "COM9": true,
		"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
		"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	}
)

func SetRootForTest(dir string) {
	projectRoot = dir
}

func SetToolPaths(ytdlp, ffmpeg, ffprobe, deno string) {
	toolMu.Lock()
	defer toolMu.Unlock()
	customToolMap["yt_dlp"] = strings.TrimSpace(ytdlp)
	customToolMap["ffmpeg"] = strings.TrimSpace(ffmpeg)
	customToolMap["ffprobe"] = strings.TrimSpace(ffprobe)
	customToolMap["deno"] = strings.TrimSpace(deno)
}

func getCustomToolPath(key string) string {
	toolMu.RLock()
	defer toolMu.RUnlock()
	return customToolMap[key]
}

func ProjectRoot() string {
	rootOnce.Do(func() {
		if projectRoot != "" {
			return
		}
		if exe, err := os.Executable(); err == nil {
			exeDir := filepath.Dir(exe)
			if dirExists(filepath.Join(exeDir, "bin")) || dirExists(filepath.Join(exeDir, "data")) {
				projectRoot = exeDir
				return
			}
		}
		if wd, err := os.Getwd(); err == nil {
			projectRoot = wd
			return
		}
		projectRoot = "."
	})
	return projectRoot
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func FileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func BinDir() string       { return filepath.Join(ProjectRoot(), "bin") }
func DownloadsDir() string { return filepath.Join(ProjectRoot(), "Downloads") }
func DataDir() string      { return filepath.Join(ProjectRoot(), "data") }
func ThumbsDir() string    { return filepath.Join(DataDir(), "thumbs") }
func LogsDir() string      { return filepath.Join(ProjectRoot(), "logs") }
func ConfigPath() string   { return filepath.Join(DataDir(), "config.json") }
func HistoryPath() string  { return filepath.Join(DataDir(), "history.json") }
func JobsPath() string     { return filepath.Join(DataDir(), "jobs.json") }

func DefaultYtDlpPath() string   { return filepath.Join(BinDir(), "yt-dlp.exe") }
func DefaultFfmpegPath() string  { return filepath.Join(BinDir(), "ffmpeg.exe") }
func DefaultFfprobePath() string { return filepath.Join(BinDir(), "ffprobe.exe") }
func DefaultDenoPath() string    { return filepath.Join(BinDir(), "deno.exe") }

func isInsideBinDir(target string) bool {
	binKey := WindowsPathKey(BinDir())
	parentKey := WindowsPathKey(filepath.Dir(target))
	return parentKey == binKey
}

func resolveTool(key, exeName, lookName string) ToolResolution {
	custom := getCustomToolPath(key)
	if custom != "" {
		resolved := ResolveUserPath(custom, "")
		if FileExists(resolved) {
			local := isInsideBinDir(resolved)
			src := "custom"
			if local {
				src = "local"
			}
			return ToolResolution{
				Path:       resolved,
				Source:     src,
				IsLocal:    local,
				Exists:     true,
				CustomPath: custom,
			}
		}
	}

	localPath := filepath.Join(BinDir(), exeName)
	if FileExists(localPath) {
		return ToolResolution{
			Path:       localPath,
			Source:     "local",
			IsLocal:    true,
			Exists:     true,
			CustomPath: custom,
		}
	}

	if found, err := exec.LookPath(lookName); err == nil && FileExists(found) {
		abs, absErr := filepath.Abs(found)
		if absErr == nil {
			found = abs
		}
		local := isInsideBinDir(found)
		src := "path"
		if local {
			src = "local"
		}
		return ToolResolution{
			Path:       found,
			Source:     src,
			IsLocal:    local,
			Exists:     true,
			CustomPath: custom,
		}
	}

	return ToolResolution{
		Path:       "",
		Source:     "missing",
		IsLocal:    false,
		Exists:     false,
		CustomPath: custom,
	}
}

func ResolveYtDlp() ToolResolution   { return resolveTool("yt_dlp", "yt-dlp.exe", "yt-dlp") }
func ResolveFfmpeg() ToolResolution  { return resolveTool("ffmpeg", "ffmpeg.exe", "ffmpeg") }
func ResolveFfprobe() ToolResolution { return resolveTool("ffprobe", "ffprobe.exe", "ffprobe") }
func ResolveDeno() ToolResolution    { return resolveTool("deno", "deno.exe", "deno") }

func YtDlpPath() string {
	if res := ResolveYtDlp(); res.Exists {
		return res.Path
	}
	return DefaultYtDlpPath()
}

func FfmpegPath() string {
	if res := ResolveFfmpeg(); res.Exists {
		return res.Path
	}
	return DefaultFfmpegPath()
}

func FfprobePath() string {
	if res := ResolveFfprobe(); res.Exists {
		return res.Path
	}
	return DefaultFfprobePath()
}

func DenoPath() string {
	if res := ResolveDeno(); res.Exists {
		return res.Path
	}
	return DefaultDenoPath()
}

func FindDenoPath() string {
	if res := ResolveDeno(); res.Exists {
		return res.Path
	}
	return ""
}

func EnsureProjectDirs() error {
	for _, dir := range []string{BinDir(), DownloadsDir(), DataDir(), LogsDir()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func DisplayPath(target string) string {
	rel, err := filepath.Rel(ProjectRoot(), target)
	if err != nil || strings.HasPrefix(rel, "..") {
		return target
	}
	return rel
}

func ResolveUserPath(value string, defaultDir string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		if defaultDir != "" {
			return defaultDir
		}
		return DownloadsDir()
	}
	if strings.HasPrefix(text, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			text = filepath.Join(home, strings.TrimPrefix(text, "~"))
		}
	}
	if !filepath.IsAbs(text) {
		text = filepath.Join(ProjectRoot(), text)
	}
	return filepath.Clean(text)
}

func EnsureWritableDirectory(value string) (string, error) {
	dir := ResolveUserPath(value, DownloadsDir())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("Папка загрузки недоступна для записи: %s", dir)
	}
	probe, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return "", fmt.Errorf("Папка загрузки недоступна для записи: %s", dir)
	}
	probeName := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probeName)
	return dir, nil
}

func SanitizeFilenameTemplate(value string) (string, error) {
	name := strings.Trim(strings.TrimSpace(value), ". ")
	if name == "" {
		return "", nil
	}
	cleaned := forbiddenCharsRe.ReplaceAllString(name, "_")
	cleaned = strings.Trim(strings.TrimSpace(cleaned), ".")
	if cleaned == "" {
		return "", errors.New("Имя файла содержит только недопустимые символы")
	}
	stem := cleaned
	if idx := strings.IndexByte(cleaned, '.'); idx >= 0 {
		stem = cleaned[:idx]
	}
	if reservedNames[strings.ToUpper(stem)] {
		cleaned = "_" + cleaned
	}
	runes := []rune(cleaned)
	if len(runes) > 180 {
		cleaned = string(runes[:180])
	}
	return cleaned, nil
}

func BuildOutputTemplate(downloadDir, filenameTemplate string) (string, error) {
	safeName, err := SanitizeFilenameTemplate(filenameTemplate)
	if err != nil {
		return "", err
	}
	if safeName != "" {
		escaped := strings.ReplaceAll(safeName, "%", "%%")
		return filepath.Join(downloadDir, escaped+".%(ext)s"), nil
	}
	return filepath.Join(downloadDir, "%(title)s.%(ext)s"), nil
}

func checkToolVersion(toolPath string, args []string) string {
	if toolPath == "" || !FileExists(toolPath) {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := procutil.CommandContext(ctx, toolPath, args...)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(procutil.DecodeProcessOutput(out))
	if text == "" && err != nil {
		return "error: " + err.Error()
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 0 {
		return strings.TrimSpace(lines[0])
	}
	return ""
}

func ToolsStatus() map[string]any {
	_ = EnsureProjectDirs()
	formatRes := func(res ToolResolution, defaultPath string, optional bool) map[string]any {
		display := DisplayPath(defaultPath)
		if res.Exists {
			display = DisplayPath(res.Path)
		}
		return map[string]any{
			"exists":      res.Exists,
			"path":        display,
			"full_path":   res.Path,
			"source":      res.Source,
			"is_local":    res.IsLocal,
			"custom_path": res.CustomPath,
			"optional":    optional,
		}
	}
	return map[string]any{
		"yt_dlp":  formatRes(ResolveYtDlp(), DefaultYtDlpPath(), false),
		"ffmpeg":  formatRes(ResolveFfmpeg(), DefaultFfmpegPath(), false),
		"ffprobe": formatRes(ResolveFfprobe(), DefaultFfprobePath(), false),
		"deno":    formatRes(ResolveDeno(), DefaultDenoPath(), true),
		"bin_dir": BinDir(),
	}
}

func EnvironmentStatus(includeVersions bool) map[string]any {
	_ = EnsureProjectDirs()
	result := make(map[string]any)

	type toolSpec struct {
		key      string
		res      ToolResolution
		defPath  string
		args     []string
		optional bool
	}
	specs := []toolSpec{
		{"yt_dlp", ResolveYtDlp(), DefaultYtDlpPath(), []string{"--version"}, false},
		{"ffmpeg", ResolveFfmpeg(), DefaultFfmpegPath(), []string{"-version"}, false},
		{"ffprobe", ResolveFfprobe(), DefaultFfprobePath(), []string{"-version"}, false},
		{"deno", ResolveDeno(), DefaultDenoPath(), []string{"--version"}, true},
	}
	for _, s := range specs {
		ver := ""
		display := DisplayPath(s.defPath)
		if s.res.Exists {
			display = DisplayPath(s.res.Path)
			if includeVersions {
				ver = checkToolVersion(s.res.Path, s.args)
			}
		}
		result[s.key] = map[string]any{
			"exists":      s.res.Exists,
			"path":        display,
			"full_path":   s.res.Path,
			"source":      s.res.Source,
			"is_local":    s.res.IsLocal,
			"custom_path": s.res.CustomPath,
			"version":     ver,
			"optional":    s.optional,
		}
	}

	_, dlErr := EnsureWritableDirectory("Downloads")
	errMsg := ""
	if dlErr != nil {
		errMsg = dlErr.Error()
	}
	result["downloads"] = map[string]any{
		"exists":   dirExists(DownloadsDir()),
		"path":     DisplayPath(DownloadsDir()),
		"writable": dlErr == nil,
		"error":    errMsg,
	}
	result["data"] = map[string]any{
		"exists": dirExists(DataDir()),
		"path":   DisplayPath(DataDir()),
	}
	result["logs"] = map[string]any{
		"exists": dirExists(LogsDir()),
		"path":   DisplayPath(LogsDir()),
	}
	return result
}

func OpenWithSystem(target string) error {
	if _, err := os.Stat(target); err != nil {
		return fmt.Errorf("Путь не найден: %s", target)
	}
	return procutil.OpenPathWithSystem(target)
}

func WindowsPathKey(value string) string {
	cleaned := strings.ReplaceAll(value, "/", `\`)
	if !filepath.IsAbs(cleaned) {
		cleaned = filepath.Join(ProjectRoot(), cleaned)
	}
	abs, err := filepath.Abs(cleaned)
	if err == nil {
		cleaned = abs
	}
	return strings.ToLower(filepath.Clean(cleaned))
}
