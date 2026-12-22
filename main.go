package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"yt-dlp-manager/internal/paths"
	"yt-dlp-manager/internal/procutil"
	"yt-dlp-manager/internal/updater"
)

//go:embed all:frontend
var embeddedAssets embed.FS

//go:embed yt-dlp-manager.ico
var embeddedIcon []byte

//go:embed VERSION
var embeddedVersion string

const maxMediaChunk int64 = 2 * 1024 * 1024 // 2 MiB cap per Wails WebView2 response

var (
	thumbSem  = make(chan struct{}, 3)
	videoExts = map[string]bool{
		".mp4": true, ".webm": true, ".mkv": true, ".mov": true, ".m4v": true,
		".avi": true, ".flv": true, ".ts": true, ".m2ts": true, ".ogg": true,
		".ogv": true, ".wmv": true, ".mpg": true, ".mpeg": true, ".3gp": true,
	}
	playableVideoExts = map[string]bool{
		".mp4": true, ".webm": true, ".ogg": true, ".mov": true, ".m4v": true,
	}
	audioExts = map[string]bool{
		".mp3": true, ".m4a": true, ".opus": true, ".wav": true, ".oga": true,
		".flac": true, ".aac": true, ".mka": true, ".aiff": true,
	}
	mediaMimeByExt = map[string]string{
		".mp4":  "video/mp4",
		".m4v":  "video/mp4",
		".webm": "video/webm",
		".mov":  "video/quicktime",
		".mkv":  "video/x-matroska",
		".avi":  "video/x-msvideo",
		".ogg":  "video/ogg",
		".ogv":  "video/ogg",
		".mp3":  "audio/mpeg",
		".m4a":  "audio/mp4",
		".opus": "audio/ogg",
		".oga":  "audio/ogg",
		".wav":  "audio/wav",
		".flac": "audio/flac",
		".aac":  "audio/aac",
	}
)

func detectMediaMime(resolved string, file *os.File) string {
	ext := strings.ToLower(filepath.Ext(resolved))
	if m, ok := mediaMimeByExt[ext]; ok {
		return m
	}
	var sniff [512]byte
	n, _ := file.ReadAt(sniff[:], 0)
	if n > 0 {
		return http.DetectContentType(sniff[:n])
	}
	return "application/octet-stream"
}

// parseSingleByteRange parses a single HTTP Range header ("bytes=start-end", "bytes=start-", or "bytes=-suffix").
func parseSingleByteRange(header string, totalSize int64) (start, end int64, hasRange bool, valid bool) {
	trimmed := strings.TrimSpace(header)
	if trimmed == "" {
		return 0, totalSize - 1, false, true
	}
	if !strings.HasPrefix(strings.ToLower(trimmed), "bytes=") {
		return 0, 0, true, false
	}
	spec := strings.TrimSpace(trimmed[len("bytes="):])
	if comma := strings.IndexByte(spec, ','); comma >= 0 {
		spec = strings.TrimSpace(spec[:comma])
	}
	dash := strings.IndexByte(spec, '-')
	if dash < 0 {
		return 0, 0, true, false
	}
	startStr := strings.TrimSpace(spec[:dash])
	endStr := strings.TrimSpace(spec[dash+1:])

	if startStr == "" {
		suffix, err := strconv.ParseInt(endStr, 10, 64)
		if err != nil || suffix <= 0 {
			return 0, 0, true, false
		}
		if suffix >= totalSize {
			return 0, totalSize - 1, true, true
		}
		return totalSize - suffix, totalSize - 1, true, true
	}

	s, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil || s < 0 || s >= totalSize {
		return 0, 0, true, false
	}
	if endStr == "" {
		return s, totalSize - 1, true, true
	}
	e, err := strconv.ParseInt(endStr, 10, 64)
	if err != nil || e < s {
		return 0, 0, true, false
	}
	if e >= totalSize {
		e = totalSize - 1
	}
	return s, e, true, true
}

// serveMedia streams local audio/video in bounded chunks (<= maxMediaChunk) so Wails WebView2
// never buffers an entire 1GB+ file into RAM when Chromium requests an open-ended "Range: bytes=0-".
func serveMedia(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Query().Get("path")
	if rawPath == "" {
		http.Error(w, "Файл не указан", http.StatusBadRequest)
		return
	}
	resolved := paths.ResolveUserPath(rawPath, "")
	stat, err := os.Stat(resolved)
	if err != nil || stat.IsDir() {
		http.Error(w, "Файл не найден", http.StatusNotFound)
		return
	}
	file, err := os.Open(resolved)
	if err != nil {
		http.Error(w, "Не удалось открыть файл", http.StatusInternalServerError)
		return
	}
	defer file.Close()

	totalSize := stat.Size()
	mimeType := detectMediaMime(resolved, file)

	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "no-store")

	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(totalSize, 10))
		w.WriteHeader(http.StatusOK)
		return
	}

	if totalSize == 0 {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusOK)
		return
	}

	start, end, hasRange, valid := parseSingleByteRange(r.Header.Get("Range"), totalSize)
	if !valid {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", totalSize))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}

	if !hasRange && totalSize <= maxMediaChunk {
		w.Header().Set("Content-Length", strconv.FormatInt(totalSize, 10))
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, io.NewSectionReader(file, 0, totalSize))
		return
	}

	// Cap chunk length to maxMediaChunk so WebView2's in-memory responseWriter stays bounded.
	if end-start+1 > maxMediaChunk {
		end = start + maxMediaChunk - 1
	}
	chunkLen := end - start + 1

	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, totalSize))
	w.Header().Set("Content-Length", strconv.FormatInt(chunkLen, 10))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = io.Copy(w, io.NewSectionReader(file, start, chunkLen))
}

func serveThumbnail(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Query().Get("path")
	if rawPath == "" {
		http.Error(w, "Файл не указан", http.StatusBadRequest)
		return
	}
	resolved := paths.ResolveUserPath(rawPath, "")
	stat, err := os.Stat(resolved)
	if err != nil || stat.IsDir() {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(resolved))
	if !videoExts[ext] {
		http.NotFound(w, r)
		return
	}

	thumbsDir := paths.ThumbsDir()
	if err := os.MkdirAll(thumbsDir, 0o755); err != nil {
		http.NotFound(w, r)
		return
	}

	keyInput := fmt.Sprintf("%s|%d|%d", paths.WindowsPathKey(resolved), stat.Size(), stat.ModTime().UnixNano())
	sum := sha256.Sum256([]byte(keyInput))
	cachePath := filepath.Join(thumbsDir, hex.EncodeToString(sum[:16])+".jpg")

	if !paths.FileExists(cachePath) {
		ffRes := paths.ResolveFfmpeg()
		if !ffRes.Exists {
			http.NotFound(w, r)
			return
		}
		select {
		case thumbSem <- struct{}{}:
			defer func() { <-thumbSem }()
		case <-r.Context().Done():
			return
		}
		if !paths.FileExists(cachePath) {
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			defer cancel()

			tmpPath := fmt.Sprintf("%s.%d.tmp.jpg", cachePath, time.Now().UnixNano())
			defer func() { _ = os.Remove(tmpPath) }()

			cmd := procutil.CommandContext(
				ctx,
				ffRes.Path,
				"-hide_banner",
				"-loglevel", "error",
				"-y",
				"-i", resolved,
				"-an", "-sn", "-dn",
				"-frames:v", "1",
				"-vf", "scale=256:-2:force_original_aspect_ratio=decrease",
				"-q:v", "5",
				tmpPath,
			)
			if runErr := cmd.Run(); runErr != nil {
				http.NotFound(w, r)
				return
			}
			tmpStat, statErr := os.Stat(tmpPath)
			if statErr != nil || tmpStat.Size() == 0 {
				http.NotFound(w, r)
				return
			}
			if renameErr := os.Rename(tmpPath, cachePath); renameErr != nil {
				if !paths.FileExists(cachePath) {
					http.NotFound(w, r)
					return
				}
			}
		}
	}

	data, err := os.ReadFile(cachePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func newMediaHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/favicon.ico":
			w.Header().Set("Content-Type", "image/x-icon")
			w.Header().Set("Cache-Control", "public, max-age=86400")
			_, _ = w.Write(embeddedIcon)
			return
		case "/api/media":
			serveMedia(w, r)
			return
		case "/api/thumb":
			serveThumbnail(w, r)
			return
		default:
			http.NotFound(w, r)
		}
	})
}

func main() {
	for _, arg := range os.Args[1:] {
		if arg == "--self-check" {
			fmt.Printf("OK %s\n", strings.TrimSpace(embeddedVersion))
			os.Exit(0)
		}
	}
	go updater.CleanupOldBinary("")

	frontendFS, err := fs.Sub(embeddedAssets, "frontend")
	if err != nil {
		log.Fatal(err)
	}

	app := NewApp()

	err = wails.Run(&options.App{
		Title:     "Local yt-dlp Manager",
		Width:     1240,
		Height:    800,
		MinWidth:  720,
		MinHeight: 520,
		AssetServer: &assetserver.Options{
			Assets:  frontendFS,
			Handler: newMediaHandler(),
		},
		BackgroundColour: &options.RGBA{R: 244, G: 247, B: 251, A: 1},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind: []any{
			app,
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
