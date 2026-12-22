package updater

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"yt-dlp-manager/internal/procutil"
)

const (
	MaxChecksumFileBytes = 64 * 1024
	MinBinaryBytes       = 1 * 1024 * 1024
	MaxBinaryBytes       = 250 * 1024 * 1024
	ChecksumTimeout      = 20 * time.Second
	DownloadTimeout      = 5 * time.Minute
	SelfCheckTimeout     = 8 * time.Second
	OldBinarySuffix      = ".old"
	progressEmitInterval = 120 * time.Millisecond
)

var allowedDownloadHosts = map[string]bool{
	"github.com":                           true,
	"objects.githubusercontent.com":        true,
	"release-assets.githubusercontent.com": true,
	"github-releases.githubusercontent.com": true,
}

type ProgressEvent struct {
	Stage      string
	Downloaded int64
	Total      int64
	Percent    float64
	Message    string
}

type ApplyOptions struct {
	AssetName      string
	AssetURL       string
	AssetSize      int64
	ChecksumURL    string
	UserAgent      string
	TargetExePath  string // optional override for tests; defaults to os.Executable()
	HTTPClient     *http.Client
	OnProgress     func(ProgressEvent)
	SkipSelfCheck  bool
	SkipRestart    bool
	AllowLocalHTTP bool // for unit tests using httptest.Server
	MinSizeBytes   int64
}

func IsAllowedDownloadURL(rawURL string) bool {
	return isAllowedURL(rawURL, false)
}

func isAllowedURL(rawURL string, allowLocalHTTP bool) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if allowLocalHTTP && u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost") {
		return true
	}
	if u.Scheme != "https" {
		return false
	}
	return allowedDownloadHosts[host]
}

// ParseSHA256Sums extracts the expected 64-char lowercase hex SHA-256 digest for targetAssetName.
func ParseSHA256Sums(content, targetAssetName string) (string, error) {
	wantName := strings.ToLower(strings.TrimSpace(filepath.Base(targetAssetName)))
	if wantName == "" {
		return "", errors.New("не указано имя файла для проверки контрольной суммы")
	}

	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[len(fields)-1]), "*")
		name = strings.ToLower(filepath.Base(name))
		if name != wantName {
			continue
		}
		if len(hash) != 64 {
			return "", fmt.Errorf("некорректная длина SHA-256 в SHA256SUMS.txt для %s", targetAssetName)
		}
		if _, err := hex.DecodeString(hash); err != nil {
			return "", fmt.Errorf("некорректный формат SHA-256 в SHA256SUMS.txt для %s", targetAssetName)
		}
		return hash, nil
	}
	return "", fmt.Errorf("контрольная сумма для %s не найдена в SHA256SUMS.txt", targetAssetName)
}

// VerifyWindowsPE verifies that the downloaded file is a valid Windows PE executable
// matching the current CPU architecture.
func VerifyWindowsPE(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("не удалось открыть скачанный файл: %w", err)
	}
	defer f.Close()

	var dosHeader [64]byte
	if _, err := io.ReadFull(f, dosHeader[:]); err != nil {
		return errors.New("скачанный файл слишком мал или повреждён (нет DOS-заголовка)")
	}
	if dosHeader[0] != 'M' || dosHeader[1] != 'Z' {
		return errors.New("скачанный файл не является исполняемым файлом Windows (нет сигнатуры MZ)")
	}
	peOffset := int64(binary.LittleEndian.Uint32(dosHeader[60:64]))
	if peOffset < 64 || peOffset > 1024*1024 {
		return errors.New("некорректное смещение PE-заголовка в скачанном файле")
	}

	var peHeader [6]byte
	if _, err := f.ReadAt(peHeader[:], peOffset); err != nil {
		return errors.New("не удалось прочитать PE-заголовок скачанного файла")
	}
	if peHeader[0] != 'P' || peHeader[1] != 'E' || peHeader[2] != 0 || peHeader[3] != 0 {
		return errors.New("скачанный файл не содержит корректной PE-сигнатуры")
	}
	machine := binary.LittleEndian.Uint16(peHeader[4:6])
	var wantMachine uint16
	switch runtime.GOARCH {
	case "amd64":
		wantMachine = 0x8664
	case "arm64":
		wantMachine = 0xAA64
	case "386":
		wantMachine = 0x014c
	}
	if wantMachine != 0 && machine != wantMachine {
		return fmt.Errorf("несовместимая архитектура исполняемого файла (0x%04x)", machine)
	}
	return nil
}

// VerifySelfCheck runs the staged executable with --self-check to ensure Windows
// can load and execute it cleanly before replacing the active binary.
func VerifySelfCheck(stagedExePath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), SelfCheckTimeout)
	defer cancel()

	cmd := procutil.CommandContext(ctx, stagedExePath, "--self-check")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("пробный запуск новой версии завершился с ошибкой: %v", err)
	}
	text := strings.TrimSpace(procutil.DecodeProcessOutput(out))
	if !strings.HasPrefix(text, "OK") {
		return fmt.Errorf("неожиданный ответ самопроверки новой версии: %q", text)
	}
	return nil
}

// CleanupOldBinary removes the previous executable backup left behind after a self-update.
func CleanupOldBinary(currentExePath string) {
	if currentExePath == "" {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		currentExePath = exe
	}
	oldPath := currentExePath + OldBinarySuffix
	for attempt := 0; attempt < 12; attempt++ {
		if _, err := os.Stat(oldPath); os.IsNotExist(err) {
			return
		}
		if err := os.Remove(oldPath); err == nil {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func emit(cb func(ProgressEvent), ev ProgressEvent) {
	if cb != nil {
		cb(ev)
	}
}

func makeHTTPClient(base *http.Client, allowLocalHTTP bool, timeout time.Duration) *http.Client {
	if base != nil {
		return base
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("слишком много перенаправлений при скачивании обновления")
			}
			if !isAllowedURL(req.URL.String(), allowLocalHTTP) {
				return fmt.Errorf("запрещённый адрес перенаправления: %s", req.URL.Host)
			}
			return nil
		},
	}
}

// ApplyUpdate downloads, verifies (SHA-256 + PE header + self-check), atomically swaps
// the current binary with rollback protection, and starts the new binary.
func ApplyUpdate(ctx context.Context, opts ApplyOptions) error {
	if strings.TrimSpace(opts.AssetName) == "" {
		opts.AssetName = "yt-dlp-manager.exe"
	}
	if !isAllowedURL(opts.AssetURL, opts.AllowLocalHTTP) {
		return errors.New("недопустимый URL для скачивания обновления")
	}
	if !isAllowedURL(opts.ChecksumURL, opts.AllowLocalHTTP) {
		return errors.New("недопустимый URL для файла контрольных сумм SHA256SUMS.txt")
	}

	targetExe := strings.TrimSpace(opts.TargetExePath)
	if targetExe == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("не удалось определить путь текущего приложения: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		targetExe = exe
	}
	exeDir := filepath.Dir(targetExe)

	// Pre-flight writability check before downloading anything.
	probe, err := os.CreateTemp(exeDir, ".ytm-update-probe-*")
	if err != nil {
		return fmt.Errorf("папка приложения недоступна для записи (%s): %v", exeDir, err)
	}
	probeName := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probeName)

	userAgent := opts.UserAgent
	if userAgent == "" {
		userAgent = "yt-dlp-manager-updater"
	}

	// Step 1: Download & parse SHA256SUMS.txt
	emit(opts.OnProgress, ProgressEvent{Stage: "checksum", Message: "Загрузка контрольных сумм SHA256SUMS.txt…"})
	csCtx, csCancel := context.WithTimeout(ctx, ChecksumTimeout)
	defer csCancel()

	csReq, err := http.NewRequestWithContext(csCtx, http.MethodGet, opts.ChecksumURL, nil)
	if err != nil {
		return fmt.Errorf("ошибка создания запроса контрольных сумм: %w", err)
	}
	csReq.Header.Set("User-Agent", userAgent)

	csClient := makeHTTPClient(opts.HTTPClient, opts.AllowLocalHTTP, ChecksumTimeout)
	csResp, err := csClient.Do(csReq)
	if err != nil {
		return fmt.Errorf("не удалось скачать SHA256SUMS.txt: %w", err)
	}
	csBody, readErr := io.ReadAll(io.LimitReader(csResp.Body, MaxChecksumFileBytes))
	_ = csResp.Body.Close()
	if readErr != nil {
		return fmt.Errorf("ошибка чтения SHA256SUMS.txt: %w", readErr)
	}
	if csResp.StatusCode < 200 || csResp.StatusCode >= 300 {
		return fmt.Errorf("ошибка загрузки SHA256SUMS.txt: HTTP %d", csResp.StatusCode)
	}

	expectedHash, err := ParseSHA256Sums(string(csBody), opts.AssetName)
	if err != nil {
		return err
	}

	// Step 2: Download new executable to staging file in the same directory
	stagedPath := filepath.Join(exeDir, fmt.Sprintf(".yt-dlp-manager.update.%d.exe", os.Getpid()))
	_ = os.Remove(stagedPath)
	cleanupStaged := true
	defer func() {
		if cleanupStaged {
			_ = os.Remove(stagedPath)
		}
	}()

	emit(opts.OnProgress, ProgressEvent{Stage: "downloading", Total: opts.AssetSize, Message: "Скачивание обновления…"})
	dlCtx, dlCancel := context.WithTimeout(ctx, DownloadTimeout)
	defer dlCancel()

	dlReq, err := http.NewRequestWithContext(dlCtx, http.MethodGet, opts.AssetURL, nil)
	if err != nil {
		return fmt.Errorf("ошибка создания запроса загрузки: %w", err)
	}
	dlReq.Header.Set("User-Agent", userAgent)

	dlClient := makeHTTPClient(opts.HTTPClient, opts.AllowLocalHTTP, DownloadTimeout)
	dlResp, err := dlClient.Do(dlReq)
	if err != nil {
		return fmt.Errorf("не удалось скачать обновление: %w", err)
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode < 200 || dlResp.StatusCode >= 300 {
		return fmt.Errorf("ошибка скачивания обновления: HTTP %d", dlResp.StatusCode)
	}

	totalSize := opts.AssetSize
	if totalSize <= 0 && dlResp.ContentLength > 0 {
		totalSize = dlResp.ContentLength
	}
	if totalSize > MaxBinaryBytes {
		return errors.New("размер файла обновления превышает допустимый лимит")
	}

	stagedFile, err := os.OpenFile(stagedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("не удалось создать временный файл обновления: %w", err)
	}

	hasher := sha256.New()
	reader := io.LimitReader(dlResp.Body, MaxBinaryBytes+1)
	buf := make([]byte, 64*1024)
	var downloaded int64
	lastEmit := time.Now()

	for {
		n, rErr := reader.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > MaxBinaryBytes {
				_ = stagedFile.Close()
				return errors.New("размер скачиваемого файла превысил допустимый лимит")
			}
			if _, wErr := stagedFile.Write(buf[:n]); wErr != nil {
				_ = stagedFile.Close()
				return fmt.Errorf("ошибка записи файла обновления: %w", wErr)
			}
			_, _ = hasher.Write(buf[:n])

			if time.Since(lastEmit) >= progressEmitInterval {
				pct := 0.0
				if totalSize > 0 {
					pct = float64(downloaded) * 100.0 / float64(totalSize)
					if pct > 100 {
						pct = 100
					}
				}
				emit(opts.OnProgress, ProgressEvent{
					Stage:      "downloading",
					Downloaded: downloaded,
					Total:      totalSize,
					Percent:    pct,
				})
				lastEmit = time.Now()
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			_ = stagedFile.Close()
			return fmt.Errorf("обрыв соединения при скачивании обновления: %w", rErr)
		}
	}

	if err := stagedFile.Sync(); err != nil {
		_ = stagedFile.Close()
		return fmt.Errorf("ошибка сброса буфера файла обновления на диск: %w", err)
	}
	if err := stagedFile.Close(); err != nil {
		return fmt.Errorf("ошибка закрытия файла обновления: %w", err)
	}

	// Step 3: Strict verification before touching the active executable
	emit(opts.OnProgress, ProgressEvent{Stage: "verifying", Downloaded: downloaded, Total: downloaded, Percent: 100, Message: "Проверка контрольной суммы и целостности…"})

	minSize := opts.MinSizeBytes
	if minSize <= 0 {
		minSize = MinBinaryBytes
	}
	if downloaded < minSize {
		return fmt.Errorf("скачанный файл слишком мал (%d байт) и отклонён", downloaded)
	}
	if opts.AssetSize > 0 && downloaded != opts.AssetSize {
		return fmt.Errorf("размер скачанного файла (%d) не совпадает с ожидаемым (%d)", downloaded, opts.AssetSize)
	}

	actualHash := strings.ToLower(hex.EncodeToString(hasher.Sum(nil)))
	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedHash)) != 1 {
		return fmt.Errorf("контрольная сумма SHA-256 не совпала! Ожидалось %s, получено %s", expectedHash[:16]+"…", actualHash[:16]+"…")
	}

	if err := VerifyWindowsPE(stagedPath); err != nil {
		return err
	}
	if !opts.SkipSelfCheck {
		if err := VerifySelfCheck(stagedPath); err != nil {
			return err
		}
	}

	// Step 4: Atomic swap with automatic rollback on any failure
	emit(opts.OnProgress, ProgressEvent{Stage: "installing", Message: "Замена исполняемого файла…"})
	backupPath := targetExe + OldBinarySuffix
	_ = os.Remove(backupPath)

	if err := os.Rename(targetExe, backupPath); err != nil {
		return fmt.Errorf("не удалось подготовить замену приложения: %w", err)
	}

	if err := os.Rename(stagedPath, targetExe); err != nil {
		// Rollback immediately so the app is never left missing!
		_ = os.Rename(backupPath, targetExe)
		return fmt.Errorf("не удалось установить новую версию (выполнен откат): %w", err)
	}
	cleanupStaged = false

	if opts.SkipRestart {
		return nil
	}

	// Step 5: Launch the new executable; rollback if launch fails
	emit(opts.OnProgress, ProgressEvent{Stage: "restarting", Message: "Перезапуск приложения…"})
	newCmd := exec.Command(targetExe)
	newCmd.Dir = exeDir
	newCmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: 0x00000200, // CREATE_NEW_PROCESS_GROUP
	}
	if err := newCmd.Start(); err != nil {
		// Rollback so the user still has a working previous version
		_ = os.Rename(targetExe, stagedPath)
		_ = os.Rename(backupPath, targetExe)
		_ = os.Remove(stagedPath)
		return fmt.Errorf("не удалось запустить новую версию (выполнен откат): %w", err)
	}

	return nil
}
