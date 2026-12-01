package ytdlp

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"yt-dlp-manager/internal/paths"
)

const StartToleranceSeconds = 0.05

func BuildFrameProbeCommand(targetPath string) []string {
	return []string{
		paths.FfprobePath(),
		"-v", "error",
		"-select_streams", "v:0",
		"-show_frames",
		"-show_entries", "frame=best_effort_timestamp_time,pkt_dts_time,pkt_size,pict_type",
		"-of", "json",
		targetPath,
	}
}

type probeFramesPayload struct {
	Frames []map[string]any `json:"frames"`
}

func FindFirstDecodedKeyframe(rawOutput string) (*float64, int, error) {
	var payload probeFramesPayload
	if err := json.Unmarshal([]byte(rawOutput), &payload); err != nil {
		return nil, 0, errors.New("ffprobe вернул некорректные данные о кадрах")
	}

	for _, frame := range payload.Frames {
		pictType, _ := frame["pict_type"].(string)
		if pictType != "I" {
			continue
		}
		pktSize, ok1 := parseIntField(frame["pkt_size"])
		tsVal := frame["best_effort_timestamp_time"]
		if tsVal == nil {
			tsVal = frame["pkt_dts_time"]
		}
		ts, ok2 := parseFloatField(tsVal)
		if !ok1 || !ok2 {
			continue
		}
		if pktSize > 0 && ts >= 0 {
			return &ts, pktSize, nil
		}
	}
	return nil, 0, nil
}

func parseIntField(val any) (int, bool) {
	switch v := val.(type) {
	case float64:
		return int(v), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil
	}
	return 0, false
}

func parseFloatField(val any) (float64, bool) {
	switch v := val.(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	}
	return 0, false
}

func NeedsKeyframeTrim(timestamp *float64) bool {
	return timestamp != nil && *timestamp > StartToleranceSeconds
}

func TemporaryKeyframeOutputPath(targetPath string) string {
	dir := filepath.Dir(targetPath)
	ext := filepath.Ext(targetPath)
	stem := strings.TrimSuffix(filepath.Base(targetPath), ext)
	return filepath.Join(dir, stem+".keyframe-fix"+ext)
}

func BuildKeyframeTrimCommand(targetPath string, timestamp float64) ([]string, string) {
	temporary := TemporaryKeyframeOutputPath(targetPath)
	cmd := []string{
		paths.FfmpegPath(),
		"-y",
		"-ss", fmt.Sprintf("%.6f", timestamp),
		"-i", targetPath,
		"-map", "0",
		"-c", "copy",
		"-avoid_negative_ts", "make_zero",
		temporary,
	}
	return cmd, temporary
}
