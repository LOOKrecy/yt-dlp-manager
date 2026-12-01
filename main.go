package main

import (
	"embed"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"yt-dlp-manager/internal/paths"
)

//go:embed all:frontend
var embeddedAssets embed.FS

func newMediaHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/favicon.ico":
			w.WriteHeader(http.StatusNoContent)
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
		Height:    880,
		MinWidth:  860,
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
