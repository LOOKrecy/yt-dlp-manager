package ytdlp

import (
	"reflect"
	"strings"
	"testing"

	"yt-dlp-manager/internal/paths"
)

func TestSplitExtraArgs(t *testing.T) {
	args, err := SplitExtraArgs(`--write-thumbnail --no-playlist --postprocessor-args "ffmpeg:-movflags +faststart"`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"--write-thumbnail", "--no-playlist", "--postprocessor-args", "ffmpeg:-movflags +faststart"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("got %#v, want %#v", args, want)
	}

	for _, bad := range []string{"-o custom.mp4", "--output=test", "--exec cmd", "--yes-playlist", "--no-part"} {
		if _, err := SplitExtraArgs(bad); err == nil {
			t.Errorf("expected forbidden flag error for %q", bad)
		}
	}
}

func TestRedactArgsAndDiagnostics(t *testing.T) {
	in := []string{"yt-dlp.exe", "--proxy", "socks5://user:pass@127.0.0.1:1080", "--cookies=C:\\secret.txt", "https://example.com/watch?v=123&token=abc"}
	got := RedactArgs(in)
	if got[2] != "***" {
		t.Errorf("proxy not redacted: %v", got)
	}
	if got[3] != "--cookies=***" {
		t.Errorf("cookies not redacted: %v", got)
	}
	if got[4] != "https://example.com/watch?…" {
		t.Errorf("url query not redacted: %s", got[4])
	}

	diag := RedactDiagnosticText("Authorization: Bearer secret123 socks5://alice:s3cr3t@127.0.0.1:1080 https://cdn.example/video.mp4?sig=xyz")
	if strings.Contains(diag, "secret123") || strings.Contains(diag, "s3cr3t") || strings.Contains(diag, "sig=xyz") {
		t.Errorf("diagnostic text leaked secrets: %s", diag)
	}
}

func TestBuildProxyURLAndTimeParsing(t *testing.T) {
	gotPlain, err := BuildProxyURL("127.0.0.1:2080", false, "", "")
	if err != nil || gotPlain != "127.0.0.1:2080" {
		t.Fatalf("plain proxy mismatch: %q err=%v", gotPlain, err)
	}

	gotAuth, err := BuildProxyURL("socks5://127.0.0.1:1080", true, "user", "p@ss:1")
	if err != nil || gotAuth != "socks5://user:p%40ss%3A1@127.0.0.1:1080" {
		t.Fatalf("auth proxy mismatch: %q err=%v", gotAuth, err)
	}

	gotNoScheme, err := BuildProxyURL("127.0.0.1:8080", true, "bob", "secret")
	if err != nil || gotNoScheme != "http://bob:secret@127.0.0.1:8080" {
		t.Fatalf("auth proxy without scheme mismatch: %q err=%v", gotNoScheme, err)
	}

	if _, err := BuildProxyURL("socks5://127.0.0.1:1080", true, "", "secret"); err == nil {
		t.Fatalf("expected error when proxy auth enabled without username")
	}

	cases := map[string]float64{
		"00:05:30":     330.0,
		"05:30":        330.0,
		"45":           45.0,
		"01:02:03.250": 3723.25,
		"00:10.5":      10.5,
	}
	for input, want := range cases {
		sec, err := ParseTimeSeconds(input)
		if err != nil || sec != want {
			t.Errorf("ParseTimeSeconds(%q) = %v, %v; want %v", input, sec, err, want)
		}
	}
	for _, bad := range []string{"", "00:60:00", "00:00:60", "00:00:01.1234", "abc"} {
		if _, err := ParseTimeSeconds(bad); err == nil {
			t.Errorf("expected error for invalid time %q", bad)
		}
	}
}

func TestParseFormatsMetadata(t *testing.T) {
	raw := `{
		"id": "abc",
		"title": "Sample",
		"extractor": "youtube",
		"duration": 100,
		"formats": [
			{"format_id": "140", "ext": "m4a", "vcodec": "none", "acodec": "mp4a.40.2", "filesize": 1600000},
			{"format_id": "137", "ext": "mp4", "vcodec": "avc1.640028", "acodec": "none", "width": 1920, "height": 1080, "vbr": 2000},
			{"format_id": "18", "ext": "mp4", "vcodec": "avc1.42001E", "acodec": "mp4a.40.2", "width": 640, "height": 360, "filesize_approx": 5000000}
		]
	}`
	formats, diag, err := ParseFormatsMetadata(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(formats) != 3 {
		t.Fatalf("expected 3 formats, got %d", len(formats))
	}
	if formats[0].Kind != "audio" || formats[0].SizeSource != "exact" || *formats[0].SizeBytes != 1600000 {
		t.Errorf("unexpected audio format: %+v", formats[0])
	}
	if formats[1].Kind != "video" || formats[1].SizeSource != "bitrate_estimate" || *formats[1].SizeBytes != 25000000 {
		t.Errorf("unexpected video format: %+v", formats[1])
	}
	if formats[2].Kind != "muxed" || !formats[2].Approximate {
		t.Errorf("unexpected muxed format: %+v", formats[2])
	}
	if diag["format_count"] != 3 {
		t.Errorf("unexpected diagnostic: %+v", diag)
	}
}

func TestKeyframeAndRecovery(t *testing.T) {
	probeJSON := `{"frames":[
		{"pict_type":"P","pkt_size":"120","best_effort_timestamp_time":"0.000000"},
		{"pict_type":"I","pkt_size":"45000","best_effort_timestamp_time":"1.250000"}
	]}`
	ts, size, err := FindFirstDecodedKeyframe(probeJSON)
	if err != nil || ts == nil || *ts != 1.25 || size != 45000 {
		t.Fatalf("unexpected keyframe result: ts=%v size=%d err=%v", ts, size, err)
	}
	if !NeedsKeyframeTrim(ts) {
		t.Errorf("expected NeedsKeyframeTrim=true for 1.25s")
	}

	pktJSON := `{"packets":[
		{"pts_time":"96.042","flags":"K__"},
		{"pts_time":"100.000","flags":"___"},
		{"pts_time":"102.042","flags":"K__"},
		{"pts_time":"108.042","flags":"K__"}
	]}`
	snapped, ok, err := FindNearestKeyframe(pktJSON, 100.5, 115.0)
	if err != nil || !ok || snapped != 102.042 {
		t.Fatalf("FindNearestKeyframe = (%v, %v, %v); want (102.042, true, nil)", snapped, ok, err)
	}
	snappedBeforeEnd, ok2, err2 := FindNearestKeyframe(pktJSON, 107.5, 108.0)
	if err2 != nil || !ok2 || snappedBeforeEnd != 102.042 {
		t.Fatalf("FindNearestKeyframe before end = (%v, %v, %v); want (102.042, true, nil)", snappedBeforeEnd, ok2, err2)
	}

	f429 := ClassifyFailure("downloading", 1, []string{"ERROR: HTTP Error 429: Too Many Requests", "Retry-After: 95"}, false)
	if f429.Code != "http_429" || f429.RetryAfter != 95 {
		t.Errorf("unexpected 429 classification: %+v", f429)
	}

	f403 := ClassifyFailure("downloading", 1, []string{"HTTP Error 403: Forbidden"}, false)
	if f403.Code != "cdn_expired" || f403.Action != "refresh_once" {
		t.Errorf("unexpected 403 classification: %+v", f403)
	}

	// ExplicitFormat must accept Unicode format IDs (e.g. VK Video Russian track names) and reject selectors
	for _, valid := range []string{"137+140", "dash_sep-6+hls_fmp4-12_2-Оригинал__18__", "hls_fmp4-12_2-Русский.1"} {
		if !ExplicitFormat(valid) {
			t.Errorf("ExplicitFormat(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"bestvideo+bestaudio", "bestvideo+bestaudio/best", "mp4", "best", "137[height<=1080]"} {
		if ExplicitFormat(invalid) {
			t.Errorf("ExplicitFormat(%q) = true, want false", invalid)
		}
	}
}

func TestSanitizeFilename(t *testing.T) {
	got, err := paths.SanitizeFilenameTemplate(`CON: my*video?.mp4`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "CON_ my_video_.mp4" {
		t.Errorf("unexpected sanitized name: %q", got)
	}
	gotReserved, err := paths.SanitizeFilenameTemplate("NUL")
	if err != nil || gotReserved != "_NUL" {
		t.Errorf("expected _NUL, got %q (err=%v)", gotReserved, err)
	}
}

func TestNonASCIIPathsAndFields(t *testing.T) {
	rawJSON := `"D:\\\u0417\u0430\u0433\u0440\u0443\u0437\u043a\u0438\\\u041c\u043e\u0451 \u0432\u0438\u0434\u0435\u043e 100%.mp4"`
	want := `D:\Загрузки\Моё видео 100%.mp4`
	if got := DecodePrintedPath(rawJSON); got != want {
		t.Fatalf("DecodePrintedPath(JSON) = %q, want %q", got, want)
	}
	if got := DecodePrintedPath(want); got != want {
		t.Fatalf("DecodePrintedPath(plain) = %q, want %q", got, want)
	}
	if got := DecodePrintedPath("NA"); got != "" {
		t.Fatalf("DecodePrintedPath(NA) = %q, want empty", got)
	}
	if got := DecodePrintedPath("null"); got != "" {
		t.Fatalf("DecodePrintedPath(null) = %q, want empty", got)
	}

	tmpl, err := paths.BuildOutputTemplate(`D:\Видео`, `Русское имя 100%`)
	if err != nil {
		t.Fatalf("BuildOutputTemplate error: %v", err)
	}
	if !strings.HasSuffix(tmpl, `Русское имя 100%%.%(ext)s`) {
		t.Fatalf("unexpected template: %q", tmpl)
	}

	extra, err := SplitExtraArgs(`--parse-metadata "title:%(title)s" --add-header "X-Test: Привет"`)
	if err != nil || len(extra) != 4 || extra[3] != "X-Test: Привет" {
		t.Fatalf("unexpected non-ASCII SplitExtraArgs: %#v err=%v", extra, err)
	}

	proxyURL, err := BuildProxyURL("socks5://127.0.0.1:1080", true, "пользователь", "пароль")
	if err != nil || !strings.Contains(proxyURL, "@127.0.0.1:1080") {
		t.Fatalf("unexpected non-ASCII BuildProxyURL: %q err=%v", proxyURL, err)
	}
}
