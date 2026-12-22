package models

import "strings"

const (
	DefaultMaxConcurrent = 5
	MaxAllowedConcurrent = 50
)

type AppConfig struct {
	SchemaVersion      int    `json:"schema_version"`
	Language           string `json:"language"`
	Theme              string `json:"theme,omitempty"`
	LastURL            string `json:"last_url"`
	DownloadDir        string `json:"download_dir"`
	FilenameTemplate   string `json:"filename_template"`
	ProxyEnabled       bool   `json:"proxy_enabled"`
	Proxy              string `json:"proxy"`
	ProxyAuthEnabled   bool   `json:"proxy_auth_enabled"`
	ProxyUsername      string `json:"proxy_username"`
	ProxyPassword      string `json:"proxy_password"`
	CookiesEnabled     bool   `json:"cookies_enabled"`
	CookiesFile        string `json:"cookies_file"`
	SectionEnabled     bool   `json:"section_enabled"`
	SectionKeyframeFix bool   `json:"section_keyframe_fix"`
	SectionStart       string `json:"section_start"`
	SectionEnd         string `json:"section_end"`
	SectionTimeUnit    string `json:"section_time_unit"`
	SectionShowMillis  bool   `json:"section_show_millis"`
	ImpersonateEnabled bool   `json:"impersonate_enabled"`
	ImpersonateTarget  string `json:"impersonate_target"`
	DenoEnabled        bool   `json:"deno_enabled"`
	DownloadMode       string `json:"download_mode"`
	AudioFormat        string `json:"audio_format"`
	FormatMode         string `json:"format_mode"`
	SelectedFormat     string `json:"selected_format"`
	ExtraArgs          string `json:"extra_args"`
	ResumeDownloads    bool   `json:"resume_downloads"`
	AutoRetry          bool   `json:"auto_retry"`
	MaxRestarts        int    `json:"max_restarts"`
	SocketTimeout      int    `json:"socket_timeout"`
	HTTPChunkSize      string `json:"http_chunk_size"`
	MaxConcurrent      int    `json:"max_concurrent"`
	YtDlpPath          string `json:"yt_dlp_path,omitempty"`
	FfmpegPath         string `json:"ffmpeg_path,omitempty"`
	FfprobePath        string `json:"ffprobe_path,omitempty"`
	DenoPath           string `json:"deno_path,omitempty"`
}

func DefaultConfig() AppConfig {
	return AppConfig{
		SchemaVersion:      2,
		Language:           "ru",
		Theme:              "light",
		DownloadDir:        "Downloads",
		SectionKeyframeFix: true,
		SectionStart:       "00:00:00",
		SectionEnd:         "00:00:00",
		SectionTimeUnit:    "minutes",
		SectionShowMillis:  false,
		DownloadMode:       "video",
		AudioFormat:        "m4a",
		FormatMode:         "auto",
		ResumeDownloads:    true,
		AutoRetry:          true,
		MaxRestarts:        5,
		SocketTimeout:      30,
		MaxConcurrent:      DefaultMaxConcurrent,
	}
}

func hasNonZeroHours(value string) bool {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) != 3 {
		return false
	}
	h := strings.TrimLeft(parts[0], "0")
	return h != ""
}

func (c *AppConfig) Normalize() {
	if c.SchemaVersion == 0 {
		c.SchemaVersion = 2
	}
	c.Language = strings.TrimSpace(strings.ToLower(c.Language))
	if c.Language == "" {
		c.Language = "ru"
	}
	c.Theme = strings.TrimSpace(strings.ToLower(c.Theme))
	if c.Theme != "dark" {
		c.Theme = "light"
	}
	if c.DownloadDir == "" {
		c.DownloadDir = "Downloads"
	}
	if c.SectionStart == "" {
		c.SectionStart = "00:00:00"
	}
	if c.SectionEnd == "" {
		c.SectionEnd = "00:00:00"
	}
	switch c.SectionTimeUnit {
	case "hours", "minutes", "seconds":
	default:
		if hasNonZeroHours(c.SectionStart) || hasNonZeroHours(c.SectionEnd) {
			c.SectionTimeUnit = "hours"
		} else {
			c.SectionTimeUnit = "minutes"
		}
	}
	switch c.DownloadMode {
	case "video", "video_only", "audio", "manual":
	default:
		c.DownloadMode = "video"
	}
	switch c.AudioFormat {
	case "m4a", "mp3", "opus", "wav":
	default:
		c.AudioFormat = "m4a"
	}
	if c.FormatMode != "manual" && c.FormatMode != "auto" {
		if c.DownloadMode == "manual" {
			c.FormatMode = "manual"
		} else {
			c.FormatMode = "auto"
		}
	}
	if c.MaxRestarts < 0 {
		c.MaxRestarts = 0
	} else if c.MaxRestarts > 10 {
		c.MaxRestarts = 10
	}
	if c.SocketTimeout < 1 {
		c.SocketTimeout = 30
	} else if c.SocketTimeout > 600 {
		c.SocketTimeout = 600
	}
	if c.MaxConcurrent < 1 {
		c.MaxConcurrent = DefaultMaxConcurrent
	} else if c.MaxConcurrent > MaxAllowedConcurrent {
		c.MaxConcurrent = MaxAllowedConcurrent
	}
}

type FormatRequest struct {
	URL                string `json:"url"`
	ProxyEnabled       bool   `json:"proxy_enabled"`
	Proxy              string `json:"proxy"`
	ProxyAuthEnabled   bool   `json:"proxy_auth_enabled"`
	ProxyUsername      string `json:"proxy_username"`
	ProxyPassword      string `json:"proxy_password"`
	CookiesEnabled     bool   `json:"cookies_enabled"`
	CookiesFile        string `json:"cookies_file"`
	ImpersonateEnabled bool   `json:"impersonate_enabled"`
	ImpersonateTarget  string `json:"impersonate_target"`
	DenoEnabled        bool   `json:"deno_enabled"`
	ExtraArgs          string `json:"extra_args"`
}

type DownloadRequest struct {
	AppConfig
	URL            string `json:"url"`
	ConflictPolicy string `json:"conflict_policy"`
	ResumePolicy   string `json:"resume_policy"`
}

func (r *DownloadRequest) Normalize() {
	r.AppConfig.Normalize()
	if r.ConflictPolicy == "" {
		r.ConflictPolicy = "ask"
	}
	if r.ResumePolicy == "" {
		r.ResumePolicy = "ask"
	}
}

type FormatItem struct {
	FormatID     string            `json:"format_id"`
	Extension    string            `json:"extension"`
	Resolution   string            `json:"resolution"`
	FPS          string            `json:"fps"`
	Video        string            `json:"video"`
	Audio        string            `json:"audio"`
	Size         string            `json:"size"`
	SizeBytes    *int64            `json:"size_bytes"`
	Note         string            `json:"note"`
	AudioName    string            `json:"audio_name"`
	Protocol     string            `json:"protocol"`
	Language     string            `json:"language"`
	DynamicRange string            `json:"dynamic_range"`
	Kind         string            `json:"kind"`
	Approximate  bool              `json:"approximate"`
	SizeSource   string            `json:"size_source"`
	Duration     *float64          `json:"duration"`
	Bitrate      *float64          `json:"bitrate"`
	KindReason   string            `json:"kind_reason"`
	CodecStates  map[string]string `json:"codec_states"`
}

type AttemptRecord struct {
	Number     int    `json:"number"`
	AttemptID  string `json:"attempt_id"`
	ReturnCode int    `json:"return_code"`
	Reason     string `json:"reason"`
}

type HistoryEntry struct {
	ID               string          `json:"id"`
	Datetime         string          `json:"datetime"`
	URL              string          `json:"url"`
	Title            string          `json:"title"`
	DownloadDir      string          `json:"download_dir"`
	OutputFile       string          `json:"output_file"`
	Mode             string          `json:"mode"`
	Format           string          `json:"format"`
	ResolvedFormat   string          `json:"resolved_format,omitempty"`
	Status           string          `json:"status"`
	Error            string          `json:"error"`
	FilenameTemplate string          `json:"filename_template"`
	QualityKey       string          `json:"quality_key"`
	SchemaVersion    int             `json:"schema_version"`
	JobID            string          `json:"job_id"`
	CompletedAt      string          `json:"completed_at"`
	Size             int64           `json:"size"`
	Reason           string          `json:"reason"`
	Attempts         []AttemptRecord `json:"attempts"`
	RequestSnapshot  map[string]any  `json:"request_snapshot"`
	Incomplete       bool            `json:"incomplete"`
}

type AvailableResultItem struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	File         string `json:"file"`
	FileName     string `json:"file_name"`
	Folder       string `json:"folder"`
	Size         int64  `json:"size"`
	Datetime     string `json:"datetime"`
	Mode         string `json:"mode"`
	Format       string `json:"format"`
	URL          string `json:"url"`
	PreviewType  string `json:"preview_type"`
	PreviewURL   string `json:"preview_url"`
	ThumbnailURL string `json:"thumbnail_url"`
	IsVideo      bool   `json:"is_video"`
	IsAudio      bool   `json:"is_audio"`
}

type AvailableResultsResponse struct {
	Items []AvailableResultItem `json:"items"`
}

type LocaleInfo struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	NativeName string `json:"native_name"`
}

type AccessSummary struct {
	Proxy   bool `json:"proxy"`
	Cookies bool `json:"cookies"`
	Section bool `json:"section"`
}

type PublicJob struct {
	ID              string          `json:"id"`
	Status          string          `json:"status"`
	Attempt         int             `json:"attempt"`
	MaxRestarts     int             `json:"max_restarts"`
	ReturnCode      *int            `json:"return_code"`
	Reason          string          `json:"reason"`
	NextRetryAt     string          `json:"next_retry_at"`
	Progress        *float64        `json:"progress"`
	DownloadedBytes *int64          `json:"downloaded_bytes"`
	TotalBytes      *int64          `json:"total_bytes"`
	Speed           *float64        `json:"speed"`
	ETA             *float64        `json:"eta"`
	Stream          string          `json:"stream"`
	Stage           string          `json:"stage"`
	Result          map[string]any  `json:"result"`
	Running         bool            `json:"running"`
	WorkerActive    bool            `json:"worker_active"`
	URL             string          `json:"url"`
	Filename        string          `json:"filename"`
	StartedAt       string          `json:"started_at"`
	CompletedAt     string          `json:"completed_at"`
	Attempts        []AttemptRecord `json:"attempts"`
	Command         string          `json:"command"`
	Argv            []string        `json:"argv"`
	LastMessageAt   string          `json:"last_message_at"`
	AccessSummary   AccessSummary   `json:"access_summary"`
}

type StoredJob struct {
	PublicJob
	Request        DownloadRequest `json:"request"`
	OutputTemplate string          `json:"output_template"`
	Manifest       []string        `json:"manifest"`
	ResolvedFormat string          `json:"resolved_format"`
}

type JobsSnapshot struct {
	Revision     int64       `json:"revision"`
	Jobs         []PublicJob `json:"jobs"`
	RunningCount int         `json:"running_count"`
}

type ConflictDetail struct {
	Code              string   `json:"code"`
	OwnerJobID        string   `json:"owner_job_id"`
	Actions           []string `json:"actions"`
	Message           string   `json:"message"`
	Path              string   `json:"path,omitempty"`
	SuggestedTemplate string   `json:"suggested_template,omitempty"`
}

type ConfigResponse struct {
	Config  AppConfig `json:"config"`
	Notices []string  `json:"notices"`
}

type ImpersonateTargetsResponse struct {
	Targets  []string `json:"targets"`
	Fallback bool     `json:"fallback"`
}

type FormatResponse struct {
	Success    bool           `json:"success"`
	Formats    []FormatItem   `json:"formats"`
	Diagnostic map[string]any `json:"diagnostic"`
	Command    string         `json:"command"`
	Stderr     string         `json:"stderr"`
	Error      string         `json:"error"`
}

type StartDownloadResponse struct {
	Success           bool            `json:"success"`
	JobID             string          `json:"job_id,omitempty"`
	Conflict          bool            `json:"conflict"`
	JobConflict       *ConflictDetail `json:"job_conflict,omitempty"`
	Path              string          `json:"path,omitempty"`
	SuggestedPath     string          `json:"suggested_path,omitempty"`
	SuggestedTemplate string          `json:"suggested_template,omitempty"`
	RawOutput         string          `json:"raw_output,omitempty"`
	Command           string          `json:"command,omitempty"`
}

type ActionResponse struct {
	Success     bool            `json:"success"`
	Message     string          `json:"message,omitempty"`
	JobConflict *ConflictDetail `json:"job_conflict,omitempty"`
}

type LogTailResponse struct {
	JobID         string   `json:"job_id"`
	Lines         []string `json:"lines"`
	NextOffset    int      `json:"next_offset"`
	Total         int      `json:"total"`
	LastMessageAt string   `json:"last_message_at"`
}

type HistoryResponse struct {
	History []HistoryEntry `json:"history"`
}

type ToolResponse struct {
	Success    bool   `json:"success"`
	Output     string `json:"output"`
	ReturnCode int    `json:"return_code"`
}

type AppUpdateResponse struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version"`
	UpdateAvailable bool   `json:"update_available"`
	NoReleases      bool   `json:"no_releases"`
	ReleaseURL      string `json:"release_url"`
	RepositoryURL   string `json:"repository_url"`
	PublishedAt     string `json:"published_at"`
	AssetName       string `json:"asset_name,omitempty"`
	AssetURL        string `json:"asset_url,omitempty"`
	AssetSize       int64  `json:"asset_size,omitempty"`
	ChecksumURL     string `json:"checksum_url,omitempty"`
	CanSelfUpdate   bool   `json:"can_self_update"`
	Error           string `json:"error"`
}

type MediaProbeResponse struct {
	Duration float64 `json:"duration"`
	Size     int64   `json:"size"`
	Width    int     `json:"width"`
	Height   int     `json:"height"`
	HasVideo bool    `json:"has_video"`
}

type TrimVideoRequest struct {
	FilePath     string  `json:"file_path"`
	StartSeconds float64 `json:"start_seconds"`
	EndSeconds   float64 `json:"end_seconds"`
	Mode         string  `json:"mode,omitempty"`
}

type TrimVideoResponse struct {
	Success        bool    `json:"success"`
	File           string  `json:"file"`
	Size           int64   `json:"size"`
	Duration       float64 `json:"duration"`
	EffectiveStart float64 `json:"effective_start"`
	EffectiveEnd   float64 `json:"effective_end"`
	Operation      string  `json:"operation,omitempty"`
	PreviewURL     string  `json:"preview_url"`
	ThumbnailURL   string  `json:"thumbnail_url"`
}
