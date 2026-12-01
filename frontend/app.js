const $ = id => document.getElementById(id);
const state = {
  formats: [],
  formatsCache: new Map(),
  tempVideo: '',
  tempAudio: '',
  lastResult: null,
  jobs: [],
  conflictResolve: null,
  toastTimer: null,
  renderedPreviewKey: '',
  formatsKey: '',
  selection: FormatLogic.empty(),
  formatRequestId: 0,
  selectedLogJob: '',
  logOffset: 0,
  followLog: true,
  logTimer: null
};

const fields = [
  'url', 'download_dir', 'filename_template', 'proxy_enabled', 'proxy',
  'cookies_enabled', 'cookies_file', 'section_enabled', 'section_keyframe_fix',
  'section_start', 'section_end', 'impersonate_enabled', 'impersonate_target',
  'deno_enabled', 'audio_format', 'selected_format', 'extra_args',
  'resume_downloads', 'auto_retry', 'max_restarts', 'socket_timeout',
  'http_chunk_size', 'max_concurrent'
];

const esc = v => String(v ?? '').replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));

const bytes = n => {
  if (!n) return 'неизвестен';
  let i = 0, u = ['Б', 'КиБ', 'МиБ', 'ГиБ'];
  while (n >= 1024 && i < 3) { n /= 1024; i++; }
  return `${n.toFixed(i ? 1 : 0)} ${u[i]}`;
};

async function invoke(method, ...args) {
  const api = window.go?.main?.App;
  if (!api || typeof api[method] !== 'function') {
    throw new Error('Мост приложения ещё не инициализирован');
  }
  try {
    return await api[method](...args);
  } catch (err) {
    if (err instanceof Error) throw err;
    throw new Error(String(err));
  }
}

function showMessage(text, type = 'ok', options = {}) {
  clearTimeout(state.toastTimer);
  $('toastText').textContent = text;
  $('toast').className = `toast ${type}`;
  $('toastResultBtn').classList.toggle('hidden', !options.resultAction);
  state.toastTimer = setTimeout(() => {
    $('toast').classList.add('toast-fading');
    setTimeout(hideMessage, 700);
  }, 10000);
}

function hideMessage() {
  clearTimeout(state.toastTimer);
  $('toast').className = 'toast hidden';
}

function switchTab(name) {
  document.querySelectorAll('.tab').forEach(x => x.classList.toggle('active', x.dataset.tab === name));
  document.querySelectorAll('.panel').forEach(x => x.classList.toggle('active', x.id === name));
}

function mode() {
  return document.querySelector('[name=download_mode]:checked')?.value || 'video';
}

function setMode(v) {
  const el = document.querySelector(`[name=download_mode][value="${v}"]`);
  if (el) el.checked = true;
  updateControls();
}

function collectConfig() {
  return {
    schema_version: 2,
    last_url: $('url').value.trim(),
    download_dir: $('download_dir').value.trim() || 'Downloads',
    filename_template: $('filename_template').value.trim(),
    proxy_enabled: $('proxy_enabled').checked,
    proxy: $('proxy').value.trim(),
    cookies_enabled: $('cookies_enabled').checked,
    cookies_file: $('cookies_file').value.trim(),
    section_enabled: $('section_enabled').checked,
    section_keyframe_fix: $('section_keyframe_fix').checked,
    section_start: $('section_start').value || '00:00:00',
    section_end: $('section_end').value || '00:00:00',
    impersonate_enabled: $('impersonate_enabled').checked,
    impersonate_target: $('impersonate_target').value,
    deno_enabled: $('deno_enabled').checked,
    download_mode: mode(),
    audio_format: $('audio_format').value,
    format_mode: mode() === 'manual' ? 'manual' : 'auto',
    selected_format: $('selected_format').value.trim(),
    extra_args: $('extra_args').value.trim(),
    resume_downloads: $('resume_downloads').checked,
    auto_retry: $('auto_retry').checked,
    max_restarts: +$('max_restarts').value || 0,
    socket_timeout: +$('socket_timeout').value || 30,
    http_chunk_size: $('http_chunk_size').value.trim(),
    max_concurrent: +$('max_concurrent').value || 2
  };
}

function formatRequest() {
  const c = collectConfig();
  return {
    url: c.last_url,
    proxy_enabled: c.proxy_enabled,
    proxy: c.proxy,
    cookies_enabled: c.cookies_enabled,
    cookies_file: c.cookies_file,
    impersonate_enabled: c.impersonate_enabled,
    impersonate_target: c.impersonate_target,
    deno_enabled: c.deno_enabled,
    extra_args: c.extra_args
  };
}

function downloadRequest(conflict_policy = 'ask', resume_policy = 'ask') {
  const c = collectConfig();
  return { ...c, url: c.last_url, conflict_policy, resume_policy };
}

function validate(skip = false) {
  const c = collectConfig();
  if (!c.last_url) return 'URL не указан';
  if (c.proxy_enabled && !c.proxy) return 'Не указан proxy';
  if (c.cookies_enabled && !c.cookies_file) return 'Не указан cookies-файл';
  if (!skip && c.download_mode === 'manual' && !c.selected_format) return 'Формат не выбран';
  return '';
}

function updateControls() {
  const url = !!$('url').value.trim();
  const running = state.jobs.some(j => j.running || j.worker_active);
  $('proxy').disabled = !$('proxy_enabled').checked;
  $('cookies_file').disabled = !$('cookies_enabled').checked;
  $('browseCookiesBtn').disabled = !$('cookies_enabled').checked;
  $('impersonate_target').disabled = !$('impersonate_enabled').checked;
  ['section_start', 'section_end', 'section_keyframe_fix'].forEach(id => $(id).disabled = !$('section_enabled').checked);
  $('audio_format').disabled = mode() !== 'audio';
  $('formatsBtn').disabled = !url;
  $('estimateSizeBtn').disabled = !url;
  $('downloadBtn').disabled = !url || (mode() === 'manual' && !$('selected_format').value.trim());
  $('stopBtn').disabled = !running;
  $('chooseCachedFormatsBtn').disabled = !state.formatsCache.has(JSON.stringify(formatRequest()));
  $('showResultBtn').disabled = !state.lastResult?.file;
  $('previewResultBtn').disabled = !state.lastResult?.file;
}

async function loadConfig() {
  const resp = await invoke('GetConfig');
  const c = resp.config || {};
  fields.forEach(id => {
    const el = $(id);
    if (!el) return;
    const val = id === 'url' ? (c.last_url ?? '') : c[id];
    if (el.type === 'checkbox') el.checked = Boolean(val);
    else el.value = val ?? '';
  });
  setMode(c.download_mode || 'video');
  if (Array.isArray(resp.notices) && resp.notices.length) {
    showMessage(resp.notices[resp.notices.length - 1], 'error');
  }
}

async function saveConfig(toast = true) {
  await invoke('SaveConfig', collectConfig());
  if (toast) showMessage('Настройки сохранены');
}

async function loadTargets() {
  const d = await invoke('GetImpersonateTargets');
  const s = $('impersonate_target'), v = s.value;
  s.innerHTML = '<option value="">Выберите target</option>' + (d.targets || []).map(x => `<option>${esc(x)}</option>`).join('');
  s.value = v;
}

const downloads = {
  yt_dlp: 'https://github.com/yt-dlp/yt-dlp/releases/latest',
  ffmpeg: 'https://www.gyan.dev/ffmpeg/builds/',
  ffprobe: 'https://www.gyan.dev/ffmpeg/builds/',
  deno: 'https://github.com/denoland/deno/releases/latest'
};

async function refreshEnvironment() {
  const e = await invoke('GetEnvironment', true);
  $('environment').innerHTML = Object.entries(e).map(([k, v]) =>
    `<div class="env-card"><strong>${esc(k)}</strong><p class="${v.exists ? 'ok' : 'warn'}">${v.exists ? 'OK' : 'Не найден'}</p><p>${esc(v.path || '')}</p><p>${esc(v.version || v.error || '')}</p>${downloads[k] ? `<a href="${downloads[k]}" target="_blank" rel="noreferrer">Страница загрузки</a>` : ''}</div>`
  ).join('');
}

function openModal(id) { $(id).classList.remove('hidden'); }
function closeModal(id) {
  $(id).classList.add('hidden');
  if (id === 'resultModal') $('resultModalPreview').querySelector('video,audio')?.pause();
}

function cacheKey() { return JSON.stringify(formatRequest()); }
function currentFormats() { return state.formatsKey === cacheKey() ? state.formats : []; }

function restoreFormats() {
  state.selection = FormatLogic.restore($('formatFieldMirror').value, currentFormats());
  state.tempVideo = state.selection.muxed || state.selection.video;
  state.tempAudio = state.selection.audio;
  renderFormats();
}

function prepareFormats() {
  $('formatFieldMirror').value = mode() === 'manual' ? $('selected_format').value : '';
  restoreFormats();
  openModal('formatsModal');
}

function sectionDuration() {
  if (!$('section_enabled').checked) return null;
  const seconds = id => $(id).value.split(':').reduce((n, p) => n * 60 + Number(p), 0);
  return Math.max(0, seconds('section_end') - seconds('section_start'));
}

function estimate() {
  const section = sectionDuration();
  const result = FormatLogic.estimate(currentFormats(), $('selected_format').value, {
    mode: mode(),
    section: section === 0 ? -1 : section,
    sectionStart: $('section_start').value.split(':').reduce((n, p) => n * 60 + Number(p), 0)
  });
  $('estimatedSize').textContent = FormatLogic.describe(result, bytes);
}

function showFormats(d, cached = false) {
  state.formats = d.formats || [];
  state.formatsKey = cacheKey();
  $('rawFormats').textContent = JSON.stringify({ metadata: d.diagnostic || {}, stderr: d.stderr || '' }, null, 2);
  $('formatCommandLine').value = d.command || '';
  $('formatsContent').classList.remove('hidden');
  restoreFormats();
  estimate();
  showMessage(cached ? 'Показан сохранённый список' : `Получено форматов: ${state.formats.length}`);
}

async function requestFormats(sizeOnly = false) {
  const err = validate(true);
  if (err) return showMessage(err, 'error');
  const request = formatRequest(), key = JSON.stringify(request), requestId = ++state.formatRequestId;
  if (!sizeOnly) {
    prepareFormats();
    $('formatsLoading').classList.remove('hidden');
    $('formatsContent').classList.add('hidden');
  }
  try {
    const d = await invoke('GetFormats', request);
    if (requestId !== state.formatRequestId || key !== cacheKey()) return;
    if (!d.success) throw new Error(d.error || 'Не удалось получить форматы');
    state.formatsCache.set(key, d);
    state.formats = d.formats || [];
    state.formatsKey = key;
    if (sizeOnly) {
      estimate();
      showMessage('Размер оценён по данным yt-dlp');
    } else {
      showFormats(d);
    }
    updateControls();
  } catch (e) {
    if (requestId === state.formatRequestId) {
      $('formatsContent').classList.add('hidden');
      showMessage(e.message, 'error');
    }
    throw e;
  } finally {
    if (requestId === state.formatRequestId) $('formatsLoading').classList.add('hidden');
  }
}

function renderFormats() {
  $('pickedVideoFormat').textContent = state.tempVideo || '—';
  $('pickedAudioFormat').textContent = state.tempAudio || '—';
  $('formatsBody').innerHTML = currentFormats().map((f, i) => {
    const label = { audio: 'Аудио', video: 'Видео', muxed: 'Видео со звуком', unknown: 'Тип неизвестен' }[f.kind] || 'Тип неизвестен';
    const size = f.size_bytes == null ? 'Размер неизвестен' : `${bytes(f.size_bytes)}${f.size_source !== 'exact' ? ' (примерно)' : ''}`;
    return `<tr><td><button data-format-index="${i}" title="${esc(f.kind_reason)}">${label}</button></td><td>${esc(f.format_id)}</td><td>${esc(f.extension)}</td><td>${esc([f.resolution, f.fps && f.fps + ' FPS'].filter(Boolean).join(' · '))}</td><td>${esc([f.video, f.audio].filter(x => x && x !== 'none').join(' / '))}</td><td>${esc([f.language, f.audio_name || f.note, f.dynamic_range].filter(Boolean).join(' · '))}</td><td>${esc(f.protocol)}</td><td>${size}</td></tr>`;
  }).join('');
}

function chooseFormat(item) {
  if (!item) return;
  let role, replace = false;
  if (item.kind === 'unknown') {
    role = prompt('Тип неизвестен. Явно назначьте роль: audio, video или muxed. Отмена сохраняет выбор.');
    if (!['audio', 'video', 'muxed'].includes(role)) return;
  }
  if ((item.kind === 'audio' || role === 'audio') && state.selection.muxed) {
    replace = confirm('Выбран поток видео со звуком. Сменить комбинацию на отдельное аудио? Затем выберите отдельное видео.');
    if (!replace) return;
  }
  state.selection = FormatLogic.choose(state.selection, item, role, replace);
  state.tempVideo = state.selection.muxed || state.selection.video;
  state.tempAudio = state.selection.audio;
  $('formatFieldMirror').value = FormatLogic.expression(state.selection);
  renderFormats();
}

async function resolveJobConflict(d) {
  $('resumeMessage').textContent = d.message;
  const actions = d.actions || [];
  $('resumeActions').innerHTML =
    (actions.includes('resume') ? '<button data-resume="resume" class="primary">Продолжить существующее задание</button>' : '') +
    (actions.includes('show_job') ? '<button data-resume="show_job">Перейти к заданию</button>' : '') +
    '<button data-resume="cancel">Выбрать новое имя / Отмена</button>';
  openModal('resumeModal');
  return new Promise(r => state.conflictResolve = r);
}

async function handleJobConflict(d) {
  if (d.code === 'output_exists') {
    $('conflictPath').textContent = d.path;
    $('conflictOverwriteBtn').classList.add('hidden');
    openModal('conflictModal');
    const action = await new Promise(r => state.conflictResolve = r);
    $('conflictOverwriteBtn').classList.remove('hidden');
    if (action === 'rename') {
      $('filename_template').value = d.suggested_template;
      switchTab('download');
      $('filename_template').focus();
    }
    return;
  }
  const choice = await resolveJobConflict(d);
  if (choice === 'resume') return retryJob(d.owner_job_id);
  if (choice === 'show_job') {
    await refreshLogs();
    switchTab('logs');
    document.querySelector(`[data-job="${d.owner_job_id}"]`)?.scrollIntoView();
    return;
  }
  if ((d.actions || []).includes('rename')) {
    switchTab('download');
    $('filename_template').focus();
  }
}

async function retryJob(id) {
  const d = await invoke('RetryDownload', id);
  if (d.job_conflict) return handleJobConflict(d.job_conflict);
  if (!d.success) throw new Error(d.message || 'Повтор недоступен');
  await refreshLogs();
  switchTab('logs');
}

async function performDownload(cp = 'ask', rp = 'ask') {
  const d = await invoke('StartDownload', downloadRequest(cp, rp));
  if (d.job_conflict) return handleJobConflict(d.job_conflict);
  if (d.conflict) {
    $('conflictPath').textContent = d.path;
    openModal('conflictModal');
    const choice = await new Promise(r => state.conflictResolve = r);
    if (choice === 'cancel') return;
    if (choice === 'rename') $('filename_template').value = d.suggested_template;
    return performDownload(choice, 'continue');
  }
  showMessage('Загрузка добавлена. Можно запустить следующую.');
  await refreshLogs();
  switchTab('logs');
}

async function startDownload() {
  const e = validate();
  if (e) return showMessage(e, 'error');
  await saveConfig(false);
  await performDownload();
}

function renderJobs(d) {
  state.jobs = d.jobs || [];
  $('jobsList').innerHTML = state.jobs.length ? state.jobs.map(j => {
    const pct = j.progress == null ? 'размер неизвестен' : `${j.progress.toFixed(1)}%`;
    const retry = j.status === 'retry_wait' ? `Повтор запланирован: ${esc(j.next_retry_at)} · попытка ${j.attempt} из ${j.max_restarts + 1}` : '';
    const actions = `${['queued', 'preparing', 'downloading', 'retry_wait', 'postprocessing'].includes(j.status) ? `<button class="danger small" data-stop-job="${j.id}">Остановить</button>` : ''}${(['retry_wait', 'error', 'interrupted', 'stopped'].includes(j.status) && (!j.worker_active || j.status === 'retry_wait')) ? `<button class="small" data-retry-job="${j.id}">${j.status === 'stopped' ? 'Продолжить' : 'Повторить сейчас'}</button>` : ''}<button class="small" data-log-job="${j.id}">Лог</button>`;
    return `<article class="job-card" data-job="${j.id}"><div><strong>${esc(j.filename || j.url)}</strong><span class="job-status">${esc(j.stage)} · ${pct}${j.speed ? ` · ${bytes(j.speed)}/с` : ''}</span></div><progress max="100" value="${j.progress || 0}"></progress><div class="job-error">${esc(j.reason || retry)}</div><div class="job-meta">попытка ${j.attempt}/${j.max_restarts + 1} ${actions}</div></article>`;
  }).join('') : '<p>Загрузок пока нет.</p>';
  $('statusBadge').textContent = d.running_count ? `Активных заданий: ${d.running_count}` : 'Нет активных заданий';
  const latest = state.jobs.filter(j => j.status === 'success' && j.result?.file).sort((a, b) => (b.completed_at || '').localeCompare(a.completed_at || ''))[0];
  if (latest) renderResult(latest.result);
  updateControls();
}

async function refreshLogs() {
  renderJobs(await invoke('GetJobs'));
}

async function showJobLog(id, reset = true) {
  if (reset) {
    state.selectedLogJob = id;
    state.logOffset = 0;
    $('logOutput').textContent = '';
  }
  const job = state.jobs.find(j => j.id === id);
  if (job) $('commandLine').value = job.command || '';
  const d = await invoke('GetJobLog', id, 500, state.logOffset);
  if (job) {
    $('selectedLogMeta').textContent = `${job.filename || job.url} · попытка ${job.attempt} · последнее сообщение ${d.last_message_at || job.last_message_at || 'нет'}`;
  }
  if (d.lines && d.lines.length) {
    $('logOutput').textContent += (state.logOffset ? '\n' : '') + d.lines.join('\n');
    state.logOffset = d.next_offset;
    if (state.followLog) $('logOutput').scrollTop = $('logOutput').scrollHeight;
  }
  clearTimeout(state.logTimer);
  state.logTimer = setTimeout(() => state.selectedLogJob && showJobLog(state.selectedLogJob, false).catch(() => {}), 1000);
}

function resultHtml(r) {
  return `<dt>Файл</dt><dd>${esc(r.file)}</dd><dt>Папка</dt><dd>${esc(r.folder)}</dd><dt>Размер</dt><dd>${bytes(r.size)}</dd><dt>Статус</dt><dd>${esc(r.status)}</dd>`;
}

function renderResult(r) {
  state.lastResult = r;
  $('resultInfo').innerHTML = resultHtml(r);
  $('openFileBtn').disabled = false;
  $('openFolderBtn').disabled = false;
  updateControls();
}

function openResultModal() {
  const r = state.lastResult;
  if (!r) return;
  $('resultModalInfo').innerHTML = resultHtml(r);
  $('resultModalPreview').innerHTML = r.preview_type
    ? `<${r.preview_type} controls src="${esc(r.preview_url)}"></${r.preview_type}>`
    : '<p>Предпросмотр недоступен.</p>';
  const mediaEl = $('resultModalPreview').querySelector('video,audio');
  if (mediaEl) {
    const savedVol = parseFloat(localStorage.getItem('ytm_volume'));
    if (Number.isFinite(savedVol) && savedVol >= 0 && savedVol <= 1) {
      mediaEl.volume = savedVol;
    }
    mediaEl.addEventListener('volumechange', () => {
      localStorage.setItem('ytm_volume', String(mediaEl.volume));
    });
  }
  openModal('resultModal');
}

async function loadHistory() {
  const d = await invoke('GetHistory');
  const items = d.history || [];
  $('historyBody').dataset.items = JSON.stringify(items);
  $('historyBody').innerHTML = items.map((h, i) =>
    `<tr><td>${esc(h.datetime)}</td><td>${esc(h.url)}</td><td>${esc(h.output_file)}</td><td>${esc(h.mode)}</td><td>${esc(h.format)}</td><td>${esc(h.status)}</td><td><button data-repeat="${i}">Повторить</button></td></tr>`
  ).join('');
}

function setupTooltips() {
  const tip = $('tooltip');
  let active = null;
  const hide = () => {
    tip.classList.add('hidden');
    if (active) active.removeAttribute('aria-describedby');
    active = null;
  };
  const show = button => {
    active = button;
    tip.textContent = button.dataset.help;
    tip.id = 'tooltip';
    button.setAttribute('aria-describedby', 'tooltip');
    tip.classList.remove('hidden');
    const r = button.getBoundingClientRect(), t = tip.getBoundingClientRect();
    tip.style.left = `${Math.max(8, Math.min(innerWidth - t.width - 8, r.left + r.width / 2 - t.width / 2))}px`;
    tip.style.top = `${Math.max(8, Math.min(innerHeight - t.height - 8, r.bottom + 8))}px`;
  };
  document.querySelectorAll('[data-help]').forEach(button => {
    button.setAttribute('aria-label', 'Показать подсказку');
    button.addEventListener('pointerenter', () => show(button));
    button.addEventListener('pointerleave', hide);
    button.addEventListener('focus', () => show(button));
    button.addEventListener('blur', hide);
    button.addEventListener('click', event => {
      event.preventDefault();
      event.stopPropagation();
      show(button);
    });
  });
  document.addEventListener('keydown', event => { if (event.key === 'Escape') hide(); });
}

function setup() {
  setupTooltips();
  document.querySelectorAll('.tab').forEach(x => x.onclick = () => switchTab(x.dataset.tab));

  document.addEventListener('click', e => {
    const link = e.target.closest('a[href^="http"]');
    if (link) {
      e.preventDefault();
      invoke('OpenExternalURL', link.href).catch(() => {});
    }
  });

  fields.forEach(id => $(id)?.addEventListener('input', () => {
    if (['url', 'proxy_enabled', 'proxy', 'cookies_enabled', 'cookies_file', 'impersonate_enabled', 'impersonate_target', 'deno_enabled', 'extra_args'].includes(id)) {
      $('selected_format').value = '';
      state.formats = [];
      state.formatsKey = '';
      state.selection = FormatLogic.empty();
      state.tempAudio = state.tempVideo = '';
      state.formatRequestId++;
      $('formatsLoading').classList.add('hidden');
      $('formatsContent').classList.add('hidden');
    }
    estimate();
    updateControls();
  }));

  document.querySelectorAll('[name=download_mode]').forEach(x => x.onchange = () => {
    $('selected_format').value = '';
    state.selection = FormatLogic.empty();
    state.tempAudio = state.tempVideo = '';
    $('formatFieldMirror').value = '';
    estimate();
    updateControls();
  });

  $('browseDownloadDirBtn').onclick = async () => {
    try {
      const selected = await invoke('SelectDownloadDir', $('download_dir').value);
      if (selected) {
        $('download_dir').value = selected;
        updateControls();
      }
    } catch (err) {
      showMessage(err.message, 'error');
    }
  };

  $('browseCookiesBtn').onclick = async () => {
    try {
      const selected = await invoke('SelectCookiesFile', $('cookies_file').value);
      if (selected) {
        $('cookies_file').value = selected;
        $('cookies_file').dispatchEvent(new Event('input'));
      }
    } catch (err) {
      showMessage(err.message, 'error');
    }
  };

  $('saveConfigBtn').onclick = () => saveConfig().catch(err => showMessage(err.message, 'error'));
  $('formatsBtn').onclick = () => requestFormats().catch(err => showMessage(err.message, 'error'));
  $('estimateSizeBtn').onclick = () => requestFormats(true).catch(err => showMessage(err.message, 'error'));
  $('chooseCachedFormatsBtn').onclick = () => { prepareFormats(); showFormats(state.formatsCache.get(cacheKey()), true); };
  $('downloadBtn').onclick = () => startDownload().catch(e => showMessage(e.message, 'error'));
  $('stopBtn').onclick = () => invoke('StopDownload', '').then(refreshLogs).catch(e => showMessage(e.message, 'error'));

  $('jobsList').onclick = e => {
    const stop = e.target.closest('[data-stop-job]');
    const retry = e.target.closest('[data-retry-job]');
    const log = e.target.closest('[data-log-job]');
    if (stop) invoke('StopDownload', stop.dataset.stopJob).then(refreshLogs).catch(err => showMessage(err.message, 'error'));
    if (retry) retryJob(retry.dataset.retryJob).catch(err => showMessage(err.message, 'error'));
    if (log) showJobLog(log.dataset.logJob).catch(err => showMessage(err.message, 'error'));
  };

  $('formatsBody').onclick = e => {
    const b = e.target.closest('[data-format-index]');
    if (b) chooseFormat(currentFormats()[+b.dataset.formatIndex]);
  };

  $('useFormatBtn').onclick = () => {
    restoreFormats();
    $('selected_format').value = FormatLogic.expression(state.selection);
    setMode('manual');
    estimate();
    closeModal('formatsModal');
  };

  $('formatFieldMirror').oninput = restoreFormats;
  $('toastClose').onclick = hideMessage;
  $('toastResultBtn').onclick = openResultModal;
  $('toast').onmouseenter = () => clearTimeout(state.toastTimer);
  $('toast').onmouseleave = () => showMessage($('toastText').textContent, $('toast').classList.contains('error') ? 'error' : 'ok', { resultAction: !$('toastResultBtn').classList.contains('hidden') });
  document.addEventListener('click', e => { if (!$('toast').classList.contains('hidden') && !e.target.closest('#toast')) hideMessage(); });

  document.querySelectorAll('[data-close-modal]').forEach(x => x.onclick = () => closeModal(x.dataset.closeModal));
  $('closeFormatsModal').onclick = () => closeModal('formatsModal');
  $('closeResultModal').onclick = () => closeModal('resultModal');
  $('showResultBtn').onclick = $('previewResultBtn').onclick = openResultModal;

  [['openFileBtn', 'OpenFile', 'file'], ['openFolderBtn', 'OpenFolder', 'folder'], ['modalOpenFileBtn', 'OpenFile', 'file'], ['modalOpenFolderBtn', 'OpenFolder', 'folder']].forEach(([id, method, key]) => {
    $(id).onclick = () => state.lastResult && invoke(method, state.lastResult[key]).catch(err => showMessage(err.message, 'error'));
  });

  $('logOutput').onscroll = () => {
    state.followLog = $('logOutput').scrollHeight - $('logOutput').scrollTop - $('logOutput').clientHeight < 24;
  };
  $('copyCommandBtn').onclick = () => navigator.clipboard.writeText($('commandLine').value);
  $('copyLogBtn').onclick = () => navigator.clipboard.writeText($('logOutput').textContent);
  $('clearLogBtn').onclick = () => invoke('ClearLogs').then(() => { $('logOutput').textContent = ''; return refreshLogs(); });
  $('refreshEnvBtn').onclick = () => refreshEnvironment().catch(err => showMessage(err.message, 'error'));

  document.querySelectorAll('[data-tool]').forEach(b => b.onclick = async () => {
    try {
      const d = await invoke('RunTool', b.dataset.tool);
      $('toolOutput').textContent = d.output || '';
      showMessage(d.success ? 'Команда выполнена' : 'Команда завершилась с ошибкой', d.success ? 'ok' : 'error');
    } catch (err) {
      showMessage(err.message, 'error');
    }
  });

  $('clearHistoryBtn').onclick = () => invoke('ClearHistory').then(loadHistory).catch(err => showMessage(err.message, 'error'));
  $('historyBody').onclick = e => {
    if (e.target.dataset.repeat === undefined) return;
    const h = JSON.parse($('historyBody').dataset.items)[+e.target.dataset.repeat];
    const snapshot = h.request_snapshot || {};
    fields.forEach(id => {
      const el = $(id);
      if (!el || snapshot[id] === undefined) return;
      if (el.type === 'checkbox') el.checked = Boolean(snapshot[id]);
      else el.value = snapshot[id];
    });
    $('url').value = snapshot.url || h.url;
    $('download_dir').value = snapshot.download_dir || h.download_dir;
    $('filename_template').value = snapshot.filename_template || h.filename_template || '';
    setMode(snapshot.download_mode || h.mode);
    updateControls();
    switchTab('download');
  };

  [['conflictRenameBtn', 'rename'], ['conflictOverwriteBtn', 'overwrite'], ['conflictCancelBtn', 'cancel']].forEach(([id, v]) => {
    $(id).onclick = () => { closeModal('conflictModal'); state.conflictResolve?.(v); };
  });

  $('resumeActions').onclick = e => {
    const b = e.target.closest('[data-resume]');
    if (b) {
      closeModal('resumeModal');
      state.conflictResolve?.(b.dataset.resume);
    }
  };
}

function subscribeEvents() {
  if (!window.runtime?.EventsOn) return;
  window.runtime.EventsOn('job', payload => {
    if (!payload || !payload.job) return;
    const idx = state.jobs.findIndex(j => j.id === payload.job.id);
    if (idx >= 0) state.jobs[idx] = payload.job;
    else state.jobs.unshift(payload.job);
    const activeCount = state.jobs.filter(j => j.worker_active || ['queued', 'preparing', 'downloading', 'retry_wait', 'postprocessing'].includes(j.status)).length;
    renderJobs({ jobs: state.jobs, running_count: activeCount });
    if (payload.job.status === 'success' && payload.message !== 'progress') {
      showMessage('Загрузка завершена', 'ok', { resultAction: true });
      loadHistory().catch(() => {});
    } else if (['error', 'stopped'].includes(payload.job.status) && !payload.job.worker_active) {
      loadHistory().catch(() => {});
    }
  });
}

(async () => {
  setup();
  subscribeEvents();
  await loadConfig();
  await loadTargets();
  await refreshEnvironment();
  await refreshLogs();
  await loadHistory();
})().catch(e => showMessage(e.message, 'error'));
