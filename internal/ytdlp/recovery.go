package ytdlp

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type Failure struct {
	Code       string
	Action     string
	Message    string
	RetryAfter int
}

var (
	http429Re       = regexp.MustCompile(`http error 429|status(?: code)?[=: ]+429`)
	retryAfterRe    = regexp.MustCompile(`retry-after\D{0,5}(\d+)`)
	accessReqRe     = regexp.MustCompile(`http error (401|407)|login required|sign in|private video|deleted|geo(?:graphically)? restricted|\bdrm\b`)
	formatMissingRe = regexp.MustCompile(`requested format.*not available|format .*not available`)
	localFatalRe    = regexp.MustCompile(`no space left|disk full|permission denied|access is denied|invalid argument|not recognized|no such file.*(?:yt-dlp|ffmpeg|ffprobe)`)
	cdnExpiredRe    = regexp.MustCompile(`http error (403|410)`)
	http5xxRe       = regexp.MustCompile(`http error 5\d\d|status(?: code)?[=: ]+5\d\d`)
	networkRe       = regexp.MustCompile(`timed? ?out|connection (?:reset|refused|aborted)|temporary failure in name resolution|name or service not known|getaddrinfo failed|network is unreachable`)
)

func ClassifyFailure(stage string, returnCode int, diagnosticLines []string, stopped bool) Failure {
	if stopped {
		return Failure{Code: "stopped", Action: "stopped", Message: "Остановлено пользователем"}
	}
	tail := diagnosticLines
	if len(tail) > 40 {
		tail = tail[len(tail)-40:]
	}
	text := strings.ToLower(strings.Join(tail, "\n"))

	if stage == "postprocessing" || strings.Contains(text, "ffmpeg error") || strings.Contains(text, "ffprobe error") {
		return Failure{
			Code:    "postprocess_failed",
			Action:  "postprocess",
			Message: "Ошибка обработки ffmpeg/ffprobe; исходные дорожки сохранены",
		}
	}
	if http429Re.MatchString(text) {
		wait := 60
		if m := retryAfterRe.FindStringSubmatch(text); len(m) > 1 {
			if parsed, err := strconv.Atoi(m[1]); err == nil && parsed > wait {
				wait = parsed
			}
		}
		return Failure{
			Code:       "http_429",
			Action:     "retry_429",
			Message:    "Сервер ограничил частоту запросов (HTTP 429)",
			RetryAfter: wait,
		}
	}
	if accessReqRe.MatchString(text) {
		return Failure{
			Code:    "access_required",
			Action:  "user",
			Message: "Требуется проверить доступ, cookies, proxy или ограничения видео",
		}
	}
	if formatMissingRe.MatchString(text) {
		return Failure{
			Code:    "format_missing",
			Action:  "user",
			Message: "Выбранный format_id исчез; обновите список и выберите формат заново",
		}
	}
	if localFatalRe.MatchString(text) {
		return Failure{
			Code:    "local_fatal",
			Action:  "fatal",
			Message: "Локальная ошибка диска, доступа, executable или параметров",
		}
	}
	if stage == "downloading" && cdnExpiredRe.MatchString(text) {
		return Failure{
			Code:    "cdn_expired",
			Action:  "refresh_once",
			Message: "Ссылка потока отклонена (HTTP 403/410); требуется обновление метаданных",
		}
	}
	if http5xxRe.MatchString(text) {
		return Failure{
			Code:    "http_5xx",
			Action:  "retry",
			Message: "Временная ошибка сервера",
		}
	}
	if networkRe.MatchString(text) {
		return Failure{
			Code:    "network",
			Action:  "retry",
			Message: "Соединение прервано или истекло время ожидания",
		}
	}
	return Failure{
		Code:    "unknown",
		Action:  "manual",
		Message: fmt.Sprintf("Неизвестная ошибка yt-dlp (код %d)", returnCode),
	}
}

func RetryDelay(restartNumber int) int {
	delays := []int{5, 10, 20, 40, 60}
	idx := restartNumber - 1
	if idx < 0 {
		idx = 0
	} else if idx >= len(delays) {
		idx = len(delays) - 1
	}
	return delays[idx]
}
