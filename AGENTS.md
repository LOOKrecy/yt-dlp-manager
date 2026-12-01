# AGENTS.md

## Project

This project is a local Windows-only native desktop application for managing `yt-dlp.exe` through a single-window UI powered by Go and Wails v2 (Edge WebView2).

The app is not a web service and must not open any TCP/HTTP network listening ports.

## Architecture

Use:

- Go 1.22+
- Wails v2 (`github.com/wailsapp/wails/v2`) with embedded assets (`embed.FS`)
- Vanilla HTML/CSS/JavaScript (no frontend bundlers)
- JSON files for config, jobs, and history
- `os/exec` without invoking `cmd.exe` or PowerShell for running `yt-dlp.exe`, `ffmpeg.exe`, `ffprobe.exe`, and `deno.exe`

Do not use:

- Python / FastAPI / Uvicorn / Gradio
- React / Vue / Angular
- Docker
- Node.js build tools
- Shell command strings (`cmd /c`) for user-controlled commands

## Security rules

Never build a shell command as one string for execution.

Always run `yt-dlp.exe` and media tools via `exec.Command` using an explicit slice of arguments, with `HideWindow: true` on Windows.

User-provided extra arguments must be parsed safely (`CommandLineToArgvW`-compatible) and conflicting lifecycle flags must be rejected.

Do not expose any listening TCP socket; serve local media previews only through the in-process Wails `AssetServer.Handler` after path validation.

## Expected project layout

- `main.go`
- `app.go`
- `wails.json`
- `go.mod`
- `internal/models/`
- `internal/paths/`
- `internal/store/`
- `internal/ytdlp/`
- `internal/manager/`
- `frontend/index.html`
- `frontend/styles.css`
- `frontend/app.js`
- `frontend/format_logic.js`
- `bin/yt-dlp.exe`
- `bin/ffmpeg.exe`
- `bin/ffprobe.exe`
- `bin/deno.exe` (optional)
- `data/config.json`
- `data/history.json`
- `data/jobs.json`
- `Downloads/`
- `logs/`
- `yt-dlp-manager.exe` (built binary)
- `README.md`

## Development style

Keep code simple, idiomatic, and explicit.

Prefer small packages and clear functions.

Do not hide errors. Return clear Russian error messages to the frontend.

## Verification

Before considering the task complete:

1. `go test ./...` passes.
2. `yt-dlp-manager.exe` builds cleanly as a Windows GUI binary (`-H windowsgui`).
3. Config and history load and save compatibly with existing `data/*.json`.
4. Environment check detects `yt-dlp.exe`, `ffmpeg.exe`, `ffprobe.exe`, and `deno.exe`.
5. Native folder and cookies file selection dialogs work.
6. Format list can be requested and a selected format can be used for download.
7. Logs and progress stream to the UI, downloads can be stopped, history is saved, and media preview works.
