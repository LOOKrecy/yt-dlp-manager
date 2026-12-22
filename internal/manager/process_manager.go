package manager

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"yt-dlp-manager/internal/models"
	"yt-dlp-manager/internal/paths"
	"yt-dlp-manager/internal/procutil"
	"yt-dlp-manager/internal/store"
	"yt-dlp-manager/internal/ytdlp"
)

var activeStatuses = map[string]bool{
	"queued":         true,
	"preparing":      true,
	"downloading":    true,
	"retry_wait":     true,
	"postprocessing": true,
}

var streamPartRe = regexp.MustCompile(`(?i)^f[^.]+\.`)

const (
	diagnosticTailLimit = 120
	speedWindowDuration = 4 * time.Second
	speedStallThreshold = 3 * time.Second
	speedTickInterval   = 1 * time.Second
)

type streamProgressState struct {
	downloaded int64
	total      int64
	hasTotal   bool
	pct        float64
	hasPct     bool
}

type speedSample struct {
	at    time.Time
	bytes int64
}

type ConflictError struct {
	Detail models.ConflictDetail
}

func (e *ConflictError) Error() string {
	return e.Detail.Message
}

type jobLease struct {
	jobID string
	runID string
}

type DownloadJob struct {
	id              string
	request         models.DownloadRequest
	outputTemplate  string
	status          string
	cmd             *exec.Cmd
	attempt         int
	attemptID       string
	runID           string
	workerActive    bool
	resuming        bool
	resolvedFormat  string
	returnCode      *int
	reason          string
	nextRetryAt     string
	progress        *float64
	downloadedBytes *int64
	totalBytes      *int64
	speed           *float64
	eta             *float64
	stream          string
	stage           string
	result          map[string]any
	attempts        []models.AttemptRecord
	manifest        []string
	startedAt       string
	completedAt     string
	command         string
	argv            []string
	lastMessageAt   string
	cancelCh           chan struct{}
	cancelClosed       bool
	retryNowCh         chan struct{}
	diagnosticTail     []string
	expectedStreams    []string
	streamProgress     map[string]*streamProgressState
	speedWindow        []speedSample
	lastStream         string
	lastStreamBytes    int64
	lastByteIncreaseAt time.Time
}

func (j *DownloadJob) resetAttemptRuntimeLocked(clearProgress bool) {
	j.reason = ""
	j.returnCode = nil
	j.nextRetryAt = ""
	j.speed = nil
	j.eta = nil
	j.diagnosticTail = nil
	j.expectedStreams = nil
	j.streamProgress = make(map[string]*streamProgressState)
	j.speedWindow = nil
	j.lastStream = ""
	j.lastStreamBytes = 0
	j.lastByteIncreaseAt = time.Time{}
	if clearProgress {
		j.progress = nil
		j.downloadedBytes = nil
		j.totalBytes = nil
		j.stream = ""
	}
}

func (j *DownloadJob) appendDiag(line string) {
	if strings.HasPrefix(line, "__YTM_PROGRESS__") ||
		strings.HasPrefix(line, "__YTM_SELECTION__") ||
		strings.HasPrefix(line, "__YTM_RESULT__") {
		return
	}
	if len(j.diagnosticTail) >= diagnosticTailLimit {
		copy(j.diagnosticTail, j.diagnosticTail[1:])
		j.diagnosticTail[len(j.diagnosticTail)-1] = line
		return
	}
	j.diagnosticTail = append(j.diagnosticTail, line)
}

func (j *DownloadJob) isCancelled() bool {
	select {
	case <-j.cancelCh:
		return true
	default:
		return false
	}
}

func (j *DownloadJob) publicLocked() models.PublicJob {
	resCopy := make(map[string]any, len(j.result))
	for k, v := range j.result {
		resCopy[k] = v
	}
	attemptsCopy := make([]models.AttemptRecord, len(j.attempts))
	copy(attemptsCopy, j.attempts)
	argvCopy := make([]string, len(j.argv))
	copy(argvCopy, j.argv)

	return models.PublicJob{
		ID:              j.id,
		Status:          j.status,
		Attempt:         j.attempt,
		MaxRestarts:     j.request.MaxRestarts,
		ReturnCode:      copyIntPtr(j.returnCode),
		Reason:          j.reason,
		NextRetryAt:     j.nextRetryAt,
		Progress:        copyFloatPtr(j.progress),
		DownloadedBytes: copyInt64Ptr(j.downloadedBytes),
		TotalBytes:      copyInt64Ptr(j.totalBytes),
		Speed:           copyFloatPtr(j.speed),
		ETA:             copyFloatPtr(j.eta),
		Stream:          j.stream,
		Stage:           j.stage,
		Result:          resCopy,
		Running:         j.cmd != nil && j.cmd.Process != nil,
		WorkerActive:    j.workerActive,
		URL:             j.request.URL,
		Filename:        j.request.FilenameTemplate,
		StartedAt:       j.startedAt,
		CompletedAt:     j.completedAt,
		Attempts:        attemptsCopy,
		Command:         j.command,
		Argv:            argvCopy,
		LastMessageAt:   j.lastMessageAt,
		AccessSummary: models.AccessSummary{
			Proxy:   j.request.ProxyEnabled,
			Cookies: j.request.CookiesEnabled,
			Section: j.request.SectionEnabled,
		},
	}
}

func (j *DownloadJob) storedLocked() models.StoredJob {
	manifestCopy := make([]string, len(j.manifest))
	copy(manifestCopy, j.manifest)
	return models.StoredJob{
		PublicJob:      j.publicLocked(),
		Request:        j.request,
		OutputTemplate: j.outputTemplate,
		Manifest:       manifestCopy,
		ResolvedFormat: j.resolvedFormat,
	}
}

func copyIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

type slotLimiter struct {
	mu      sync.Mutex
	limit   int
	running int
	waiters []chan struct{}
}

func newSlotLimiter(limit int) *slotLimiter {
	if limit < 1 {
		limit = models.DefaultMaxConcurrent
	}
	return &slotLimiter{limit: limit}
}

func (l *slotLimiter) setLimit(limit int) {
	if limit < 1 {
		limit = 1
	} else if limit > models.MaxAllowedConcurrent {
		limit = models.MaxAllowedConcurrent
	}
	l.mu.Lock()
	l.limit = limit
	l.wakeLocked()
	l.mu.Unlock()
}

func (l *slotLimiter) wakeLocked() {
	for l.running < l.limit && len(l.waiters) > 0 {
		ch := l.waiters[0]
		l.waiters = l.waiters[1:]
		l.running++
		close(ch)
	}
}

func (l *slotLimiter) acquire(cancelCh <-chan struct{}) bool {
	l.mu.Lock()
	if l.running < l.limit {
		l.running++
		l.mu.Unlock()
		return true
	}
	ch := make(chan struct{})
	l.waiters = append(l.waiters, ch)
	l.mu.Unlock()

	select {
	case <-ch:
		return true
	case <-cancelCh:
		l.mu.Lock()
		removed := false
		for i, w := range l.waiters {
			if w == ch {
				l.waiters = append(l.waiters[:i], l.waiters[i+1:]...)
				removed = true
				break
			}
		}
		if !removed {
			// Slot was already granted concurrently before cancellation won select.
			l.running--
			l.wakeLocked()
		}
		l.mu.Unlock()
		return false
	}
}

func (l *slotLimiter) release() {
	l.mu.Lock()
	if l.running > 0 {
		l.running--
	}
	l.wakeLocked()
	l.mu.Unlock()
}

type EventSink func(eventType string, payload map[string]any)

type ProcessManager struct {
	mu            sync.Mutex
	logMu         sync.Mutex
	jobs          map[string]*DownloadJob
	reserved      map[string]jobLease
	partialOwners map[string]string
	limiter       *slotLimiter
	revision      int64
	sink          EventSink
}

func NewProcessManager() *ProcessManager {
	pm := &ProcessManager{
		jobs:          make(map[string]*DownloadJob),
		reserved:      make(map[string]jobLease),
		partialOwners: make(map[string]string),
		limiter:       newSlotLimiter(models.DefaultMaxConcurrent),
	}
	pm.loadJobs()
	return pm
}

func (pm *ProcessManager) SetEventSink(sink EventSink) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.sink = sink
}

func (pm *ProcessManager) Configure(maximum int) {
	pm.limiter.setLimit(maximum)
}

func nowISO() string {
	return time.Now().Format("2006-01-02T15:04:05")
}

func (pm *ProcessManager) Emit(kind, message, jobID string, extra map[string]any) {
	if jobID != "" && kind == "log" {
		_ = pm.appendLog(jobID, message)
	}
	pm.mu.Lock()
	pm.revision++
	rev := pm.revision
	sink := pm.sink
	pm.mu.Unlock()

	if sink == nil {
		return
	}
	payload := map[string]any{
		"type":     kind,
		"message":  message,
		"datetime": nowISO(),
		"job_id":   jobID,
		"event_id": rev,
		"revision": rev,
	}
	for k, v := range extra {
		payload[k] = v
	}
	sink(kind, payload)
}

func (pm *ProcessManager) appendLog(jobID, message string) error {
	pm.logMu.Lock()
	defer pm.logMu.Unlock()
	if err := os.MkdirAll(paths.LogsDir(), 0o755); err != nil {
		return err
	}
	logFile := filepath.Join(paths.LogsDir(), jobID+".log")
	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(message + "\n")
	return err
}

type jobsEnvelope struct {
	SchemaVersion int                `json:"schema_version"`
	Jobs          []models.StoredJob `json:"jobs"`
}

func (pm *ProcessManager) persist() error {
	pm.mu.Lock()
	stored := make([]models.StoredJob, 0, len(pm.jobs))
	for _, j := range pm.jobs {
		stored = append(stored, j.storedLocked())
	}
	pm.mu.Unlock()

	return store.AtomicWrite(paths.JobsPath(), jobsEnvelope{
		SchemaVersion: 2,
		Jobs:          stored,
	})
}

func (pm *ProcessManager) loadJobs() {
	var env jobsEnvelope
	ok, err := store.ReadJSON(paths.JobsPath(), &env)
	if !ok || err != nil {
		return
	}
	for _, raw := range env.Jobs {
		req := raw.Request
		req.Normalize()
		status := raw.Status
		reason := raw.Reason
		if status == "" || activeStatuses[status] {
			status = "interrupted"
			reason = "Работа приложения была прервана"
		}
		resMap := raw.Result
		if resMap == nil {
			resMap = map[string]any{}
		}
		attempts := raw.Attempts
		if attempts == nil {
			attempts = []models.AttemptRecord{}
		}
		manifest := raw.Manifest
		if manifest == nil {
			manifest = []string{}
		}
		argv := raw.Argv
		if argv == nil {
			argv = []string{}
		}
		progress := copyFloatPtr(raw.Progress)
		if status == "success" {
			p := 100.0
			progress = &p
		} else if status == "error" && progress != nil && *progress >= 100.0 && raw.Stage != "postprocessing" {
			progress = nil
		}
		job := &DownloadJob{
			id:              raw.ID,
			request:         req,
			outputTemplate:  raw.OutputTemplate,
			status:          status,
			attempt:         raw.Attempt,
			resolvedFormat:  raw.ResolvedFormat,
			returnCode:      raw.ReturnCode,
			reason:          reason,
			progress:        progress,
			downloadedBytes: copyInt64Ptr(raw.DownloadedBytes),
			totalBytes:      copyInt64Ptr(raw.TotalBytes),
			stream:          raw.Stream,
			stage:           raw.Stage,
			result:          resMap,
			attempts:        attempts,
			manifest:        manifest,
			startedAt:       raw.StartedAt,
			completedAt:     raw.CompletedAt,
			command:         raw.Command,
			argv:            argv,
			lastMessageAt:   raw.LastMessageAt,
			cancelCh:        make(chan struct{}),
			retryNowCh:      make(chan struct{}, 1),
			streamProgress:  make(map[string]*streamProgressState),
		}
		if job.stage == "" {
			job.stage = status
		}
		pm.jobs[job.id] = job
		if job.outputTemplate != "" {
			pm.partialOwners[paths.WindowsPathKey(job.outputTemplate)] = job.id
		}
	}
}

func (pm *ProcessManager) Snapshot() models.JobsSnapshot {
	pm.mu.Lock()
	list := make([]models.PublicJob, 0, len(pm.jobs))
	runningCount := 0
	for _, j := range pm.jobs {
		pub := j.publicLocked()
		if pub.WorkerActive || activeStatuses[pub.Status] {
			runningCount++
		}
		list = append(list, pub)
	}
	rev := pm.revision
	pm.mu.Unlock()

	sort.Slice(list, func(i, k int) bool {
		return list[i].StartedAt > list[k].StartedAt
	})
	return models.JobsSnapshot{
		Revision:     rev,
		Jobs:         list,
		RunningCount: runningCount,
	}
}

func (pm *ProcessManager) HasJob(jobID string) bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	_, ok := pm.jobs[jobID]
	return ok
}

func (pm *ProcessManager) LogTail(jobID string, limit, offset int) models.LogTailResponse {
	if limit < 1 {
		limit = 1
	} else if limit > 2000 {
		limit = 2000
	}
	logPath := filepath.Join(paths.LogsDir(), jobID+".log")
	pm.logMu.Lock()
	raw, err := os.ReadFile(logPath)
	stat, statErr := os.Stat(logPath)
	pm.logMu.Unlock()

	var lines []string
	if err == nil && len(raw) > 0 {
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		text = strings.TrimSuffix(text, "\n")
		if text != "" {
			lines = strings.Split(text, "\n")
		}
	}

	start := 0
	if offset > 0 {
		start = offset
	} else if len(lines) > limit {
		start = len(lines) - limit
	}
	if start > len(lines) {
		start = len(lines)
	}
	end := start + limit
	if end > len(lines) {
		end = len(lines)
	}
	slice := lines[start:end]
	if slice == nil {
		slice = []string{}
	}
	modified := ""
	if statErr == nil {
		modified = stat.ModTime().Format("2006-01-02T15:04:05")
	}

	return models.LogTailResponse{
		JobID:         jobID,
		Lines:         slice,
		NextOffset:    end,
		Total:         len(lines),
		LastMessageAt: modified,
	}
}

func (pm *ProcessManager) ClearLogs() {
	pm.mu.Lock()
	ids := make([]string, 0, len(pm.jobs))
	for id := range pm.jobs {
		ids = append(ids, id)
	}
	pm.mu.Unlock()

	pm.logMu.Lock()
	defer pm.logMu.Unlock()
	for _, id := range ids {
		_ = os.Remove(filepath.Join(paths.LogsDir(), id+".log"))
	}
}

func existingOutput(template string, req models.DownloadRequest) string {
	dir := filepath.Dir(template)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	prefix := strings.ToLower(strings.ReplaceAll(strings.TrimSuffix(filepath.Base(template), "%(ext)s"), "%%", "%"))
	allowedExts := map[string]bool{}
	if req.DownloadMode == "audio" {
		allowedExts[strings.ToLower(req.AudioFormat)] = true
	} else {
		for _, ext := range []string{"mp4", "m4a", "mkv", "webm", "mp3", "opus", "wav", "ogg", "mov", "avi", "flac", "aac"} {
			allowedExts[ext] = true
		}
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := strings.ToLower(entry.Name())
		if strings.HasPrefix(name, prefix) {
			rest := name[len(prefix):]
			if allowedExts[rest] {
				return filepath.Join(dir, entry.Name())
			}
		}
	}
	return ""
}

func (pm *ProcessManager) hasPartialArtifactsLocked(key, candidateTemplate string) bool {
	template := candidateTemplate
	if ownerID, ok := pm.partialOwners[key]; ok {
		if owner, exists := pm.jobs[ownerID]; exists && owner.outputTemplate != "" {
			template = owner.outputTemplate
		}
	}
	if template == "" {
		return false
	}
	dir := filepath.Dir(template)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	prefix := strings.ToLower(strings.ReplaceAll(strings.TrimSuffix(filepath.Base(template), "%(ext)s"), "%%", "%"))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := strings.ToLower(entry.Name())
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		rest := name[len(prefix):]
		if strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".ytdl") || streamPartRe.MatchString(rest) {
			return true
		}
	}
	return false
}

func (pm *ProcessManager) checkConflictLocked(key string, req models.DownloadRequest, retryJob *DownloadJob, template string) error {
	if active, ok := pm.reserved[key]; ok {
		return &ConflictError{Detail: models.ConflictDetail{
			Code:       "path_active",
			OwnerJobID: active.jobID,
			Actions:    []string{"show_job"},
			Message:    "Путь занят активным заданием",
		}}
	}

	ownerID := pm.partialOwners[key]
	owner := pm.jobs[ownerID]

	if retryJob != nil {
		if owner != nil && owner.id != retryJob.id {
			return &ConflictError{Detail: models.ConflictDetail{
				Code:       "partial_incompatible",
				OwnerJobID: owner.id,
				Actions:    []string{"rename"},
				Message:    "Артефакты пути уже принадлежат другому заданию; выберите новое имя",
			}}
		}
		if out := existingOutput(retryJob.outputTemplate, req); out != "" {
			suggested, err := ytdlp.SuggestNonConflictingFilename(out)
			suggestedStem := ""
			if err == nil {
				suggestedStem = ytdlp.TemplateNameFromPath(suggested)
			}
			return &ConflictError{Detail: models.ConflictDetail{
				Code:              "output_exists",
				OwnerJobID:        retryJob.id,
				Actions:           []string{"rename"},
				Message:           "Готовый файл уже существует; выберите новое имя, чтобы сохранить его и partial",
				Path:              out,
				SuggestedTemplate: suggestedStem,
			}}
		}
		if retryJob.attempt > 0 && !(retryJob.resolvedFormat != "" ||
			(req.DownloadMode == "manual" && ytdlp.ExplicitFormat(req.SelectedFormat) && strings.TrimSpace(req.ExtraArgs) == "")) {
			return &ConflictError{Detail: models.ConflictDetail{
				Code:       "selection_unresolved",
				OwnerJobID: retryJob.id,
				Actions:    []string{"rename"},
				Message:    "Фактические потоки старого задания неизвестны; безопасная докачка не подтверждена. Выберите новое имя",
			}}
		}
		return nil
	}

	if pm.hasPartialArtifactsLocked(key, template) && (owner == nil || owner.status == "success") {
		oid := ""
		if owner != nil {
			oid = owner.id
		}
		return &ConflictError{Detail: models.ConflictDetail{
			Code:       "partial_incompatible",
			OwnerJobID: oid,
			Actions:    []string{"rename"},
			Message:    "Найдены старые временные файлы без совместимого незавершённого задания; выберите новое имя",
		}}
	}

	if owner != nil && owner.status != "success" {
		if ytdlp.CompatibleRequests(owner.request, req) {
			return &ConflictError{Detail: models.ConflictDetail{
				Code:       "resume_available",
				OwnerJobID: owner.id,
				Actions:    []string{"resume", "rename"},
				Message:    "Продолжить существующее задание",
			}}
		}
		return &ConflictError{Detail: models.ConflictDetail{
			Code:       "partial_incompatible",
			OwnerJobID: owner.id,
			Actions:    []string{"rename"},
			Message:    "Параметры старых partial несовместимы или выбор потоков не разрешён; выберите новое имя",
		}}
	}
	return nil
}

func (pm *ProcessManager) claimLocked(job *DownloadJob) string {
	runID := uuid.NewString()
	job.runID = runID
	job.workerActive = true
	key := paths.WindowsPathKey(job.outputTemplate)
	pm.reserved[key] = jobLease{jobID: job.id, runID: runID}
	pm.partialOwners[key] = job.id
	return runID
}

func (pm *ProcessManager) release(job *DownloadJob, runID string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	key := paths.WindowsPathKey(job.outputTemplate)
	if lease, ok := pm.reserved[key]; ok && lease.jobID == job.id && lease.runID == runID {
		delete(pm.reserved, key)
		job.workerActive = false
	}
}

func (pm *ProcessManager) StartDownload(req models.DownloadRequest) (string, error) {
	req.Normalize()
	if err := ytdlp.ValidateDownloadRequest(req); err != nil {
		return "", err
	}
	_ = paths.EnsureProjectDirs()
	dir, err := paths.EnsureWritableDirectory(req.DownloadDir)
	if err != nil {
		return "", err
	}
	jobID := uuid.NewString()
	if strings.TrimSpace(req.FilenameTemplate) == "" {
		req.FilenameTemplate = "download-" + jobID[:8]
	}
	template, err := paths.BuildOutputTemplate(dir, req.FilenameTemplate)
	if err != nil {
		return "", err
	}
	key := paths.WindowsPathKey(template)

	pm.mu.Lock()
	if err := pm.checkConflictLocked(key, req, nil, template); err != nil {
		pm.mu.Unlock()
		return "", err
	}
	job := &DownloadJob{
		id:             jobID,
		request:        req,
		outputTemplate: template,
		status:         "queued",
		stage:          "queued",
		result:         map[string]any{},
		attempts:       []models.AttemptRecord{},
		manifest:       []string{},
		argv:           []string{},
		startedAt:      nowISO(),
		cancelCh:       make(chan struct{}),
		retryNowCh:     make(chan struct{}, 1),
		streamProgress: make(map[string]*streamProgressState),
	}
	pm.jobs[job.id] = job
	runID := pm.claimLocked(job)
	pm.mu.Unlock()

	pm.publishJob(job, "Добавлено в очередь")
	go pm.worker(job, runID)
	return job.id, nil
}

func (pm *ProcessManager) publishJob(job *DownloadJob, message string) {
	_ = pm.persist()
	pm.mu.Lock()
	pub := job.publicLocked()
	pm.mu.Unlock()
	pm.Emit("job", message, job.id, map[string]any{"job": pub})
}

func (pm *ProcessManager) worker(job *DownloadJob, runID string) {
	defer func() {
		pm.terminateJobProcess(job)
		pm.release(job, runID)
		pm.mu.Lock()
		reason := job.reason
		pm.mu.Unlock()
		pm.publishJob(job, reason)
	}()

	pm.mu.Lock()
	cancelCh := job.cancelCh
	pm.mu.Unlock()

	if !pm.limiter.acquire(cancelCh) {
		pm.finish(job, "stopped", "Остановлено до запуска", "")
		return
	}
	defer pm.limiter.release()

	pm.workerBody(job)
}

func (pm *ProcessManager) workerBody(job *DownloadJob) {
	if job.isCancelled() {
		pm.finish(job, "stopped", "Остановлено до запуска", "")
		return
	}

	cdnRefreshes := 0
	pm.mu.Lock()
	budgetStart := job.attempt
	pm.mu.Unlock()

	for {
		pm.mu.Lock()
		job.attempt++
		attemptNum := job.attempt
		currentID := uuid.NewString()
		job.attemptID = currentID
		job.status = "preparing"
		job.stage = "preparing"
		job.resetAttemptRuntimeLocked(true)
		req := job.request
		resuming := job.resuming
		outTemplate := job.outputTemplate
		resolvedFmt := job.resolvedFormat
		pm.mu.Unlock()

		pm.publishJob(job, "Получение метаданных")

		effectiveAttempt := attemptNum
		if resuming && effectiveAttempt < 2 {
			effectiveAttempt = 2
		}
		args, err := ytdlp.BuildDownloadCommand(req, effectiveAttempt, outTemplate, resolvedFmt)
		if err != nil {
			reason := fmt.Sprintf("Ошибка задания: %v", err)
			pm.safeLog(job, reason)
			pm.finish(job, "error", reason, "")
			return
		}

		safeArgs := ytdlp.RedactArgs(args)
		cmdStr := ytdlp.QuoteCommand(safeArgs)
		argvJSON, _ := json.Marshal(safeArgs)

		pm.mu.Lock()
		job.argv = safeArgs
		job.command = cmdStr
		pm.mu.Unlock()

		pm.safeLog(job, fmt.Sprintf("=== attempt %d (%s) ===\nargv-json: %s\ncmd-display (не для shell): %s", attemptNum, currentID, string(argvJSON), cmdStr))

		if job.isCancelled() {
			pm.finish(job, "stopped", "Остановлено до запуска", "")
			return
		}

		attemptStartedAt := time.Now()
		code, output := pm.runAttempt(job, args, currentID)
		if job.isCancelled() {
			pm.finish(job, "stopped", "Остановлено пользователем", "")
			return
		}

		var failure *ytdlp.Failure
		if code != 0 {
			pm.mu.Lock()
			stage := job.stage
			diag := append([]string(nil), job.diagnosticTail...)
			pm.mu.Unlock()
			f := ytdlp.ClassifyFailure(stage, code, diag, false)
			failure = &f
		}

		reasonCode := "success"
		if failure != nil {
			reasonCode = failure.Code
		}

		pm.mu.Lock()
		job.attempts = append(job.attempts, models.AttemptRecord{
			Number:     attemptNum,
			AttemptID:  currentID,
			ReturnCode: code,
			Reason:     reasonCode,
		})
		pm.mu.Unlock()

		if code == 0 {
			stat, statErr := os.Stat(output)
			if output == "" || statErr != nil || stat.Size() <= 0 {
				if fallback := existingOutput(outTemplate, req); fallback != "" {
					if fbStat, fbErr := os.Stat(fallback); fbErr == nil && fbStat.Size() > 0 && !fbStat.ModTime().Before(attemptStartedAt.Add(-2*time.Second)) {
						output = fallback
						stat = fbStat
						statErr = nil
					}
				}
			}
			if output == "" || statErr != nil || stat.Size() <= 0 {
				f := ytdlp.Failure{
					Code:    "missing_output",
					Action:  "manual",
					Message: "yt-dlp завершился без непустого итогового файла",
				}
				failure = &f
			} else {
				pm.mu.Lock()
				job.manifest = append(job.manifest, output)
				pm.mu.Unlock()

				if req.SectionEnabled && req.SectionKeyframeFix {
					if err := pm.fixSectionStart(job, output); err != nil {
						if job.isCancelled() {
							pm.finish(job, "stopped", "Остановлено во время постобработки", "")
							return
						}
						pm.finish(job, "error", fmt.Sprintf("Ошибка постобработки: %v", err), "")
						return
					}
				}
				pm.finish(job, "success", "Готово", output)
				return
			}
		}

		pm.mu.Lock()
		job.reason = failure.Message
		rc := code
		job.returnCode = &rc
		pm.mu.Unlock()

		allowed := req.AutoRetry && (attemptNum-budgetStart <= req.MaxRestarts)
		if failure.Action == "refresh_once" {
			allowed = allowed && cdnRefreshes < 1
			cdnRefreshes++
		} else if failure.Action != "retry" && failure.Action != "retry_429" {
			allowed = false
		}

		if !allowed {
			pm.finish(job, "error", failure.Message, "")
			return
		}

		delay := failure.RetryAfter
		if delay <= 0 {
			delay = ytdlp.RetryDelay(attemptNum)
		}
		nextAt := time.Now().Add(time.Duration(delay) * time.Second).Format("2006-01-02T15:04:05")

		pm.mu.Lock()
		job.status = "retry_wait"
		job.stage = "retry_wait"
		job.nextRetryAt = nextAt
		job.speed = nil
		job.eta = nil
		select {
		case <-job.retryNowCh:
		default:
		}
		cancelCh := job.cancelCh
		retryNowCh := job.retryNowCh
		pm.mu.Unlock()

		pm.publishJob(job, failure.Message)

		timer := time.NewTimer(time.Duration(delay) * time.Second)
		select {
		case <-cancelCh:
			timer.Stop()
			pm.finish(job, "stopped", "Остановлено во время ожидания", "")
			return
		case <-retryNowCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func scanLinesCRorLF(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i := 0; i < len(data); i++ {
		if data[i] == '\n' {
			line := data[:i]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			return i + 1, line, nil
		}
		if data[i] == '\r' {
			if i+1 < len(data) {
				if data[i+1] == '\n' {
					return i + 2, data[:i], nil
				}
				return i + 1, data[:i], nil
			}
			if !atEOF {
				return 0, nil, nil
			}
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (pm *ProcessManager) runAttempt(job *DownloadJob, args []string, attemptID string) (int, string) {
	cmd := procutil.Command(args[0], args[1:]...)
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	pm.mu.Lock()
	if job.attemptID != attemptID {
		pm.mu.Unlock()
		_ = pw.Close()
		_ = pr.Close()
		return 1, ""
	}
	if err := cmd.Start(); err != nil {
		job.appendDiag(err.Error())
		pm.mu.Unlock()
		_ = pw.Close()
		_ = pr.Close()
		return 127, ""
	}
	job.cmd = cmd
	pm.mu.Unlock()

	pm.publishJob(job, "yt-dlp запущен; получение метаданных")
	if job.isCancelled() {
		pm.terminateJobProcess(job)
	}

	stopSpeedWatch := make(chan struct{})
	defer close(stopSpeedWatch)
	go func() {
		ticker := time.NewTicker(speedTickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopSpeedWatch:
				return
			case now := <-ticker.C:
				pm.mu.Lock()
				if job.attemptID != attemptID || job.status != "downloading" {
					pm.mu.Unlock()
					continue
				}
				stalled := !job.lastByteIncreaseAt.IsZero() && now.Sub(job.lastByteIncreaseAt) >= speedStallThreshold
				if stalled && (job.speed == nil || *job.speed > 0) {
					zero := 0.0
					job.speed = &zero
					job.eta = nil
					pub := job.publicLocked()
					pm.mu.Unlock()
					pm.Emit("job", "progress", job.id, map[string]any{"job": pub})
				} else {
					pm.mu.Unlock()
				}
			}
		}
	}()

	var resultPath string
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		scanner.Split(scanLinesCRorLF)

		for scanner.Scan() {
			text := procutil.DecodeProcessOutput(scanner.Bytes())
			pm.mu.Lock()
			job.appendDiag(text)
			pm.mu.Unlock()
			pm.safeLog(job, text)

			if strings.HasPrefix(text, "__YTM_SELECTION__") {
				pm.handleSelectionLine(job, strings.TrimPrefix(text, "__YTM_SELECTION__"))
			} else if strings.HasPrefix(text, "__YTM_PROGRESS__") {
				pm.mu.Lock()
				needTransition := job.stage != "downloading"
				if needTransition {
					job.status = "downloading"
					job.stage = "downloading"
					job.reason = ""
				}
				pm.mu.Unlock()
				if needTransition {
					pm.publishJob(job, "Скачивание")
				}
				pm.handleProgressLine(job, strings.TrimPrefix(text, "__YTM_PROGRESS__"), attemptID)
			} else if strings.HasPrefix(text, "__YTM_RESULT__") {
				pm.mu.Lock()
				job.status = "postprocessing"
				job.stage = "postprocessing"
				job.speed = nil
				job.eta = nil
				pm.mu.Unlock()
				pm.publishJob(job, "Завершение обработки")
				resultPath = ytdlp.DecodePrintedPath(strings.TrimPrefix(text, "__YTM_RESULT__"))
			} else if strings.HasPrefix(text, "[Merger]") || strings.HasPrefix(text, "[ExtractAudio]") || strings.HasPrefix(text, "[VideoConvertor]") || strings.HasPrefix(text, "[Fixup") {
				pm.mu.Lock()
				needPost := job.stage != "postprocessing"
				if needPost {
					job.status = "postprocessing"
					job.stage = "postprocessing"
					job.speed = nil
					job.eta = nil
				}
				pm.mu.Unlock()
				if needPost {
					pm.publishJob(job, "Обработка ffmpeg")
				}
			} else if strings.Contains(text, "[download] Got error:") || strings.HasPrefix(text, "Sleeping ") {
				pm.mu.Lock()
				if job.attemptID == attemptID && job.status == "downloading" && (job.speed == nil || *job.speed > 0) {
					zero := 0.0
					job.speed = &zero
					job.eta = nil
					job.speedWindow = nil
					pub := job.publicLocked()
					pm.mu.Unlock()
					pm.Emit("job", "progress", job.id, map[string]any{"job": pub})
				} else {
					pm.mu.Unlock()
				}
			}
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	<-scanDone
	_ = pr.Close()

	code := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = 1
		}
	}

	pm.mu.Lock()
	rc := code
	job.returnCode = &rc
	if job.attemptID == attemptID {
		job.cmd = nil
	}
	pm.mu.Unlock()

	return code, resultPath
}

func (pm *ProcessManager) handleSelectionLine(job *DownloadJob, rawJSON string) {
	var arr []any
	if err := json.Unmarshal([]byte(rawJSON), &arr); err != nil || len(arr) != 2 {
		return
	}
	selected := ""
	var expectedStreams []string
	if streams, ok := arr[1].([]any); ok && len(streams) > 0 {
		parts := make([]string, 0, len(streams))
		allStrings := true
		for _, s := range streams {
			if str, ok := s.(string); ok && str != "" {
				parts = append(parts, str)
			} else {
				allStrings = false
				break
			}
		}
		if allStrings && len(parts) > 0 {
			selected = strings.Join(parts, "+")
			expectedStreams = parts
		}
	}
	if selected == "" {
		if fid, ok := arr[0].(string); ok {
			selected = fid
			if fid != "" {
				expectedStreams = strings.Split(fid, "+")
			}
		}
	}
	if selected != "" {
		shouldPersist := false
		pm.mu.Lock()
		if len(expectedStreams) > 0 {
			job.expectedStreams = expectedStreams
		}
		if ytdlp.ExplicitFormat(selected) {
			job.resolvedFormat = selected
			shouldPersist = true
		}
		pm.mu.Unlock()
		if shouldPersist {
			_ = pm.persist()
		}
	}
}

func parseProgressFloat(s string) *float64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "NA" || s == "None" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

func parseProgressInt64(s string) *int64 {
	f := parseProgressFloat(s)
	if f == nil {
		return nil
	}
	v := int64(*f)
	return &v
}

func (j *DownloadJob) computeOverallProgressLocked() (pct *float64, downloaded *int64, total *int64) {
	if len(j.streamProgress) == 0 {
		return nil, nil, nil
	}
	expectedCount := len(j.expectedStreams)
	if expectedCount < len(j.streamProgress) {
		expectedCount = len(j.streamProgress)
	}
	if expectedCount <= 1 {
		for _, st := range j.streamProgress {
			dl := st.downloaded
			downloaded = &dl
			if st.hasTotal && st.total > 0 {
				tot := st.total
				total = &tot
			}
			if st.hasPct {
				p := math.Max(0, math.Min(100, st.pct))
				pct = &p
			}
			return pct, downloaded, total
		}
	}

	var sumDL int64
	var sumTotal int64
	knownTotals := 0
	var sumPct float64
	knownPcts := 0

	for _, st := range j.streamProgress {
		sumDL += st.downloaded
		if st.hasTotal && st.total > 0 {
			sumTotal += st.total
			knownTotals++
		}
		if st.hasPct {
			sumPct += math.Max(0, math.Min(100, st.pct))
			knownPcts++
		}
	}

	downloaded = &sumDL
	if knownTotals == expectedCount && sumTotal > 0 {
		total = &sumTotal
		p := math.Round(float64(sumDL)*10000.0/float64(sumTotal)) / 100.0
		p = math.Max(0, math.Min(100, p))
		pct = &p
		return pct, downloaded, total
	}
	if knownTotals > 0 && sumTotal > 0 {
		total = &sumTotal
	}
	if knownPcts > 0 {
		p := math.Round((sumPct/float64(expectedCount))*100.0) / 100.0
		if knownPcts < expectedCount && p >= 100.0 {
			p = 99.9
		}
		p = math.Max(0, math.Min(100, p))
		pct = &p
	}
	return pct, downloaded, total
}

func (pm *ProcessManager) handleProgressLine(job *DownloadJob, value string, attemptID string) {
	pm.handleProgressLineAt(job, value, attemptID, time.Now())
}

func (pm *ProcessManager) handleProgressLineAt(job *DownloadJob, value string, attemptID string, now time.Time) {
	fields := strings.Split(value, "|")
	if len(fields) < 5 {
		return
	}
	downloaded := parseProgressInt64(fields[0])
	total := parseProgressInt64(fields[1])
	if total == nil {
		total = parseProgressInt64(fields[2])
	}
	reportedSpeed := parseProgressFloat(fields[3])
	eta := parseProgressFloat(fields[4])
	stream := ""
	if len(fields) > 5 {
		stream = strings.TrimSpace(fields[5])
	}
	streamKey := stream
	if streamKey == "" {
		streamKey = "_default"
	}

	pm.mu.Lock()
	if job.attemptID != attemptID {
		pm.mu.Unlock()
		return
	}
	if job.streamProgress == nil {
		job.streamProgress = make(map[string]*streamProgressState)
	}
	st, ok := job.streamProgress[streamKey]
	if !ok {
		st = &streamProgressState{}
		job.streamProgress[streamKey] = st
	}
	if downloaded != nil {
		st.downloaded = *downloaded
	}
	if total != nil && *total > 0 {
		st.total = *total
		st.hasTotal = true
	}
	if downloaded != nil && st.hasTotal && st.total > 0 {
		st.pct = math.Round(float64(*downloaded)*10000.0/float64(st.total)) / 100.0
		if st.pct < 0 {
			st.pct = 0
		} else if st.pct > 100 {
			st.pct = 100
		}
		st.hasPct = true
	}

	// Real current speed tracking via sliding window on active stream bytes
	if streamKey != job.lastStream {
		job.lastStream = streamKey
		job.speedWindow = nil
		job.lastStreamBytes = 0
		if downloaded != nil {
			job.lastStreamBytes = *downloaded
			job.lastByteIncreaseAt = now
		}
	}

	var liveSpeed *float64
	if downloaded != nil {
		if *downloaded < job.lastStreamBytes {
			// Stream restarted (e.g. internal retry)
			job.speedWindow = nil
			job.lastStreamBytes = *downloaded
			job.lastByteIncreaseAt = now
		} else if *downloaded > job.lastStreamBytes || len(job.speedWindow) == 0 {
			job.lastStreamBytes = *downloaded
			job.lastByteIncreaseAt = now
		}

		job.speedWindow = append(job.speedWindow, speedSample{at: now, bytes: *downloaded})
		cutoff := now.Add(-speedWindowDuration)
		trimIdx := 0
		for trimIdx+1 < len(job.speedWindow) && job.speedWindow[trimIdx+1].at.Before(cutoff) {
			trimIdx++
		}
		if trimIdx > 0 {
			job.speedWindow = append([]speedSample(nil), job.speedWindow[trimIdx:]...)
		}

		if !job.lastByteIncreaseAt.IsZero() && now.Sub(job.lastByteIncreaseAt) >= speedStallThreshold {
			zero := 0.0
			liveSpeed = &zero
			eta = nil
		} else if len(job.speedWindow) >= 2 {
			first := job.speedWindow[0]
			dt := now.Sub(first.at).Seconds()
			db := *downloaded - first.bytes
			if dt >= 0.4 && db >= 0 {
				s := float64(db) / dt
				liveSpeed = &s
			}
		}
	}
	if liveSpeed == nil {
		if reportedSpeed != nil && *reportedSpeed >= 0 {
			s := *reportedSpeed
			liveSpeed = &s
		} else {
			zero := 0.0
			liveSpeed = &zero
		}
	}

	overallPct, overallDL, overallTotal := job.computeOverallProgressLocked()
	job.downloadedBytes = overallDL
	job.totalBytes = overallTotal
	job.speed = liveSpeed
	job.eta = eta
	job.stream = stream
	job.progress = overallPct
	pub := job.publicLocked()
	pm.mu.Unlock()

	pm.Emit("job", "progress", job.id, map[string]any{"job": pub})
}

func (pm *ProcessManager) safeLog(job *DownloadJob, message string) {
	now := nowISO()
	pm.mu.Lock()
	job.lastMessageAt = now
	pm.mu.Unlock()

	if err := pm.appendLog(job.id, message); err != nil {
		pm.mu.Lock()
		job.appendDiag(fmt.Sprintf("Ошибка записи лога: %v", err))
		pm.mu.Unlock()
	}
}

func (pm *ProcessManager) runPostprocess(job *DownloadJob, command []string, capture bool) (int, []byte, error) {
	if job.isCancelled() {
		return 1, nil, errors.New("остановлено")
	}
	cmd := procutil.Command(command[0], command[1:]...)
	var outBuf bytes.Buffer
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return 127, nil, err
	}

	pm.mu.Lock()
	job.cmd = cmd
	pm.mu.Unlock()
	pm.publishJob(job, "Постобработка")

	done := make(chan struct{})
	go func() {
		defer close(done)
		if capture {
			_, _ = io.Copy(&outBuf, pr)
			return
		}
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		scanner.Split(scanLinesCRorLF)
		for scanner.Scan() {
			raw := scanner.Bytes()
			outBuf.Write(raw)
			outBuf.WriteByte('\n')
			pm.safeLog(job, procutil.DecodeProcessOutput(raw))
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	<-done
	_ = pr.Close()

	pm.mu.Lock()
	job.cmd = nil
	pm.mu.Unlock()

	if job.isCancelled() {
		return 1, nil, errors.New("остановлено")
	}
	code := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = 1
		}
	}
	return code, outBuf.Bytes(), nil
}

func (pm *ProcessManager) fixSectionStart(job *DownloadJob, outputPath string) error {
	pm.mu.Lock()
	job.status = "postprocessing"
	job.stage = "postprocessing"
	pm.mu.Unlock()
	pm.publishJob(job, "Проверка ключевого кадра")

	code, raw, err := pm.runPostprocess(job, ytdlp.BuildFrameProbeCommand(outputPath), true)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("ffprobe завершился с кодом %d", code)
	}
	ts, _, err := ytdlp.FindFirstDecodedKeyframe(procutil.DecodeProcessOutput(raw))
	if err != nil {
		return err
	}
	if !ytdlp.NeedsKeyframeTrim(ts) {
		return nil
	}

	trimCmd, tempPath := ytdlp.BuildKeyframeTrimCommand(outputPath, *ts)
	_ = os.Remove(tempPath)

	code, _, err = pm.runPostprocess(job, trimCmd, false)
	if err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	stat, statErr := os.Stat(tempPath)
	if code != 0 || statErr != nil || stat.Size() == 0 {
		_ = os.Remove(tempPath)
		return fmt.Errorf("ffmpeg завершился с кодом %d", code)
	}
	return os.Rename(tempPath, outputPath)
}

func (pm *ProcessManager) finish(job *DownloadJob, status, reason, outputPath string) {
	completedAt := nowISO()
	var resultSize int64
	resMap := map[string]any{}

	if outputPath != "" {
		var mtime int64
		if stat, err := os.Stat(outputPath); err == nil {
			resultSize = stat.Size()
			mtime = stat.ModTime().UnixNano()
		}
		ext := strings.ToLower(filepath.Ext(outputPath))
		previewType := ""
		switch ext {
		case ".mp4", ".webm", ".ogg", ".mov", ".m4v":
			previewType = "video"
		case ".mp3", ".m4a", ".opus", ".wav", ".oga":
			previewType = "audio"
		}
		resMap = map[string]any{
			"file":         outputPath,
			"folder":       filepath.Dir(outputPath),
			"size":         resultSize,
			"status":       "Готово",
			"preview_type": previewType,
			"preview_url":  fmt.Sprintf("/api/media?path=%s&v=%d", url.QueryEscape(outputPath), mtime),
		}
	}

	pm.mu.Lock()
	prevStage := job.stage
	job.status = status
	job.stage = status
	job.reason = reason
	job.nextRetryAt = ""
	job.completedAt = completedAt
	job.speed = nil
	job.eta = nil
	if status == "success" {
		p := 100.0
		job.progress = &p
	} else if status == "error" && job.progress != nil && *job.progress >= 100.0 && prevStage != "postprocessing" {
		job.progress = nil
	}
	if len(resMap) > 0 {
		job.result = resMap
	}
	reqCopy := job.request
	resolvedFmt := strings.TrimSpace(job.resolvedFormat)
	attemptsCopy := make([]models.AttemptRecord, len(job.attempts))
	copy(attemptsCopy, job.attempts)
	jobID := job.id
	pm.mu.Unlock()

	pm.publishJob(job, reason)

	var snapshot map[string]any
	if rawReq, err := json.Marshal(reqCopy); err == nil {
		_ = json.Unmarshal(rawReq, &snapshot)
	}
	title := reqCopy.FilenameTemplate
	if outputPath != "" {
		title = ytdlp.TemplateNameFromPath(outputPath)
	}
	errStr := ""
	if status != "success" {
		errStr = reason
	}

	recordedFormat := strings.TrimSpace(reqCopy.SelectedFormat)
	if recordedFormat == "" {
		if resolvedFmt != "" {
			recordedFormat = resolvedFmt
		} else {
			switch reqCopy.DownloadMode {
			case "video":
				recordedFormat = "bestvideo+bestaudio/best"
			case "video_only":
				recordedFormat = "bestvideo"
			case "audio":
				recordedFormat = "audio:" + reqCopy.AudioFormat
			}
		}
	}

	if err := store.AddHistory(models.HistoryEntry{
		ID:               jobID,
		JobID:            jobID,
		Datetime:         completedAt,
		CompletedAt:      completedAt,
		URL:              reqCopy.URL,
		Title:            title,
		DownloadDir:      reqCopy.DownloadDir,
		OutputFile:       outputPath,
		Mode:             reqCopy.DownloadMode,
		Format:           recordedFormat,
		ResolvedFormat:   resolvedFmt,
		Status:           status,
		Error:            errStr,
		Reason:           reason,
		FilenameTemplate: reqCopy.FilenameTemplate,
		QualityKey:       ytdlp.QualityKey(reqCopy),
		SchemaVersion:    2,
		Size:             resultSize,
		Attempts:         attemptsCopy,
		RequestSnapshot:  snapshot,
	}); err != nil {
		pm.safeLog(job, fmt.Sprintf("Не удалось записать историю: %v", err))
	}
}

func (pm *ProcessManager) Retry(jobID string) (bool, error) {
	pm.mu.Lock()
	job, exists := pm.jobs[jobID]
	if !exists {
		pm.mu.Unlock()
		return false, nil
	}
	switch job.status {
	case "error", "interrupted", "retry_wait", "stopped":
	default:
		pm.mu.Unlock()
		return false, nil
	}

	if job.status == "retry_wait" {
		if job.isCancelled() {
			pm.mu.Unlock()
			return false, nil
		}
		job.reason = ""
		job.nextRetryAt = ""
		select {
		case job.retryNowCh <- struct{}{}:
		default:
		}
		pm.mu.Unlock()
		return true, nil
	}

	key := paths.WindowsPathKey(job.outputTemplate)
	if err := pm.checkConflictLocked(key, job.request, job, job.outputTemplate); err != nil {
		pm.mu.Unlock()
		return false, err
	}

	job.resuming = true
	job.cancelCh = make(chan struct{})
	job.cancelClosed = false
	job.retryNowCh = make(chan struct{}, 1)
	job.status = "queued"
	job.stage = "queued"
	job.completedAt = ""
	job.resetAttemptRuntimeLocked(true)
	runID := pm.claimLocked(job)
	pm.mu.Unlock()

	pm.publishJob(job, "Добавлено в очередь")
	go pm.worker(job, runID)
	return true, nil
}

func (pm *ProcessManager) Stop(jobID string) bool {
	pm.mu.Lock()
	var targets []*DownloadJob
	if jobID != "" {
		if j, ok := pm.jobs[jobID]; ok {
			targets = append(targets, j)
		}
	} else {
		for _, j := range pm.jobs {
			targets = append(targets, j)
		}
	}

	var cmdsToKill []*exec.Cmd
	changed := false
	for _, j := range targets {
		if !activeStatuses[j.status] {
			continue
		}
		changed = true
		if !j.cancelClosed {
			close(j.cancelCh)
			j.cancelClosed = true
		}
		if j.cmd != nil {
			cmdsToKill = append(cmdsToKill, j.cmd)
		}
	}
	pm.mu.Unlock()

	for _, cmd := range cmdsToKill {
		procutil.TerminateProcessTree(cmd)
	}
	return changed
}

func (pm *ProcessManager) terminateJobProcess(job *DownloadJob) {
	pm.mu.Lock()
	cmd := job.cmd
	pm.mu.Unlock()
	if cmd != nil {
		procutil.TerminateProcessTree(cmd)
	}
}

func (pm *ProcessManager) Shutdown() {
	pm.Stop("")
	_ = pm.persist()
}
