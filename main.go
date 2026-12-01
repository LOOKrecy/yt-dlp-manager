package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"yt-dlp-manager/internal/paths"
	"yt-dlp-manager/internal/procutil"
)

//go:embed all:frontend
var embeddedAssets embed.FS

//go:embed yt-dlp-manager.ico
var embeddedIcon []byte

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
)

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
		ffmpegPath := paths.FfmpegPath()
		if !paths.FileExists(ffmpegPath) {
			http.NotFound(w, r)
			return
		}
		select {
		case thumbSem <- struct{}{}:
			defer func() { <-thumbSem }()
		case <-r.Context().Done():
			return
		}
		// Double-check after acquiring semaphore
		if !paths.FileExists(cachePath) {
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			defer cancel()

			tmpPath := fmt.Sprintf("%s.%d.tmp.jpg", cachePath, time.Now().UnixNano())
			defer func() { _ = os.Remove(tmpPath) }()

			cmd := procutil.CommandContext(
				ctx,
				ffmpegPath,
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
				// Another concurrent worker might have placed it; check again.
				if !paths.FileExists(cachePath) {
					http.NotFound(w, r)
					return
				}
			}
		}
	}

	file, err := os.Open(cachePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	cStat, err := file.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeContent(w, r, filepath.Base(cachePath), cStat.ModTime(), file)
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
			http.ServeContent(w, r, filepath.Base(resolved), stat.ModTime(), file)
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
	frontendFS, err := fs.Sub(embeddedAssets, "frontend")
	if err != nil {
		log.Fatal(err)
	}

	app := NewApp()

	err = wails.Run(&options.App{
		Title:     "Local yt-dlp Manager",
		Width:     1280,
		Height:    840,
		MinWidth:  880,
		MinHeight: 620,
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
