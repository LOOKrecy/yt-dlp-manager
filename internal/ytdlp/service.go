package ytdlp

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"yt-dlp-manager/internal/models"
	"yt-dlp-manager/internal/paths"
)

var FallbackImpersonateTargets = []string{
	"chrome", "chrome-110", "chrome-120", "edge", "safari", "firefox",
}

var (
	hiddenFlags = map[string]bool{
		"--proxy":          true,
		"--cookies":        true,
		"--add-header":     true,
		"--username":       true,
		"--password":       true,
		"--video-password": true,
	}
	forbiddenExtraFlags = map[string]bool{
		"--no-continue":       true,
		"--no-part":           true,
		"--force-overwrites":  true,
		"--no-progress":       true,
		"--exec":              true,
		"-o":                  true,
		"--output":            true,
		"-p":                  true,
		"-P":                  true,
		"--paths":             true,
		"--print":             true,
		"--progress-template": true,
		"--playlist-items":    true,
		"--yes-playlist":      true,
		"--max-downloads":     true,
	}
	sensitiveFlagRe  = regexp.MustCompile(`(?i)(--(?:proxy|cookies?|add-header|username|password|video-password))(?:=|\s+)(?:"[^"]*"|'[^']*'|\S+)`)
	urlCredsRe       = regexp.MustCompile(`(?i)(://)[^/\s:@]+:[^/\s@]*@`)
	urlQueryRe       = regexp.MustCompile(`(?i)(https?://[^\s?#]+)\?[^\s]+`)
	headerSecretRe   = regexp.MustCompile(`(?i)(authorization|cookie|token|api[_-]?key)(\s*[:=]\s*)(?:(?:bearer|basic)\s+)?[^\s,;]+`)
	explicitFormatRe = regexp.MustCompile(`^[\p{L}\p{N}_.-]+(?:\+[\p{L}\p{N}_.-]+)*$`)
	autoFormatRe     = regexp.MustCompile(`(?i)^(?:(?:best|worst)(?:video|audio)?|[bw](?:v|a)?)(?:\.\d+)?$`)
	formatExtensions = map[string]bool{
		"mp4": true, "m4a": true, "webm": true, "mkv": true, "mov": true,
		"mp3": true, "aac": true, "flac": true, "wav": true, "opus": true,
		"ogg": true, "oga": true, "mka": true, "m4v": true, "avi": true,
		"flv": true, "3gp": true, "3g2": true, "mpg": true, "mpeg": true,
		"ts": true, "m2ts": true, "aiff": true, "alac": true,
		"all": true, "mergeall": true,
	}
)

func QuoteCommand(args []string) string {
	escaped := make([]string, len(args))
	for i, arg := range args {
		escaped[i] = syscall.EscapeArg(arg)
	}
	return strings.Join(escaped, " ")
}

func RedactArgs(args []string) []string {
	result := make([]string, len(args))
	copy(result, args)
	for i := 0; i+1 < len(result); i++ {
		if hiddenFlags[result[i]] {
			result[i+1] = "***"
		}
	}
	for i, arg := range result {
		if idx := strings.IndexByte(arg, '='); idx > 0 {
			name := arg[:idx]
			if hiddenFlags[name] {
				result[i] = name + "=***"
			}
		}
	}
	if len(result) > 0 {
		last := result[len(result)-1]
		if parsed, err := url.Parse(last); err == nil && parsed.Scheme != "" && parsed.RawQuery != "" {
			result[len(result)-1] = parsed.Scheme + "://" + parsed.Host + parsed.Path + "?…"
		}
	}
	return result
}

func RedactDiagnosticText(text string) string {
	redacted := sensitiveFlagRe.ReplaceAllString(text, "${1}=***")
	redacted = urlCredsRe.ReplaceAllString(redacted, "${1}***:***@")
	redacted = urlQueryRe.ReplaceAllString(redacted, "${1}?…")
	redacted = headerSecretRe.ReplaceAllString(redacted, "${1}${2}***")
	return redacted
}

func SplitExtraArgs(extraArgs string) ([]string, error) {
	if strings.TrimSpace(extraArgs) == "" {
		return nil, nil
	}
	args, err := splitWindowsCommandLine(extraArgs)
	if err != nil {
		return nil, fmt.Errorf("Не удалось разобрать дополнительные параметры: %w", err)
	}
	if err := rejectConflictingArgs(args); err != nil {
		return nil, err
	}
	return args, nil
}

func splitWindowsCommandLine(command string) ([]string, error) {
	var result []string
	var current strings.Builder
	quoted := false
	slashes := 0
	hasToken := false

	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if ch == '\\' {
			slashes++
			hasToken = true
			continue
		}
		if ch == '"' {
			current.WriteString(strings.Repeat(`\`, slashes/2))
			if slashes%2 == 1 {
				current.WriteRune('"')
			} else {
				quoted = !quoted
			}
			slashes = 0
			hasToken = true
			continue
		}
		if slashes > 0 {
			current.WriteString(strings.Repeat(`\`, slashes))
			slashes = 0
		}
		if unicode.IsSpace(ch) && !quoted {
			if hasToken {
				result = append(result, current.String())
				current.Reset()
				hasToken = false
			}
			continue
		}
		current.WriteRune(ch)
		hasToken = true
	}
	if slashes > 0 {
		current.WriteString(strings.Repeat(`\`, slashes))
	}
	if quoted {
		return nil, errors.New("незакрытая двойная кавычка")
	}
	if hasToken {
		result = append(result, current.String())
	}
	return result, nil
}

func rejectConflictingArgs(args []string) error {
	for _, arg := range args {
		name := arg
		if idx := strings.IndexByte(arg, '='); idx >= 0 {
			name = arg[:idx]
		}
		if forbiddenExtraFlags[name] ||
			(strings.HasPrefix(name, "-o") && name != "--") ||
			(strings.HasPrefix(name, "-P") && name != "--") {
			return fmt.Errorf("Параметр %s запрещён: он нарушает гарантии докачки и диагностики", name)
		}
	}
	return nil
}

type accessConfig struct {
	URL                string
	ProxyEnabled       bool
	Proxy              string
	ProxyAuthEnabled   bool
	ProxyUsername      string
	ProxyPassword      string
	CookiesEnabled     bool
	CookiesFile        string
	ImpersonateEnabled bool
	ImpersonateTarget  string
	DenoEnabled        bool
}

func BuildProxyURL(rawProxy string, authEnabled bool, username, password string) (string, error) {
	trimmed := strings.TrimSpace(rawProxy)
	if trimmed == "" {
		return "", errors.New("Proxy включён, но строка proxy пустая")
	}
	if !authEnabled {
		return trimmed, nil
	}
	user := strings.TrimSpace(username)
	if user == "" {
		return "", errors.New("Авторизация proxy включена, но имя пользователя не указано")
	}
	candidate := trimmed
	if !strings.Contains(candidate, "://") {
		candidate = "http://" + candidate
	}
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.Host == "" {
		return "", errors.New("Некорректный адрес proxy для авторизации")
	}
	parsed.User = url.UserPassword(user, password)
	return parsed.String(), nil
}

func validateAccess(ac accessConfig) error {
	if strings.TrimSpace(ac.URL) == "" {
		return errors.New("URL не указан")
	}
	if ac.ProxyEnabled {
		if _, err := BuildProxyURL(ac.Proxy, ac.ProxyAuthEnabled, ac.ProxyUsername, ac.ProxyPassword); err != nil {
			return err
		}
	}
	if ac.CookiesEnabled {
		if strings.TrimSpace(ac.CookiesFile) == "" {
			return errors.New("Cookies-файл включён, но путь не указан")
		}
		cookiesPath := paths.ResolveUserPath(ac.CookiesFile, "")
		if !paths.FileExists(cookiesPath) {
			return fmt.Errorf("Cookies-файл не найден: %s", cookiesPath)
		}
	}
	if ac.ImpersonateEnabled && strings.TrimSpace(ac.ImpersonateTarget) == "" {
		return errors.New("Impersonate включён, но browser target не выбран")
	}
	return nil
}

func appendAccessArgs(args []string, ac accessConfig) []string {
	if ffRes := paths.ResolveFfmpeg(); ffRes.Exists && !ffRes.IsLocal {
		args = append(args, "--ffmpeg-location", filepath.Dir(ffRes.Path))
	}
	if ac.DenoEnabled {
		if denoPath := paths.FindDenoPath(); denoPath != "" {
			args = append(args, "--js-runtimes", "deno:"+denoPath)
		}
	}
	if ac.ProxyEnabled {
		proxyVal, err := BuildProxyURL(ac.Proxy, ac.ProxyAuthEnabled, ac.ProxyUsername, ac.ProxyPassword)
		if err != nil {
			proxyVal = strings.TrimSpace(ac.Proxy)
		}
		args = append(args, "--proxy", proxyVal)
	}
	if ac.CookiesEnabled {
		args = append(args, "--cookies", paths.ResolveUserPath(ac.CookiesFile, ""))
	}
	if ac.ImpersonateEnabled {
		args = append(args, "--impersonate", strings.TrimSpace(ac.ImpersonateTarget))
	}
	return args
}

func appendDownloadModeArgs(args []string, req models.DownloadRequest) []string {
	switch req.DownloadMode {
	case "video":
		return append(args, "-f", "bestvideo+bestaudio/best")
	case "video_only":
		return append(args, "-f", "bestvideo")
	case "audio":
		return append(args, "-x", "--audio-format", req.AudioFormat)
	default:
		return append(args, "-f", strings.TrimSpace(req.SelectedFormat))
	}
}

func appendSectionArgs(args []string, req models.DownloadRequest) []string {
	if req.SectionEnabled {
		args = append(args, "--download-sections", fmt.Sprintf("*%s-%s", strings.TrimSpace(req.SectionStart), strings.TrimSpace(req.SectionEnd)))
	}
	return args
}

func ParseTimeSeconds(value string) (float64, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0, errors.New("Время не указано")
	}
	mainPart := trimmed
	fracSeconds := 0.0
	if dotIdx := strings.IndexByte(trimmed, '.'); dotIdx >= 0 {
		mainPart = trimmed[:dotIdx]
		fracStr := trimmed[dotIdx+1:]
		if fracStr == "" || len(fracStr) > 3 {
			return 0, errors.New("Миллисекунды должны содержать от 1 до 3 цифр")
		}
		for _, r := range fracStr {
			if r < '0' || r > '9' {
				return 0, errors.New("Время должно содержать только числа")
			}
		}
		padded := fracStr + strings.Repeat("0", 3-len(fracStr))
		ms, err := strconv.Atoi(padded)
		if err != nil || ms < 0 || ms > 999 {
			return 0, errors.New("Некорректные миллисекунды фрагмента")
		}
		fracSeconds = float64(ms) / 1000.0
	}

	parts := strings.Split(mainPart, ":")
	var hours, minutes, seconds int
	var err1, err2, err3 error
	switch len(parts) {
	case 1:
		seconds, err3 = strconv.Atoi(parts[0])
	case 2:
		minutes, err2 = strconv.Atoi(parts[0])
		seconds, err3 = strconv.Atoi(parts[1])
	case 3:
		hours, err1 = strconv.Atoi(parts[0])
		minutes, err2 = strconv.Atoi(parts[1])
		seconds, err3 = strconv.Atoi(parts[2])
	default:
		return 0, errors.New("Время должно быть в формате HH:MM:SS[.mmm], MM:SS[.mmm] или SS[.mmm]")
	}
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, errors.New("Время должно содержать только числа")
	}
	if hours < 0 || minutes < 0 || minutes > 59 || seconds < 0 || seconds > 59 {
		return 0, errors.New("Некорректное время фрагмента")
	}
	return float64(hours*3600+minutes*60+seconds) + fracSeconds, nil
}

func ParseTime(value string) (int, error) {
	secs, err := ParseTimeSeconds(value)
	if err != nil {
		return 0, err
	}
	return int(secs), nil
}

func ValidateDownloadRequest(req models.DownloadRequest) error {
	ac := accessConfig{
		URL:                req.URL,
		ProxyEnabled:       req.ProxyEnabled,
		Proxy:              req.Proxy,
		ProxyAuthEnabled:   req.ProxyAuthEnabled,
		ProxyUsername:      req.ProxyUsername,
		ProxyPassword:      req.ProxyPassword,
		CookiesEnabled:     req.CookiesEnabled,
		CookiesFile:        req.CookiesFile,
		ImpersonateEnabled: req.ImpersonateEnabled,
		ImpersonateTarget:  req.ImpersonateTarget,
		DenoEnabled:        req.DenoEnabled,
	}
	if err := validateAccess(ac); err != nil {
		return err
	}
	if !paths.ResolveYtDlp().Exists {
		return errors.New("yt-dlp.exe не найден (ни в папке bin, ни в PATH, ни по указанному пути)")
	}
	if req.SectionEnabled {
		if !paths.ResolveFfmpeg().Exists {
			return errors.New("ffmpeg.exe не найден: он нужен для загрузки фрагментов")
		}
		start, err := ParseTimeSeconds(req.SectionStart)
		if err != nil {
			return err
		}
		end, err := ParseTimeSeconds(req.SectionEnd)
		if err != nil {
			return err
		}
		if end <= start {
			return errors.New("Конец фрагмента должен быть больше начала")
		}
		if req.SectionKeyframeFix && !paths.ResolveFfprobe().Exists {
			return errors.New("ffprobe.exe не найден: он нужен для поиска первого ключевого кадра")
		}
	}
	if req.DownloadMode == "manual" && strings.TrimSpace(req.SelectedFormat) == "" {
		return errors.New("В ручном режиме формат не выбран")
	}
	if _, err := paths.EnsureWritableDirectory(req.DownloadDir); err != nil {
		return err
	}
	return nil
}

func BuildFormatCommand(req models.FormatRequest) ([]string, error) {
	ac := accessConfig{
		URL:                req.URL,
		ProxyEnabled:       req.ProxyEnabled,
		Proxy:              req.Proxy,
		ProxyAuthEnabled:   req.ProxyAuthEnabled,
		ProxyUsername:      req.ProxyUsername,
		ProxyPassword:      req.ProxyPassword,
		CookiesEnabled:     req.CookiesEnabled,
		CookiesFile:        req.CookiesFile,
		ImpersonateEnabled: req.ImpersonateEnabled,
		ImpersonateTarget:  req.ImpersonateTarget,
		DenoEnabled:        req.DenoEnabled,
	}
	if err := validateAccess(ac); err != nil {
		return nil, err
	}
	if !paths.ResolveYtDlp().Exists {
		return nil, errors.New("yt-dlp.exe не найден (ни в папке bin, ни в PATH, ни по указанному пути)")
	}
	extra, err := SplitExtraArgs(req.ExtraArgs)
	if err != nil {
		return nil, err
	}
	args := []string{paths.YtDlpPath(), "--ignore-config", "--dump-single-json", "--skip-download", "--no-playlist"}
	args = appendAccessArgs(args, ac)
	args = append(args, extra...)
	args = append(args, strings.TrimSpace(req.URL))
	return args, nil
}

func BuildOutputProbeCommand(req models.DownloadRequest) ([]string, error) {
	if err := ValidateDownloadRequest(req); err != nil {
		return nil, err
	}
	downloadDir, err := paths.EnsureWritableDirectory(req.DownloadDir)
	if err != nil {
		return nil, err
	}
	tmpl, err := paths.BuildOutputTemplate(downloadDir, req.FilenameTemplate)
	if err != nil {
		return nil, err
	}
	extra, err := SplitExtraArgs(req.ExtraArgs)
	if err != nil {
		return nil, err
	}
	ac := accessConfig{
		URL:                req.URL,
		ProxyEnabled:       req.ProxyEnabled,
		Proxy:              req.Proxy,
		ProxyAuthEnabled:   req.ProxyAuthEnabled,
		ProxyUsername:      req.ProxyUsername,
		ProxyPassword:      req.ProxyPassword,
		CookiesEnabled:     req.CookiesEnabled,
		CookiesFile:        req.CookiesFile,
		ImpersonateEnabled: req.ImpersonateEnabled,
		ImpersonateTarget:  req.ImpersonateTarget,
		DenoEnabled:        req.DenoEnabled,
	}
	args := []string{paths.YtDlpPath(), "--skip-download", "--print", "%(filename)j"}
	args = appendAccessArgs(args, ac)
	args = appendDownloadModeArgs(args, req)
	args = appendSectionArgs(args, req)
	args = append(args, "-o", tmpl)
	args = append(args, extra...)
	args = append(args, strings.TrimSpace(req.URL))
	return args, nil
}

func BuildDownloadCommand(req models.DownloadRequest, attempt int, outputTemplate string, resolvedFormat string) ([]string, error) {
	if err := ValidateDownloadRequest(req); err != nil {
		return nil, err
	}
	downloadDir, err := paths.EnsureWritableDirectory(req.DownloadDir)
	if err != nil {
		return nil, err
	}
	if outputTemplate == "" {
		outputTemplate, err = paths.BuildOutputTemplate(downloadDir, req.FilenameTemplate)
		if err != nil {
			return nil, err
		}
	}
	extra, err := SplitExtraArgs(req.ExtraArgs)
	if err != nil {
		return nil, err
	}

	args := []string{
		paths.YtDlpPath(),
		"--ignore-config",
		"--no-playlist",
		"--newline",
		"--no-simulate",
		"--part",
		"--progress",
		"--no-quiet",
		"--socket-timeout", strconv.Itoa(req.SocketTimeout),
		"--retries", "3",
		"--fragment-retries", "3",
		"--retry-sleep", "http:3",
		"--retry-sleep", "fragment:3",
	}
	if attempt > 1 || (req.ResumeDownloads && req.ResumePolicy != "restart") {
		args = append(args, "--continue")
	} else {
		args = append(args, "--no-continue")
	}

	ac := accessConfig{
		URL:                req.URL,
		ProxyEnabled:       req.ProxyEnabled,
		Proxy:              req.Proxy,
		ProxyAuthEnabled:   req.ProxyAuthEnabled,
		ProxyUsername:      req.ProxyUsername,
		ProxyPassword:      req.ProxyPassword,
		CookiesEnabled:     req.CookiesEnabled,
		CookiesFile:        req.CookiesFile,
		ImpersonateEnabled: req.ImpersonateEnabled,
		ImpersonateTarget:  req.ImpersonateTarget,
		DenoEnabled:        req.DenoEnabled,
	}
	args = appendAccessArgs(args, ac)
	args = appendDownloadModeArgs(args, req)
	args = append(args, "--print", "before_dl:__YTM_SELECTION__[%(format_id)j,%(requested_formats.:.format_id)j]")
	args = appendSectionArgs(args, req)

	if req.ConflictPolicy == "overwrite" && attempt == 1 {
		args = append(args, "--force-overwrites")
	}
	if strings.TrimSpace(req.HTTPChunkSize) != "" {
		args = append(args, "--http-chunk-size", strings.TrimSpace(req.HTTPChunkSize))
	}

	args = append(args, "-o", outputTemplate)
	args = append(args, "--progress-template", "download:__YTM_PROGRESS__%(progress.downloaded_bytes)s|%(progress.total_bytes)s|%(progress.total_bytes_estimate)s|%(progress.speed)s|%(progress.eta)s|%(info.format_id)s")
	args = append(args, "--print", "after_move:__YTM_RESULT__%(filepath)j")
	args = append(args, extra...)
	if resolvedFormat != "" && !(req.DownloadMode == "manual" && resolvedFormat == strings.TrimSpace(req.SelectedFormat)) {
		args = append(args, "-f", resolvedFormat)
	}
	args = append(args, strings.TrimSpace(req.URL))
	return args, nil
}

func SuggestNonConflictingFilename(targetPath string) (string, error) {
	if !paths.FileExists(targetPath) {
		return targetPath, nil
	}
	dir := filepath.Dir(targetPath)
	ext := filepath.Ext(targetPath)
	stem := strings.TrimSuffix(filepath.Base(targetPath), ext)
	for i := 1; i < 1000; i++ {
		candidate := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if !paths.FileExists(candidate) {
			return candidate, nil
		}
	}
	return "", errors.New("Не удалось подобрать свободное имя файла")
}

func TemplateNameFromPath(targetPath string) string {
	ext := filepath.Ext(targetPath)
	return strings.TrimSuffix(filepath.Base(targetPath), ext)
}

// DecodePrintedPath decodes a yt-dlp --print path value produced by %(filepath)j
// or %(filename)j (JSON string with \uXXXX escapes), falling back to a plain string.
func DecodePrintedPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "NA" || trimmed == "null" {
		return ""
	}
	if strings.HasPrefix(trimmed, `"`) {
		var decoded string
		if err := json.Unmarshal([]byte(trimmed), &decoded); err == nil {
			decoded = strings.TrimSpace(decoded)
			if decoded == "NA" {
				return ""
			}
			return decoded
		}
	}
	return trimmed
}

func positiveNumber(val any) *float64 {
	if val == nil {
		return nil
	}
	switch v := val.(type) {
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			n := v
			return &n
		}
	case json.Number:
		if f, err := v.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 {
			return &f
		}
	}
	return nil
}

func stringifyField(val any) string {
	if val == nil {
		return ""
	}
	switch v := val.(type) {
	case string:
		return v
	case float64:
		if v == math.Trunc(v) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		if v {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprintf("%v", v)
	}
}

func codecState(item map[string]any, key string) string {
	val, exists := item[key]
	if !exists {
		return "missing"
	}
	if val == nil {
		return "null"
	}
	str, ok := val.(string)
	if !ok {
		return "unknown"
	}
	s := strings.ToLower(strings.TrimSpace(str))
	if s == "" {
		return "empty"
	}
	if s == "none" {
		return "absent"
	}
	if s != "unknown" && s != "?" && s != "n/a" && s != "na" {
		return "known"
	}
	return "unknown"
}

func classifyStream(item map[string]any) (string, string) {
	videoSet := map[bool]bool{}
	audioSet := map[bool]bool{}

	if st := codecState(item, "vcodec"); st == "known" || st == "absent" {
		videoSet[st == "known"] = true
	}
	if st := codecState(item, "video_ext"); st == "known" || st == "absent" {
		videoSet[st == "known"] = true
	}
	if st := codecState(item, "acodec"); st == "known" || st == "absent" {
		audioSet[st == "known"] = true
	}
	if st := codecState(item, "audio_ext"); st == "known" || st == "absent" {
		audioSet[st == "known"] = true
	}

	res := strings.ToLower(strings.TrimSpace(stringifyField(item["resolution"])))
	if res == "audio only" || res == "video only" {
		videoSet[res == "video only"] = true
		audioSet[res == "audio only"] = true
	}
	if positiveNumber(item["width"]) != nil || positiveNumber(item["height"]) != nil {
		videoSet[true] = true
	}

	if len(videoSet) > 1 || len(audioSet) > 1 {
		return "unknown", "conflicting_stream_evidence"
	}
	vTrue, vFalse := videoSet[true], videoSet[false]
	aTrue, aFalse := audioSet[true], audioSet[false]

	if vTrue && !vFalse && aTrue && !aFalse {
		return "muxed", "video_and_audio_present"
	}
	if vTrue && !vFalse && aFalse && !aTrue {
		return "video", "video_present_audio_absent"
	}
	if vFalse && !vTrue && aTrue && !aFalse {
		return "audio", "audio_present_video_absent"
	}
	return "unknown", "insufficient_stream_evidence"
}

func formatBitrate(item map[string]any, kind string) *float64 {
	tbr := positiveNumber(item["tbr"])
	vbr := positiveNumber(item["vbr"])
	abr := positiveNumber(item["abr"])
	switch kind {
	case "audio":
		if abr != nil {
			return abr
		}
		return tbr
	case "video":
		if vbr != nil {
			return vbr
		}
		return tbr
	case "muxed":
		if tbr != nil {
			return tbr
		}
		if vbr != nil && abr != nil {
			sum := *vbr + *abr
			if sum > 0 {
				return &sum
			}
		}
	}
	return nil
}

func formatSize(item map[string]any, duration *float64, bitrate *float64) (*int64, string) {
	if exact := positiveNumber(item["filesize"]); exact != nil && int64(*exact) > 0 {
		sz := int64(*exact)
		return &sz, "exact"
	}
	if approx := positiveNumber(item["filesize_approx"]); approx != nil && int64(*approx) > 0 {
		sz := int64(*approx)
		return &sz, "extractor_estimate"
	}
	if duration != nil && bitrate != nil {
		est := (*duration) * (*bitrate) * 1000.0 / 8.0
		if est > 0 && !math.IsInf(est, 0) && !math.IsNaN(est) && int64(est) > 0 {
			sz := int64(est)
			return &sz, "bitrate_estimate"
		}
	}
	return nil, "unknown"
}

func ParseFormatsMetadata(rawOutput string) ([]models.FormatItem, map[string]any, error) {
	var metadata map[string]any
	if err := json.Unmarshal([]byte(rawOutput), &metadata); err != nil {
		return nil, nil, fmt.Errorf("yt-dlp вернул некорректные JSON-метаданные: %v", err)
	}
	rawFormats, ok := metadata["formats"].([]any)
	if !ok {
		return nil, nil, errors.New("yt-dlp вернул метаданные без массива formats")
	}

	result := make([]models.FormatItem, 0, len(rawFormats))
	metaDuration := positiveNumber(metadata["duration"])

	for idx, rawItem := range rawFormats {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("Некорректный элемент formats[%d]", idx)
		}
		fidRaw, exists := item["format_id"]
		if !exists || fidRaw == nil {
			return nil, nil, fmt.Errorf("В formats[%d] отсутствует format_id", idx)
		}
		if _, isBool := fidRaw.(bool); isBool {
			return nil, nil, fmt.Errorf("В formats[%d] отсутствует format_id", idx)
		}
		formatID := strings.TrimSpace(stringifyField(fidRaw))
		if formatID == "" {
			return nil, nil, fmt.Errorf("В formats[%d] отсутствует format_id", idx)
		}

		kind, reason := classifyStream(item)
		dur := positiveNumber(item["duration"])
		if dur == nil {
			dur = metaDuration
		}
		br := formatBitrate(item, kind)
		sizeBytes, sizeSource := formatSize(item, dur, br)

		audioName := stringifyField(item["format"])
		if audioName == "" {
			audioName = stringifyField(item["format_note"])
		}

		result = append(result, models.FormatItem{
			FormatID:     formatID,
			Extension:    stringifyField(item["ext"]),
			Resolution:   stringifyField(item["resolution"]),
			FPS:          stringifyField(item["fps"]),
			Video:        stringifyField(item["vcodec"]),
			Audio:        stringifyField(item["acodec"]),
			SizeBytes:    sizeBytes,
			SizeSource:   sizeSource,
			Duration:     dur,
			Bitrate:      br,
			Note:         stringifyField(item["format_note"]),
			AudioName:    audioName,
			Protocol:     stringifyField(item["protocol"]),
			Language:     stringifyField(item["language"]),
			DynamicRange: stringifyField(item["dynamic_range"]),
			Kind:         kind,
			KindReason:   reason,
			CodecStates: map[string]string{
				"vcodec": codecState(item, "vcodec"),
				"acodec": codecState(item, "acodec"),
			},
			Approximate: sizeSource != "exact" && sizeSource != "unknown",
		})
	}

	diagnostic := map[string]any{
		"format_count": len(result),
	}
	for _, key := range []string{"id", "title", "extractor", "webpage_url_domain"} {
		if val, ok := metadata[key]; ok && val != nil {
			diagnostic[key] = val
		}
	}
	if metaDuration != nil {
		diagnostic["duration"] = *metaDuration
	}

	return result, diagnostic, nil
}

func QualityKey(req models.DownloadRequest) string {
	fmtKey := req.DownloadMode
	if req.DownloadMode == "manual" {
		fmtKey = strings.TrimSpace(req.SelectedFormat)
	} else if req.DownloadMode == "audio" {
		fmtKey += ":" + req.AudioFormat
	}
	section := ""
	if req.SectionEnabled {
		section = fmt.Sprintf(":%s-%s", req.SectionStart, req.SectionEnd)
	}
	return fmtKey + section
}

func ExplicitFormat(value string) bool {
	trimmed := strings.TrimSpace(value)
	if !explicitFormatRe.MatchString(trimmed) {
		return false
	}
	parts := strings.Split(trimmed, "+")
	for _, p := range parts {
		lower := strings.ToLower(p)
		if formatExtensions[lower] || autoFormatRe.MatchString(p) {
			return false
		}
	}
	return true
}

func CompatibleRequests(oldReq, newReq models.DownloadRequest) bool {
	if oldReq.DownloadMode != "manual" || newReq.DownloadMode != "manual" {
		return false
	}
	if !ExplicitFormat(oldReq.SelectedFormat) || !ExplicitFormat(newReq.SelectedFormat) {
		return false
	}
	if strings.TrimSpace(oldReq.ExtraArgs) != "" || strings.TrimSpace(newReq.ExtraArgs) != "" {
		return false
	}
	return oldReq.URL == newReq.URL &&
		oldReq.SelectedFormat == newReq.SelectedFormat &&
		oldReq.AudioFormat == newReq.AudioFormat &&
		oldReq.FormatMode == newReq.FormatMode &&
		oldReq.ProxyEnabled == newReq.ProxyEnabled &&
		oldReq.Proxy == newReq.Proxy &&
		oldReq.ProxyAuthEnabled == newReq.ProxyAuthEnabled &&
		oldReq.ProxyUsername == newReq.ProxyUsername &&
		oldReq.ProxyPassword == newReq.ProxyPassword &&
		oldReq.CookiesEnabled == newReq.CookiesEnabled &&
		oldReq.CookiesFile == newReq.CookiesFile &&
		oldReq.SectionEnabled == newReq.SectionEnabled &&
		oldReq.SectionKeyframeFix == newReq.SectionKeyframeFix &&
		oldReq.SectionStart == newReq.SectionStart &&
		oldReq.SectionEnd == newReq.SectionEnd &&
		oldReq.ImpersonateEnabled == newReq.ImpersonateEnabled &&
		oldReq.ImpersonateTarget == newReq.ImpersonateTarget &&
		oldReq.DenoEnabled == newReq.DenoEnabled
}
