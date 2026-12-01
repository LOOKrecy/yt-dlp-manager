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

var (
	rootOnce    sync.Once
	projectRoot string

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
func YtDlpPath() string    { return filepath.Join(BinDir(), "yt-dlp.exe") }
func FfmpegPath() string   { return filepath.Join(BinDir(), "ffmpeg.exe") }
func FfprobePath() string  { return filepath.Join(BinDir(), "ffprobe.exe") }
func DenoPath() string     { return filepath.Join(BinDir(), "deno.exe") }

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
		return filepath.Join(downloadDir, safeName+".%(ext)s"), nil
	}
	return filepath.Join(downloadDir, "%(title)s.%(ext)s"), nil
}

func FindDenoPath() string {
	local := DenoPath()
	if FileExists(local) {
		return local
	}
	if found, err := exec.LookPath("deno"); err == nil {
		return found
	}
	return ""
}

func checkToolVersion(toolPath string, args []string) string {
	if !FileExists(toolPath) {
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

func EnvironmentStatus(includeVersions bool) map[string]any {
	_ = EnsureProjectDirs()
	result := make(map[string]any)

	type toolSpec struct {
		key  string
		path string
		args []string
	}
	specs := []toolSpec{
		{"yt_dlp", YtDlpPath(), []string{"--version"}},
		{"ffmpeg", FfmpegPath(), []string{"-version"}},
		{"ffprobe", FfprobePath(), []string{"-version"}},
	}
	for _, s := range specs {
		ver := ""
		if includeVersions {
			ver = checkToolVersion(s.path, s.args)
		}
		result[s.key] = map[string]any{
			"exists":  FileExists(s.path),
			"path":    DisplayPath(s.path),
			"version": ver,
		}
	}

	deno := FindDenoPath()
	denoDisplay := DisplayPath(DenoPath())
	denoVer := ""
	if deno != "" {
		denoDisplay = DisplayPath(deno)
		if includeVersions {
			denoVer = checkToolVersion(deno, []string{"--version"})
		}
	}
	result["deno"] = map[string]any{
		"exists":   deno != "",
		"path":     denoDisplay,
		"version":  denoVer,
		"optional": true,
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
