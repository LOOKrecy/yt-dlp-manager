package ytdlp

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sort"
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
		"-read_intervals", "%+12",
		"-show_frames",
		"-show_entries", "frame=best_effort_timestamp_time,pkt_dts_time,pkt_size,pict_type",
		"-of", "json",
		targetPath,
	}
}

func BuildKeyframeWindowProbeCommand(targetPath string, aroundSec float64) []string {
	winStart := math.Max(0, aroundSec-20)
	winEnd := aroundSec + 20
	return []string{
		paths.FfprobePath(),
		"-v", "error",
		"-select_streams", "v:0",
		"-read_intervals", fmt.Sprintf("%.3f%%%.3f", winStart, winEnd),
		"-show_entries", "packet=pts_time,dts_time,flags",
		"-of", "json",
		targetPath,
	}
}

type probePacketsPayload struct {
	Packets []map[string]any `json:"packets"`
}

// FindNearestKeyframe returns the video keyframe timestamp closest to targetSec
// that lies strictly before endSec (or falls back to targetSec if none found).
func FindNearestKeyframe(rawOutput string, targetSec, endSec float64) (float64, bool, error) {
	return FindNearestKeyframeInRange(rawOutput, targetSec, 0, endSec-0.05)
}

// FindNearestKeyframeInRange returns the video keyframe timestamp closest to targetSec
// within [minSec, maxSec] inclusive (or falls back to targetSec if none found).
func FindNearestKeyframeInRange(rawOutput string, targetSec, minSec, maxSec float64) (float64, bool, error) {
	var payload probePacketsPayload
	if err := json.Unmarshal([]byte(rawOutput), &payload); err != nil {
		return targetSec, false, errors.New("ffprobe вернул некорректные данные о пакетах")
	}
	var keyframes []float64
	for _, pkt := range payload.Packets {
		flags, _ := pkt["flags"].(string)
		if !strings.Contains(flags, "K") {
			continue
		}
		tsVal := pkt["pts_time"]
		if tsVal == nil {
			tsVal = pkt["dts_time"]
		}
		ts, ok := parseFloatField(tsVal)
		if !ok || ts < 0 {
			continue
		}
		keyframes = append(keyframes, ts)
	}
	if len(keyframes) == 0 {
		return targetSec, false, nil
	}
	sort.Float64s(keyframes)

	best := -1.0
	bestDist := math.MaxFloat64
	for _, kf := range keyframes {
		if kf < minSec || kf > maxSec {
			continue
		}
		dist := math.Abs(kf - targetSec)
		if dist < bestDist {
			bestDist = dist
			best = kf
		}
	}
	if best < 0 {
		return targetSec, false, nil
	}
	return best, true, nil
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

func BuildLosslessTrimCommand(targetPath string, startSec, durationSec float64, outPath string) []string {
	cmd := []string{
		paths.FfmpegPath(),
		"-hide_banner",
		"-loglevel", "error",
		"-y",
	}
	if startSec > 0 {
		cmd = append(cmd, "-ss", fmt.Sprintf("%.6f", startSec))
	}
	cmd = append(cmd,
		"-i", targetPath,
		"-t", fmt.Sprintf("%.6f", durationSec),
		"-map", "0",
		"-c", "copy",
		"-avoid_negative_ts", "make_zero",
	)
	ext := strings.ToLower(filepath.Ext(targetPath))
	if ext == ".mp4" || ext == ".mov" || ext == ".m4v" {
		cmd = append(cmd, "-movflags", "+faststart")
	}
	cmd = append(cmd, outPath)
	return cmd
}

func BuildLosslessTrimToEndCommand(targetPath string, startSec float64, outPath string) []string {
	cmd := []string{
		paths.FfmpegPath(),
		"-hide_banner",
		"-loglevel", "error",
		"-y",
		"-ss", fmt.Sprintf("%.6f", startSec),
		"-i", targetPath,
		"-map", "0",
		"-c", "copy",
		"-avoid_negative_ts", "make_zero",
	}
	ext := strings.ToLower(filepath.Ext(targetPath))
	if ext == ".mp4" || ext == ".mov" || ext == ".m4v" {
		cmd = append(cmd, "-movflags", "+faststart")
	}
	cmd = append(cmd, outPath)
	return cmd
}

// FormatConcatFileList formats ffmpeg concat demuxer entries using basenames
// (list file must reside in the same directory as part files).
func FormatConcatFileList(partPaths []string) string {
	var b strings.Builder
	for _, p := range partPaths {
		name := filepath.Base(p)
		escaped := strings.ReplaceAll(name, `'`, `'\''`)
		b.WriteString("file '")
		b.WriteString(escaped)
		b.WriteString("'\n")
	}
	return b.String()
}

func BuildLosslessConcatCommand(listPath, targetExt, outPath string) []string {
	cmd := []string{
		paths.FfmpegPath(),
		"-hide_banner",
		"-loglevel", "error",
		"-y",
		"-f", "concat",
		"-safe", "0",
		"-i", listPath,
		"-map", "0",
		"-c", "copy",
	}
	ext := strings.ToLower(targetExt)
	if ext == ".mp4" || ext == ".mov" || ext == ".m4v" {
		cmd = append(cmd, "-movflags", "+faststart")
	}
	cmd = append(cmd, outPath)
	return cmd
}
