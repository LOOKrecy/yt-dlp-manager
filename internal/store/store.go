package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"yt-dlp-manager/internal/models"
	"yt-dlp-manager/internal/paths"
)

const MaxHistoryItems = 300

var (
	mu      sync.Mutex
	notices []string
)

func Notices() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, len(notices))
	copy(out, notices)
	return out
}

func AtomicWrite(targetPath string, data any) error {
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(targetPath), "."+filepath.Base(targetPath)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, targetPath)
}

func ReadJSON(targetPath string, dest any) (bool, error) {
	mu.Lock()
	defer mu.Unlock()
	return readUnlocked(targetPath, dest)
}

func readUnlocked(targetPath string, dest any) (bool, error) {
	raw, err := os.ReadFile(targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		notices = append(notices, fmt.Sprintf("Не удалось прочитать %s: %v", filepath.Base(targetPath), err))
		return false, err
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		stamp := time.Now().Format("20060102-150405")
		backup := fmt.Sprintf("%s.corrupt-%s", targetPath, stamp)
		if moveErr := os.Rename(targetPath, backup); moveErr == nil {
			notices = append(notices, fmt.Sprintf("Повреждённый %s сохранён как %s: %v", filepath.Base(targetPath), filepath.Base(backup), err))
		} else {
			notices = append(notices, fmt.Sprintf("Не удалось прочитать %s: %v", filepath.Base(targetPath), err))
		}
		return false, err
	}
	return true, nil
}

func LoadConfig() models.AppConfig {
	_ = paths.EnsureProjectDirs()
	cfg := models.DefaultConfig()
	cfgPath := paths.ConfigPath()
	if !paths.FileExists(cfgPath) {
		_ = SaveConfig(cfg)
		paths.SetToolPaths(cfg.YtDlpPath, cfg.FfmpegPath, cfg.FfprobePath, cfg.DenoPath)
		return cfg
	}
	ok, err := ReadJSON(cfgPath, &cfg)
	if !ok || err != nil {
		def := models.DefaultConfig()
		paths.SetToolPaths(def.YtDlpPath, def.FfmpegPath, def.FfprobePath, def.DenoPath)
		return def
	}
	cfg.Normalize()
	paths.SetToolPaths(cfg.YtDlpPath, cfg.FfmpegPath, cfg.FfprobePath, cfg.DenoPath)
	return cfg
}

func SaveConfig(cfg models.AppConfig) error {
	_ = paths.EnsureProjectDirs()
	cfg.Normalize()
	paths.SetToolPaths(cfg.YtDlpPath, cfg.FfmpegPath, cfg.FfprobePath, cfg.DenoPath)
	mu.Lock()
	defer mu.Unlock()
	return AtomicWrite(paths.ConfigPath(), cfg)
}

type historyEnvelope struct {
	SchemaVersion int                   `json:"schema_version"`
	Items         []models.HistoryEntry `json:"items"`
}

func LoadHistory() []models.HistoryEntry {
	_ = paths.EnsureProjectDirs()
	histPath := paths.HistoryPath()
	if !paths.FileExists(histPath) {
		_ = SaveHistory([]models.HistoryEntry{})
		return []models.HistoryEntry{}
	}
	mu.Lock()
	defer mu.Unlock()

	raw, err := os.ReadFile(histPath)
	if err != nil {
		return []models.HistoryEntry{}
	}

	var env historyEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		var legacy []models.HistoryEntry
		if err2 := json.Unmarshal(raw, &legacy); err2 != nil {
			stamp := time.Now().Format("20060102-150405")
			backup := fmt.Sprintf("%s.corrupt-%s", histPath, stamp)
			_ = os.Rename(histPath, backup)
			notices = append(notices, fmt.Sprintf("Повреждённый %s сохранён как %s: %v", filepath.Base(histPath), filepath.Base(backup), err))
			return []models.HistoryEntry{}
		}
		env.Items = legacy
	}

	for i := range env.Items {
		if len(env.Items[i].RequestSnapshot) == 0 {
			env.Items[i].Incomplete = true
		}
		if env.Items[i].Attempts == nil {
			env.Items[i].Attempts = []models.AttemptRecord{}
		}
	}
	return env.Items
}

func SaveHistory(entries []models.HistoryEntry) error {
	_ = paths.EnsureProjectDirs()
	if len(entries) > MaxHistoryItems {
		entries = entries[:MaxHistoryItems]
	}
	mu.Lock()
	defer mu.Unlock()
	return AtomicWrite(paths.HistoryPath(), historyEnvelope{
		SchemaVersion: 2,
		Items:         entries,
	})
}

func AddHistory(entry models.HistoryEntry) error {
	_ = paths.EnsureProjectDirs()
	mu.Lock()
	defer mu.Unlock()

	var env historyEnvelope
	if paths.FileExists(paths.HistoryPath()) {
		_, _ = readUnlocked(paths.HistoryPath(), &env)
	}
	filtered := make([]models.HistoryEntry, 0, len(env.Items)+1)
	if entry.Attempts == nil {
		entry.Attempts = []models.AttemptRecord{}
	}
	filtered = append(filtered, entry)
	for _, item := range env.Items {
		if entry.JobID != "" && item.JobID == entry.JobID {
			continue
		}
		filtered = append(filtered, item)
		if len(filtered) >= MaxHistoryItems {
			break
		}
	}
	return AtomicWrite(paths.HistoryPath(), historyEnvelope{
		SchemaVersion: 2,
		Items:         filtered,
	})
}

func ClearHistory() error {
	return SaveHistory([]models.HistoryEntry{})
}
