const $ = id => document.getElementById(id);

const ACTIVE_STATUSES = ['queued', 'preparing', 'downloading', 'retry_wait', 'postprocessing'];
const MAX_HEADER_BARS = 15;
const JOB_COLORS = [
  '#3b82f6', '#10b981', '#f59e0b', '#ef4444', '#8b5cf6',
  '#06b6d4', '#f97316', '#84cc16', '#ec4899', '#14b8a6',
  '#6366f1', '#eab308', '#d946ef', '#0ea5e9', '#fb7185'
];

const state = {
  formats: [],
  formatsCache: new Map(),
  tempVideo: '',
  tempAudio: '',
  lastResult: null,
  availableResults: [],
  jobs: [],
  jobColorMap: new Map(),
  nextColorIdx: 0,
  conflictResolve: null,
  toastTimer: null,
  formatsKey: '',
  selection: FormatLogic.empty(),
  formatRequestId: 0,
  selectedLogJob: '',
  logOffset: 0,
  followLog: true,
  logTimer: null,
  sectionTimeUnit: 'minutes',
  sectionShowMillis: false,
  runningTool: '',
  saveDebounceTimer: null
};

const fields = [
  'url', 'download_dir', 'filename_template', 'proxy_enabled', 'proxy',
  'proxy_auth_enabled', 'proxy_username', 'proxy_password',
  'cookies_enabled', 'cookies_file', 'section_enabled', 'section_keyframe_fix',
  'section_start', 'section_end', 'impersonate_enabled', 'impersonate_target',
  'deno_enabled', 'audio_format', 'selected_format', 'extra_args',
  'resume_downloads', 'auto_retry', 'max_restarts', 'socket_timeout',
  'http_chunk_size', 'max_concurrent'
];

const t = (key, params) => I18n.t(key, params);
const esc = v => String(v ?? '').replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));

function bytes(n) {
  if (!n) return t('units.unknown');
  let i = 0;
  const u = [t('units.b'), t('units.kib'), t('units.mib'), t('units.gib')];
  while (n >= 1024 && i < 3) { n /= 1024; i++; }
  return `${n.toFixed(i ? 1 : 0)} ${u[i]}`;
}

function getJobColor(jobId) {
  if (!state.jobColorMap.has(jobId)) {
    state.jobColorMap.set(jobId, JOB_COLORS[state.nextColorIdx % JOB_COLORS.length]);
    state.nextColorIdx++;
  }
  return state.jobColorMap.get(jobId);
}

async function invoke(method, ...args) {
  const api = window.go?.main?.App;
  if (!api || typeof api[method] !== 'function') {
    throw new Error(t('messages.bridge_not_ready'));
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
    setTimeout(hideMessage, 500);
  }, 8500);
}

function hideMessage() {
  clearTimeout(state.toastTimer);
  $('toast').className = 'toast hidden';
}

function switchTab(name) {
  document.querySelectorAll('.tab').forEach(x => x.classList.toggle('active', x.dataset.tab === name));
  document.querySelectorAll('.panel').forEach(x => x.classList.toggle('active', x.id === name));
  if (name === 'result') {
    loadAvailableResults().catch(() => {});
  } else if (name === 'history') {
    loadHistory().catch(() => {});
  }
}

function mode() {
  return document.querySelector('[name=download_mode]:checked')?.value || 'video';
}

function setMode(v) {
  const el = document.querySelector(`[name=download_mode][value="${v}"]`);
  if (el) el.checked = true;
  updateControls();
}

/* ==================== Smart Segmented Time Picker ==================== */

function parseTimeString(str) {
  const clean = String(str || '').trim();
  if (!clean) return { h: 0, m: 0, s: 0, ms: 0 };
  const [main, frac = ''] = clean.split('.');
  const ms = frac ? Math.min(999, parseInt(frac.padEnd(3, '0').slice(0, 3), 10) || 0) : 0;
  const parts = main.split(':').map(p => parseInt(p, 10) || 0);
  let h = 0, m = 0, s = 0;
  if (parts.length === 3) [h, m, s] = parts;
  else if (parts.length === 2) [m, s] = parts;
  else if (parts.length === 1) [s] = parts;
  return {
    h: Math.max(0, Math.min(99, h)),
    m: Math.max(0, Math.min(59, m)),
    s: Math.max(0, Math.min(59, s)),
    ms: Math.max(0, Math.min(999, ms))
  };
}

function formatCanonicalTime(parts) {
  const hh = state.sectionTimeUnit === 'hours' ? String(parts.h).padStart(2, '0') : '00';
  const mm = state.sectionTimeUnit === 'seconds' ? '00' : String(parts.m).padStart(2, '0');
  const ss = String(parts.s).padStart(2, '0');
  if (state.sectionShowMillis) {
    return `${hh}:${mm}:${ss}.${String(parts.ms).padStart(3, '0')}`;
  }
  return `${hh}:${mm}:${ss}`;
}

function timeStringToSeconds(str) {
  const p = parseTimeString(str);
  return p.h * 3600 + p.m * 60 + p.s + p.ms / 1000;
}

function getAllVisibleTimeSegments() {
  return Array.from(document.querySelectorAll('.time-group .time-seg')).filter(el => !el.classList.contains('hidden') && !el.disabled);
}

function readGroupTime(group) {
  const getVal = part => parseInt(group.querySelector(`[data-part="${part}"]`)?.value, 10) || 0;
  return {
    h: Math.max(0, Math.min(99, getVal('h'))),
    m: Math.max(0, Math.min(59, getVal('m'))),
    s: Math.max(0, Math.min(59, getVal('s'))),
    ms: Math.max(0, Math.min(999, getVal('ms')))
  };
}

function writeGroupTime(targetId, str) {
  const group = document.querySelector(`.time-group[data-time-target="${targetId}"]`);
  if (!group) return;
  const p = parseTimeString(str);
  const setVal = (part, val, len) => {
    const el = group.querySelector(`[data-part="${part}"]`);
    if (el) el.value = String(val).padStart(len, '0');
  };
  setVal('h', p.h, 2);
  setVal('m', p.m, 2);
  setVal('s', p.s, 2);
  setVal('ms', p.ms, 3);
  $(targetId).value = formatCanonicalTime(p);
}

function syncHiddenTime(group) {
  const targetId = group.dataset.timeTarget;
  const p = readGroupTime(group);
  $(targetId).value = formatCanonicalTime(p);
  estimate();
}

function applyTimeUnitUI() {
  const unit = state.sectionTimeUnit;
  const showMs = state.sectionShowMillis;
  document.querySelectorAll('[data-time-unit]').forEach(btn => {
    btn.classList.toggle('active', btn.dataset.timeUnit === unit);
  });
  $('toggleMillisBtn').classList.toggle('active', showMs);

  document.querySelectorAll('.time-group').forEach(group => {
    const showH = unit === 'hours';
    const showM = unit === 'hours' || unit === 'minutes';
    group.querySelector('[data-part="h"]').classList.toggle('hidden', !showH);
    group.querySelector('[data-sep="h"]').classList.toggle('hidden', !showH);
    group.querySelector('[data-part="m"]').classList.toggle('hidden', !showM);
    group.querySelector('[data-sep="m"]').classList.toggle('hidden', !showM);
    group.querySelector('[data-part="ms"]').classList.toggle('hidden', !showMs);
    group.querySelector('[data-sep="ms"]').classList.toggle('hidden', !showMs);
    syncHiddenTime(group);
  });
}

function setupTimeInputs() {
  document.querySelectorAll('[data-time-unit]').forEach(btn => {
    btn.onclick = () => {
      state.sectionTimeUnit = btn.dataset.timeUnit;
      applyTimeUnitUI();
      scheduleAutoSave();
    };
  });

  $('toggleMillisBtn').onclick = () => {
    state.sectionShowMillis = !state.sectionShowMillis;
    applyTimeUnitUI();
    scheduleAutoSave();
  };

  document.querySelectorAll('.time-group').forEach(group => {
    group.querySelectorAll('.time-seg').forEach(seg => {
      const part = seg.dataset.part;
      const maxLen = part === 'ms' ? 3 : 2;
      const maxVal = part === 'ms' ? 999 : (part === 'h' ? 99 : 59);

      const clampAndPad = () => {
        const raw = seg.value.replace(/\D/g, '');
        const num = Math.max(0, Math.min(maxVal, parseInt(raw, 10) || 0));
        seg.value = String(num).padStart(maxLen, '0');
        syncHiddenTime(group);
      };

      const moveFocus = delta => {
        const all = getAllVisibleTimeSegments();
        const idx = all.indexOf(seg);
        const next = all[idx + delta];
        if (next) {
          next.focus();
          next.select();
        }
      };

      seg.addEventListener('focus', () => {
        requestAnimationFrame(() => seg.select());
      });

      seg.addEventListener('blur', clampAndPad);

      seg.addEventListener('input', () => {
        const digits = seg.value.replace(/\D/g, '').slice(0, maxLen);
        seg.value = digits;
        syncHiddenTime(group);
        if (digits.length === maxLen) {
          const num = parseInt(digits, 10) || 0;
          if (num > maxVal) seg.value = String(maxVal).padStart(maxLen, '0');
          syncHiddenTime(group);
          moveFocus(1);
        }
      });

      seg.addEventListener('keydown', e => {
        if (e.key === ':' || e.key === '.' || e.key === ',' || e.key === ' ') {
          e.preventDefault();
          clampAndPad();
          moveFocus(1);
          return;
        }
        if (e.key === 'Backspace' && (seg.value === '' || (seg.selectionStart === 0 && seg.selectionEnd === 0))) {
          e.preventDefault();
          moveFocus(-1);
          return;
        }
        if (e.key === 'ArrowLeft' && seg.selectionStart === 0 && seg.selectionEnd === 0) {
          e.preventDefault();
          moveFocus(-1);
          return;
        }
        if (e.key === 'ArrowRight' && seg.selectionStart === seg.value.length && seg.selectionEnd === seg.value.length) {
          e.preventDefault();
          moveFocus(1);
          return;
        }
        if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
          e.preventDefault();
          const cur = parseInt(seg.value, 10) || 0;
          const step = e.key === 'ArrowUp' ? 1 : -1;
          const next = (cur + step + (maxVal + 1)) % (maxVal + 1);
          seg.value = String(next).padStart(maxLen, '0');
          seg.select();
          syncHiddenTime(group);
        }
      });

      seg.addEventListener('paste', e => {
        const text = (e.clipboardData || window.clipboardData)?.getData('text')?.trim();
        if (!text || (!text.includes(':') && !text.includes('-') && !text.includes('.'))) return;
        e.preventDefault();
        if (text.includes('-')) {
          const [sStr, eStr] = text.split('-').map(x => x.trim());
          const sp = parseTimeString(sStr);
          const ep = parseTimeString(eStr);
          if (sp.h > 0 || ep.h > 0) state.sectionTimeUnit = 'hours';
          if (sp.ms > 0 || ep.ms > 0) state.sectionShowMillis = true;
          applyTimeUnitUI();
          writeGroupTime('section_start', sStr);
          writeGroupTime('section_end', eStr);
          estimate();
          return;
        }
        const p = parseTimeString(text);
        if (p.h > 0) state.sectionTimeUnit = 'hours';
        else if (p.m > 0 && state.sectionTimeUnit === 'seconds') state.sectionTimeUnit = 'minutes';
        if (p.ms > 0) state.sectionShowMillis = true;
        applyTimeUnitUI();
        writeGroupTime(group.dataset.timeTarget, text);
        estimate();
      });
    });
  });
}

/* ==================== Config & Requests ==================== */

function collectConfig() {
  const maxConc = parseInt($('max_concurrent').value, 10);
  return {
    schema_version: 2,
    language: I18n.getLanguage(),
    last_url: $('url').value.trim(),
    download_dir: $('download_dir').value.trim() || 'Downloads',
    filename_template: $('filename_template').value.trim(),
    proxy_enabled: $('proxy_enabled').checked,
    proxy: $('proxy').value.trim(),
    proxy_auth_enabled: $('proxy_auth_enabled').checked,
    proxy_username: $('proxy_username').value.trim(),
    proxy_password: $('proxy_password').value,
    cookies_enabled: $('cookies_enabled').checked,
    cookies_file: $('cookies_file').value.trim(),
    section_enabled: $('section_enabled').checked,
    section_keyframe_fix: $('section_keyframe_fix').checked,
    section_start: $('section_start').value || '00:00:00',
    section_end: $('section_end').value || '00:00:00',
    section_time_unit: state.sectionTimeUnit,
    section_show_millis: state.sectionShowMillis,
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
    max_concurrent: Number.isFinite(maxConc) && maxConc >= 1 ? maxConc : 5
  };
}

function scheduleAutoSave() {
  clearTimeout(state.saveDebounceTimer);
  state.saveDebounceTimer = setTimeout(() => {
    invoke('SaveConfig', collectConfig()).catch(() => {});
  }, 350);
}

function formatRequest() {
  const c = collectConfig();
  return {
    url: c.last_url,
    proxy_enabled: c.proxy_enabled,
    proxy: c.proxy,
    proxy_auth_enabled: c.proxy_auth_enabled,
    proxy_username: c.proxy_username,
    proxy_password: c.proxy_password,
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
  if (!c.last_url) return t('messages.url_required');
  if (c.proxy_enabled && !c.proxy) return t('messages.proxy_required');
  if (c.proxy_enabled && c.proxy_auth_enabled && !c.proxy_username) return t('messages.proxy_user_required');
  if (c.cookies_enabled && !c.cookies_file) return t('messages.cookies_required');
  if (!skip && c.download_mode === 'manual' && !c.selected_format) return t('messages.format_required');
  return '';
}

function updateMaxConcurrentWarning() {
  const val = parseInt($('max_concurrent').value, 10) || 5;
  $('maxConcurrentWarning').classList.toggle('hidden', val <= 15);
}

function updateControls() {
  const url = !!$('url').value.trim();
  const running = state.jobs.some(j => j.running || j.worker_active);
  const proxyOn = $('proxy_enabled').checked;
  const proxyAuthOn = proxyOn && $('proxy_auth_enabled').checked;

  $('proxy').disabled = !proxyOn;
  $('proxyAuthToggleWrap').classList.toggle('hidden', !proxyOn);
  $('proxyAuthFields').classList.toggle('hidden', !proxyAuthOn);
  $('proxy_username').disabled = !proxyAuthOn;
  $('proxy_password').disabled = !proxyAuthOn;

  $('cookies_file').disabled = !$('cookies_enabled').checked;
  $('browseCookiesBtn').disabled = !$('cookies_enabled').checked;
  $('impersonate_target').disabled = !$('impersonate_enabled').checked;

  const sectionOn = $('section_enabled').checked;
  $('section_keyframe_fix').disabled = !sectionOn;
  $('sectionControls').classList.toggle('is-disabled', !sectionOn);
  document.querySelectorAll('#sectionControls input, #sectionControls button').forEach(el => {
    el.disabled = !sectionOn;
  });

  $('audio_format').disabled = mode() !== 'audio';
  $('formatsBtn').disabled = !url;
  $('estimateSizeBtn').disabled = !url;
  $('downloadBtn').disabled = !url || (mode() === 'manual' && !$('selected_format').value.trim());
  $('stopBtn').disabled = !running;
  $('chooseCachedFormatsBtn').disabled = !state.formatsCache.has(JSON.stringify(formatRequest()));
  const hasAnyResult = Boolean(state.lastResult?.file || state.availableResults.length);
  $('showResultBtn').disabled = !hasAnyResult;
  updateMaxConcurrentWarning();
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
  state.sectionTimeUnit = c.section_time_unit || 'minutes';
  state.sectionShowMillis = Boolean(c.section_show_millis);
  applyTimeUnitUI();
  writeGroupTime('section_start', c.section_start || '00:00:00');
  writeGroupTime('section_end', c.section_end || '00:00:00');
  setMode(c.download_mode || 'video');

  if (Array.isArray(resp.notices) && resp.notices.length) {
    showMessage(resp.notices[resp.notices.length - 1], 'error');
  }
  return c;
}

async function saveConfig(toast = true) {
  await invoke('SaveConfig', collectConfig());
  if (toast) showMessage(t('messages.config_saved'));
}

/* ==================== Locales & Dynamic Re-rendering ==================== */

function populateLanguageSelects() {
  const locales = I18n.getLocales();
  const optionsHtml = locales.map(l => `<option value="${esc(l.code)}">${esc(l.native_name)}</option>`).join('');
  ['headerLangSelect', 'settingsLangSelect'].forEach(id => {
    const el = $(id);
    if (!el) return;
    el.innerHTML = optionsHtml;
    el.value = I18n.getLanguage();
  });
}

function renderHelpTab() {
  const sections = I18n.raw('help.sections');
  if (!Array.isArray(sections)) return;

  $('helpTocList').innerHTML = sections.map(sec =>
    `<button type="button" class="help-toc-link" data-jump-help="${esc(sec.id)}">${esc(sec.title)}</button>`
  ).join('');

  $('helpSections').innerHTML = sections.map(sec => `
    <article id="${esc(sec.id)}" class="card help-section-card">
      <h3>${esc(sec.title)}</h3>
      ${(sec.items || []).map(item => `
        <div class="help-item">
          <div class="help-item-name">${esc(item.name)}</div>
          <p class="help-item-desc">${esc(item.desc)}</p>
        </div>
      `).join('')}
    </article>
  `).join('');
}

function jumpToHelpSection(sectionId) {
  switchTab('help');
  requestAnimationFrame(() => {
    const target = $(sectionId);
    if (!target) return;
    target.scrollIntoView({ behavior: 'smooth', block: 'start' });
    target.classList.remove('highlight');
    void target.offsetWidth;
    target.classList.add('highlight');
    setTimeout(() => target.classList.remove('highlight'), 1800);
  });
}

function onLanguageChanged() {
  populateLanguageSelects();
  renderHelpTab();
  estimate();
  renderJobs({ jobs: state.jobs, running_count: countActiveJobs(state.jobs) });
  renderAvailableResults();
  renderHistoryTable();
  refreshEnvironment().catch(() => {});
  renderFormats();
  if (!state.runningTool) {
    $('toolStatusText').textContent = t('settings.tool_idle');
  }
}

async function changeLanguage(code) {
  await I18n.setLanguage(code, true);
  scheduleAutoSave();
}

/* ==================== Active Jobs Header Widget ==================== */

function countActiveJobs(jobs) {
  return (jobs || []).filter(j => j.worker_active || ACTIVE_STATUSES.includes(j.status)).length;
}

function renderActiveJobsHeader(jobs) {
  const active = (jobs || []).filter(j => j.worker_active || ACTIVE_STATUSES.includes(j.status));
  const count = active.length;
  const widget = $('activeJobsWidget');
  widget.classList.toggle('has-active', count > 0);

  $('ajText').textContent = count > 0
    ? t('app.active_jobs_count', { count })
    : t('app.active_jobs_none');

  const overflow = Math.max(0, count - MAX_HEADER_BARS);
  const overflowEl = $('ajOverflow');
  overflowEl.classList.toggle('hidden', overflow === 0);
  if (overflow > 0) overflowEl.textContent = t('app.active_jobs_overflow', { count: overflow });

  const barsEl = $('activeJobsBars');
  if (count === 0) {
    barsEl.className = 'aj-bars empty';
    barsEl.innerHTML = '';
    widget.title = t('app.active_jobs_hint');
    return;
  }

  const shown = active.slice(0, MAX_HEADER_BARS);
  const n = shown.length;
  let barHeight = 1;
  let gap = 0;
  if (n === 1) { barHeight = 6; gap = 0; }
  else if (n === 2) { barHeight = 5; gap = 2; }
  else if (n === 3) { barHeight = 4; gap = 1; }
  else if (n <= 5) { barHeight = 3; gap = 1; }
  else if (n <= 8) { barHeight = 2; gap = 1; }
  else { barHeight = 1; gap = 0; }

  barsEl.className = 'aj-bars';
  barsEl.style.gap = `${gap}px`;
  barsEl.innerHTML = shown.map(job => {
    const color = getJobColor(job.id);
    const hasPct = typeof job.progress === 'number' && Number.isFinite(job.progress);
    const pct = hasPct ? Math.max(2, Math.min(100, job.progress)) : 35;
    const fillClass = hasPct ? 'aj-bar-fill' : 'aj-bar-fill indeterminate';
    return `<div class="aj-bar-track" style="height:${barHeight}px"><div class="${fillClass}" style="width:${pct}%;background:${color}"></div></div>`;
  }).join('');

  const summaryLines = shown.slice(0, 6).map(j => {
    const pct = j.progress == null ? '…' : `${j.progress.toFixed(0)}%`;
    return `• ${j.filename || j.url} (${pct})`;
  });
  widget.title = `${t('app.active_jobs_hint')}\n${summaryLines.join('\n')}`;
}

/* ==================== Targets & Environment ==================== */

async function loadTargets() {
  const d = await invoke('GetImpersonateTargets');
  const s = $('impersonate_target');
  const v = s.value;
  s.innerHTML = `<option value="">${esc(t('home.impersonate_select'))}</option>` +
    (d.targets || []).map(x => `<option>${esc(x)}</option>`).join('');
  s.value = v;
}

const componentLinks = {
  yt_dlp: 'https://github.com/yt-dlp/yt-dlp/releases/latest',
  ffmpeg: 'https://www.gyan.dev/ffmpeg/builds/',
  ffprobe: 'https://www.gyan.dev/ffmpeg/builds/',
  deno: 'https://github.com/denoland/deno/releases/latest'
};

async function refreshEnvironment() {
  const e = await invoke('GetEnvironment', true);
  $('environment').innerHTML = Object.entries(e).map(([k, v]) => `
    <div class="env-card">
      <strong>${esc(k)}</strong>${v.optional ? ` <span class="hint-text">(${esc(t('settings.env_optional'))})</span>` : ''}
      <p class="${v.exists ? 'ok' : 'warn'}">${v.exists ? esc(t('settings.env_ok')) : esc(t('settings.env_missing'))}</p>
      <p>${esc(v.path || '')}</p>
      <p>${esc(v.version || v.error || '')}</p>
      ${componentLinks[k] ? `<a href="${componentLinks[k]}" target="_blank" rel="noreferrer">${esc(t('settings.download_page'))}</a>` : ''}
    </div>
  `).join('');
}

/* ==================== Modals & Formats ==================== */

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
  const startSec = timeStringToSeconds($('section_start').value);
  const endSec = timeStringToSeconds($('section_end').value);
  return Math.max(0, endSec - startSec);
}

function estimate() {
  const section = sectionDuration();
  const result = FormatLogic.estimate(currentFormats(), $('selected_format').value, {
    mode: mode(),
    section: section === 0 ? -1 : section,
    sectionStart: timeStringToSeconds($('section_start').value)
  });
  $('estimatedSize').textContent = `${t('home.estimated_size_prefix')} ${FormatLogic.describe(result, bytes, t)}`;
}

function showFormats(d, cached = false) {
  state.formats = d.formats || [];
  state.formatsKey = cacheKey();
  $('rawFormats').textContent = JSON.stringify({ metadata: d.diagnostic || {}, stderr: d.stderr || '' }, null, 2);
  $('formatCommandLine').value = d.command || '';
  $('formatsContent').classList.remove('hidden');
  restoreFormats();
  estimate();
  showMessage(cached ? t('messages.cached_formats_shown') : t('messages.formats_loaded', { count: state.formats.length }));
}

async function requestFormats(sizeOnly = false) {
  const err = validate(true);
  if (err) return showMessage(err, 'error');
  const request = formatRequest();
  const key = JSON.stringify(request);
  const requestId = ++state.formatRequestId;
  if (!sizeOnly) {
    prepareFormats();
    $('formatsLoading').classList.remove('hidden');
    $('formatsContent').classList.add('hidden');
  }
  try {
    const d = await invoke('GetFormats', request);
    if (requestId !== state.formatRequestId || key !== cacheKey()) return;
    if (!d.success) throw new Error(d.error || t('messages.formats_failed'));
    state.formatsCache.set(key, d);
    state.formats = d.formats || [];
    state.formatsKey = key;
    if (sizeOnly) {
      estimate();
      showMessage(t('messages.size_estimated'));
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
  const kindLabels = {
    audio: t('modals.kind_audio'),
    video: t('modals.kind_video'),
    muxed: t('modals.kind_muxed'),
    unknown: t('modals.kind_unknown')
  };
  $('formatsBody').innerHTML = currentFormats().map((f, i) => {
    const label = kindLabels[f.kind] || kindLabels.unknown;
    const size = f.size_bytes == null
      ? t('modals.size_unknown')
      : `${bytes(f.size_bytes)}${f.size_source !== 'exact' ? ' ' + t('modals.size_approx') : ''}`;
    return `<tr>
      <td><button data-format-index="${i}" title="${esc(f.kind_reason)}">${esc(label)}</button></td>
      <td>${esc(f.format_id)}</td>
      <td>${esc(f.extension)}</td>
      <td>${esc([f.resolution, f.fps && f.fps + ' FPS'].filter(Boolean).join(' · '))}</td>
      <td>${esc([f.video, f.audio].filter(x => x && x !== 'none').join(' / '))}</td>
      <td>${esc([f.language, f.audio_name || f.note, f.dynamic_range].filter(Boolean).join(' · '))}</td>
      <td>${esc(f.protocol)}</td>
      <td>${esc(size)}</td>
    </tr>`;
  }).join('');
}

function chooseFormat(item) {
  if (!item) return;
  let role;
  let replace = false;
  if (item.kind === 'unknown') {
    role = prompt(t('modals.prompt_unknown_role'));
    if (!['audio', 'video', 'muxed'].includes(role)) return;
  }
  if ((item.kind === 'audio' || role === 'audio') && state.selection.muxed) {
    replace = confirm(t('modals.confirm_replace_muxed'));
    if (!replace) return;
  }
  state.selection = FormatLogic.choose(state.selection, item, role, replace);
  state.tempVideo = state.selection.muxed || state.selection.video;
  state.tempAudio = state.selection.audio;
  $('formatFieldMirror').value = FormatLogic.expression(state.selection);
  renderFormats();
}

/* ==================== Download & Conflict Handling ==================== */

async function resolveJobConflict(d) {
  $('resumeMessage').textContent = d.message;
  const actions = d.actions || [];
  $('resumeActions').innerHTML =
    (actions.includes('resume') ? `<button data-resume="resume" class="primary">${esc(t('modals.resume_continue'))}</button>` : '') +
    (actions.includes('show_job') ? `<button data-resume="show_job">${esc(t('modals.resume_show'))}</button>` : '') +
    `<button data-resume="cancel">${esc(t('modals.resume_cancel'))}</button>`;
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
  if (!d.success) throw new Error(d.message || t('messages.retry_unavailable'));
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
  showMessage(t('messages.download_added'));
  await refreshLogs();
  switchTab('logs');
}

async function startDownload() {
  const e = validate();
  if (e) return showMessage(e, 'error');
  await saveConfig(false);
  await performDownload();
}

/* ==================== Jobs Rendering ==================== */

function localizedStatus(code) {
  const translated = t(`status.${code}`);
  return translated === `status.${code}` ? code : translated;
}

function renderJobs(d) {
  state.jobs = d.jobs || [];
  renderActiveJobsHeader(state.jobs);

  $('jobsList').innerHTML = state.jobs.length ? state.jobs.map(j => {
    const color = getJobColor(j.id);
    const pct = j.progress == null ? t('jobs.size_unknown') : `${j.progress.toFixed(1)}%`;
    const pctWidth = j.progress == null ? 0 : Math.max(0, Math.min(100, j.progress));
    const retry = j.status === 'retry_wait'
      ? t('jobs.retry_scheduled', { time: j.next_retry_at, current: j.attempt, total: j.max_restarts + 1 })
      : '';
    const isActive = ACTIVE_STATUSES.includes(j.status);
    const canRetry = ['retry_wait', 'error', 'interrupted', 'stopped'].includes(j.status) && (!j.worker_active || j.status === 'retry_wait');
    const actions =
      (isActive ? `<button class="danger small" data-stop-job="${esc(j.id)}">${esc(t('jobs.stop'))}</button>` : '') +
      (canRetry ? `<button class="small" data-retry-job="${esc(j.id)}">${esc(j.status === 'stopped' ? t('jobs.continue') : t('jobs.retry_now'))}</button>` : '') +
      `<button class="small" data-log-job="${esc(j.id)}">${esc(t('jobs.log'))}</button>`;
    const stageLabel = localizedStatus(j.stage || j.status);

    return `<article class="job-card" data-job="${esc(j.id)}">
      <div class="job-head">
        <strong class="job-title-wrap">
          <span class="job-color-dot" style="background:${color}"></span>
          <span>${esc(j.filename || j.url)}</span>
        </strong>
        <span class="job-status">${esc(stageLabel)} · ${esc(pct)}${j.speed ? ` · ${esc(bytes(j.speed))}${esc(t('jobs.speed_suffix'))}` : ''}</span>
      </div>
      <div class="job-progress-wrap">
        <div class="job-progress-fill" style="width:${pctWidth}%;background:${color}"></div>
      </div>
      ${(j.reason || retry) ? `<div class="job-error">${esc(j.reason || retry)}</div>` : ''}
      <div class="job-meta">
        <span>${esc(t('jobs.attempt_label', { current: j.attempt, total: j.max_restarts + 1 }))}</span>
        ${actions}
      </div>
    </article>`;
  }).join('') : `<p class="hint-text">${esc(t('jobs.empty'))}</p>`;

  const latest = state.jobs
    .filter(j => j.status === 'success' && j.result?.file)
    .sort((a, b) => (b.completed_at || '').localeCompare(a.completed_at || ''))[0];
  if (latest) state.lastResult = latest.result;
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
    $('selectedLogMeta').textContent = t('jobs.log_meta', {
      name: job.filename || job.url,
      attempt: job.attempt,
      last: d.last_message_at || job.last_message_at || t('jobs.log_meta_none')
    });
  }
  if (d.lines && d.lines.length) {
    $('logOutput').textContent += (state.logOffset ? '\n' : '') + d.lines.join('\n');
    state.logOffset = d.next_offset;
    if (state.followLog) $('logOutput').scrollTop = $('logOutput').scrollHeight;
  }
  clearTimeout(state.logTimer);
  state.logTimer = setTimeout(() => state.selectedLogJob && showJobLog(state.selectedLogJob, false).catch(() => {}), 1000);
}

/* ==================== Results Playlist & Player Modal ==================== */

const VIDEO_SVG = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="2" y="4" width="20" height="16" rx="2"/><polygon points="10,9 16,12 10,15" fill="currentColor" stroke="none"/></svg>`;
const AUDIO_SVG = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M9 18V5l12-2v13"/><circle cx="6" cy="18" r="3"/><circle cx="18" cy="16" r="3"/></svg>`;

function renderAvailableResults() {
  const items = state.availableResults || [];
  $('resultsCount').textContent = t('results.count', { count: items.length });

  if (!items.length) {
    $('resultsPlaylist').innerHTML = `<p class="hint-text">${esc(t('results.empty'))}</p>`;
    updateControls();
    return;
  }

  $('resultsPlaylist').innerHTML = items.map((item, idx) => {
    const thumbContent = item.thumbnail_url
      ? `<img src="${esc(item.thumbnail_url)}" alt="" loading="lazy" data-thumb-fallback="video">`
      : `<div class="playlist-thumb-fallback">${item.is_audio ? AUDIO_SVG : VIDEO_SVG}<span>${esc(item.is_audio ? t('results.audio_badge') : t('results.video_badge'))}</span></div>`;

    return `<article class="playlist-item" data-result-index="${idx}">
      <div class="playlist-thumb" data-play-result="${idx}">
        ${thumbContent}
        <div class="playlist-thumb-overlay"><div class="playlist-play-circle">▶</div></div>
      </div>
      <div class="playlist-info" data-play-result="${idx}">
        <div class="playlist-title" title="${esc(item.file_name)}">${esc(item.file_name)}</div>
        <div class="playlist-folder" title="${esc(item.folder)}">${esc(item.folder)}</div>
        <div class="playlist-meta">
          <span class="meta-pill">${esc(bytes(item.size))}</span>
          ${item.datetime ? `<span class="meta-pill">${esc(item.datetime.replace('T', ' '))}</span>` : ''}
          ${item.format ? `<span class="meta-pill">${esc(item.format)}</span>` : (item.mode ? `<span class="meta-pill">${esc(item.mode)}</span>` : '')}
        </div>
      </div>
      <div class="playlist-actions">
        <button type="button" class="primary small-btn" data-play-result="${idx}">${esc(t('results.play'))}</button>
        <button type="button" class="small-btn" data-open-file="${idx}">${esc(t('results.open_file'))}</button>
        <button type="button" class="small-btn" data-open-folder="${idx}">${esc(t('results.open_folder'))}</button>
      </div>
    </article>`;
  }).join('');

  $('resultsPlaylist').querySelectorAll('img[data-thumb-fallback]').forEach(img => {
    img.addEventListener('error', () => {
      const wrap = img.parentElement;
      if (!wrap) return;
      img.remove();
      const fb = document.createElement('div');
      fb.className = 'playlist-thumb-fallback';
      fb.innerHTML = `${VIDEO_SVG}<span>${esc(t('results.video_badge'))}</span>`;
      wrap.prepend(fb);
    });
  });

  updateControls();
}

async function loadAvailableResults() {
  const resp = await invoke('GetAvailableResults');
  state.availableResults = resp.items || [];
  if (!state.lastResult && state.availableResults.length) {
    state.lastResult = state.availableResults[0];
  }
  renderAvailableResults();
}

function resultModalInfoHtml(r) {
  const rows = [
    [t('results.field_file'), r.file || ''],
    [t('results.field_folder'), r.folder || ''],
    [t('results.field_size'), bytes(r.size)]
  ];
  if (r.datetime) rows.push([t('results.field_date'), r.datetime.replace('T', ' ')]);
  if (r.format || r.mode) rows.push([t('results.field_format'), [r.mode, r.format].filter(Boolean).join(' / ')]);
  return rows.map(([k, v]) => `<dt>${esc(k)}</dt><dd>${esc(v)}</dd>`).join('');
}

function openResultModal(item) {
  const r = item || state.lastResult || state.availableResults[0];
  if (!r || !r.file) return;
  state.lastResult = r;
  $('resultModalInfo').innerHTML = resultModalInfoHtml(r);
  $('resultModalPreview').innerHTML = r.preview_type
    ? `<${r.preview_type} controls autoplay src="${esc(r.preview_url)}"></${r.preview_type}>`
    : `<p class="hint-text">${esc(t('results.no_preview'))}</p>`;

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

/* ==================== History ==================== */

let cachedHistoryItems = [];

function renderHistoryTable() {
  if (!cachedHistoryItems.length) {
    $('historyBody').innerHTML = `<tr><td colspan="7">${esc(t('history.empty'))}</td></tr>`;
    return;
  }
  $('historyBody').innerHTML = cachedHistoryItems.map((h, i) => `
    <tr>
      <td>${esc((h.datetime || '').replace('T', ' '))}</td>
      <td>${esc(h.url)}</td>
      <td>${esc(h.output_file)}</td>
      <td>${esc(h.mode)}</td>
      <td>${esc(h.format)}</td>
      <td>${esc(localizedStatus(h.status))}</td>
      <td><button class="small" data-repeat="${i}">${esc(t('history.repeat'))}</button></td>
    </tr>
  `).join('');
}

async function loadHistory() {
  const d = await invoke('GetHistory');
  cachedHistoryItems = d.history || [];
  renderHistoryTable();
}

/* ==================== Interactive Tooltips -> Help Deep-Link ==================== */

function setupTooltips() {
  const tip = $('tooltip');
  const tipBody = $('tooltipBody');
  const tipLink = $('tooltipHelpLink');
  let activeBtn = null;
  let hideTimer = null;

  const cancelHide = () => clearTimeout(hideTimer);
  const hideNow = () => {
    clearTimeout(hideTimer);
    tip.classList.add('hidden');
    if (activeBtn) activeBtn.removeAttribute('aria-describedby');
    activeBtn = null;
  };
  const scheduleHide = () => {
    clearTimeout(hideTimer);
    hideTimer = setTimeout(hideNow, 240);
  };

  const show = button => {
    cancelHide();
    activeBtn = button;
    const key = button.dataset.helpKey;
    tipBody.textContent = key ? t(key) : (button.dataset.help || '');
    const section = button.dataset.helpSection || '';
    tipLink.classList.toggle('hidden', !section);
    tipLink.dataset.targetSection = section;
    tipLink.textContent = t('app.help_more');

    button.setAttribute('aria-describedby', 'tooltip');
    tip.classList.remove('hidden');
    const r = button.getBoundingClientRect();
    const tr = tip.getBoundingClientRect();
    let left = r.left + r.width / 2 - tr.width / 2;
    left = Math.max(8, Math.min(window.innerWidth - tr.width - 8, left));
    let top = r.bottom + 8;
    if (top + tr.height > window.innerHeight - 8) {
      top = Math.max(8, r.top - tr.height - 8);
    }
    tip.style.left = `${left}px`;
    tip.style.top = `${top}px`;
  };

  tip.addEventListener('pointerenter', cancelHide);
  tip.addEventListener('pointerleave', scheduleHide);
  tipLink.addEventListener('click', e => {
    e.preventDefault();
    e.stopPropagation();
    const section = tipLink.dataset.targetSection;
    hideNow();
    if (section) jumpToHelpSection(section);
  });

  document.querySelectorAll('.help[data-help-key]').forEach(button => {
    button.setAttribute('aria-label', t('app.help_aria'));
    button.addEventListener('pointerenter', () => show(button));
    button.addEventListener('pointerleave', scheduleHide);
    button.addEventListener('focus', () => show(button));
    button.addEventListener('blur', scheduleHide);
    button.addEventListener('click', e => {
      e.preventDefault();
      e.stopPropagation();
      if (activeBtn === button && !tip.classList.contains('hidden')) hideNow();
      else show(button);
    });
  });

  document.addEventListener('click', e => {
    if (!tip.classList.contains('hidden') && !e.target.closest('#tooltip') && !e.target.closest('.help')) {
      hideNow();
    }
  });
  document.addEventListener('keydown', e => { if (e.key === 'Escape') hideNow(); });
}

/* ==================== Settings Tools Live Runner ==================== */

function setToolRunningUI(action, label) {
  state.runningTool = action || '';
  const isRunning = Boolean(action);
  document.querySelectorAll('[data-tool]').forEach(btn => {
    btn.disabled = isRunning;
  });
  const bar = $('toolStatusBar');
  const spinner = $('toolSpinner');
  if (isRunning) {
    bar.className = 'tool-status-bar running';
    spinner.classList.remove('hidden');
    $('toolStatusText').textContent = t('settings.tool_running', { name: label });
  } else {
    spinner.classList.add('hidden');
  }
}

async function runToolAction(btn) {
  if (state.runningTool) return;
  const action = btn.dataset.tool;
  const label = btn.textContent.trim();
  const out = $('toolOutput');
  setToolRunningUI(action, label);
  out.textContent = t('settings.tool_waiting_line') + '\n';

  try {
    const d = await invoke('RunTool', action);
    if (!out.textContent.trim() && d.output) {
      out.textContent = d.output;
    }
    const bar = $('toolStatusBar');
    if (d.success) {
      bar.className = 'tool-status-bar ok';
      $('toolStatusText').textContent = t('settings.tool_done_ok', { name: label });
      showMessage(t('messages.tool_ok'), 'ok');
      if (action === 'yt-dlp-update' || action === 'project-update') {
        refreshEnvironment().catch(() => {});
      }
    } else {
      bar.className = 'tool-status-bar error';
      $('toolStatusText').textContent = t('settings.tool_done_err', { name: label, code: d.return_code });
      showMessage(t('messages.tool_err'), 'error');
    }
  } catch (err) {
    $('toolStatusBar').className = 'tool-status-bar error';
    $('toolStatusText').textContent = `${label}: ${err.message}`;
    out.textContent += `\nERROR: ${err.message}`;
    showMessage(err.message, 'error');
  } finally {
    setToolRunningUI('', '');
  }
}

/* ==================== Event Wiring ==================== */

function setup() {
  setupTooltips();
  setupTimeInputs();

  document.querySelectorAll('.tab').forEach(x => x.onclick = () => switchTab(x.dataset.tab));
  $('activeJobsWidget').onclick = () => switchTab('logs');

  ['headerLangSelect', 'settingsLangSelect'].forEach(id => {
    $(id).addEventListener('change', e => changeLanguage(e.target.value));
  });

  $('max_concurrent').addEventListener('input', () => {
    updateMaxConcurrentWarning();
    scheduleAutoSave();
  });

  $('saveSettingsBtn').onclick = () => saveConfig(true).catch(err => showMessage(err.message, 'error'));

  $('toggleProxyPasswordBtn').onclick = () => {
    const pwd = $('proxy_password');
    pwd.type = pwd.type === 'password' ? 'text' : 'password';
  };

  $('helpTocList').onclick = e => {
    const btn = e.target.closest('[data-jump-help]');
    if (btn) jumpToHelpSection(btn.dataset.jumpHelp);
  };

  document.addEventListener('click', e => {
    const link = e.target.closest('a[href^="http"]');
    if (link) {
      e.preventDefault();
      invoke('OpenExternalURL', link.href).catch(() => {});
    }
  });

  const formatCacheAffecting = new Set([
    'url', 'proxy_enabled', 'proxy', 'proxy_auth_enabled', 'proxy_username', 'proxy_password',
    'cookies_enabled', 'cookies_file', 'impersonate_enabled', 'impersonate_target', 'deno_enabled', 'extra_args'
  ]);

  fields.forEach(id => {
    const el = $(id);
    if (!el) return;
    const handler = () => {
      if (formatCacheAffecting.has(id)) {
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
    };
    el.addEventListener('input', handler);
    if (el.type === 'checkbox' || el.tagName === 'SELECT') {
      el.addEventListener('change', handler);
    }
  });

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

  $('saveConfigBtn').onclick = () => saveConfig(true).catch(err => showMessage(err.message, 'error'));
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

  $('refreshResultsBtn').onclick = () => loadAvailableResults().catch(err => showMessage(err.message, 'error'));
  $('resultsPlaylist').onclick = e => {
    const openFile = e.target.closest('[data-open-file]');
    if (openFile) {
      const item = state.availableResults[+openFile.dataset.openFile];
      if (item) invoke('OpenFile', item.file).catch(err => showMessage(err.message, 'error'));
      return;
    }
    const openFolder = e.target.closest('[data-open-folder]');
    if (openFolder) {
      const item = state.availableResults[+openFolder.dataset.openFolder];
      if (item) invoke('OpenFolder', item.folder).catch(err => showMessage(err.message, 'error'));
      return;
    }
    const play = e.target.closest('[data-play-result]');
    if (play) {
      const item = state.availableResults[+play.dataset.playResult];
      if (item) openResultModal(item);
    }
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
  $('toastResultBtn').onclick = () => openResultModal(state.lastResult);
  $('toast').onmouseenter = () => clearTimeout(state.toastTimer);
  $('toast').onmouseleave = () => showMessage($('toastText').textContent, $('toast').classList.contains('error') ? 'error' : 'ok', { resultAction: !$('toastResultBtn').classList.contains('hidden') });
  document.addEventListener('click', e => { if (!$('toast').classList.contains('hidden') && !e.target.closest('#toast')) hideMessage(); });

  document.querySelectorAll('[data-close-modal]').forEach(x => x.onclick = () => closeModal(x.dataset.closeModal));
  $('closeFormatsModal').onclick = () => closeModal('formatsModal');
  $('closeResultModal').onclick = () => closeModal('resultModal');
  $('showResultBtn').onclick = () => openResultModal(state.lastResult || state.availableResults[0]);

  $('modalOpenFileBtn').onclick = () => state.lastResult && invoke('OpenFile', state.lastResult.file).catch(err => showMessage(err.message, 'error'));
  $('modalOpenFolderBtn').onclick = () => state.lastResult && invoke('OpenFolder', state.lastResult.folder).catch(err => showMessage(err.message, 'error'));

  $('logOutput').onscroll = () => {
    state.followLog = $('logOutput').scrollHeight - $('logOutput').scrollTop - $('logOutput').clientHeight < 24;
  };
  $('copyCommandBtn').onclick = () => navigator.clipboard.writeText($('commandLine').value).then(() => showMessage(t('messages.copied')));
  $('copyLogBtn').onclick = () => navigator.clipboard.writeText($('logOutput').textContent).then(() => showMessage(t('messages.copied')));
  $('clearLogBtn').onclick = () => invoke('ClearLogs').then(() => { $('logOutput').textContent = ''; return refreshLogs(); });
  $('refreshEnvBtn').onclick = () => refreshEnvironment().catch(err => showMessage(err.message, 'error'));

  document.querySelectorAll('[data-tool]').forEach(btn => {
    btn.onclick = () => runToolAction(btn);
  });

  $('clearHistoryBtn').onclick = () => invoke('ClearHistory').then(() => Promise.all([loadHistory(), loadAvailableResults()])).catch(err => showMessage(err.message, 'error'));
  $('historyBody').onclick = e => {
    if (e.target.dataset.repeat === undefined) return;
    const h = cachedHistoryItems[+e.target.dataset.repeat];
    if (!h) return;
    const snapshot = h.request_snapshot || {};
    fields.forEach(id => {
      const el = $(id);
      if (!el || snapshot[id] === undefined) return;
      if (el.type === 'checkbox') el.checked = Boolean(snapshot[id]);
      else el.value = snapshot[id];
    });
    if (snapshot.section_time_unit) state.sectionTimeUnit = snapshot.section_time_unit;
    if (snapshot.section_show_millis !== undefined) state.sectionShowMillis = Boolean(snapshot.section_show_millis);
    applyTimeUnitUI();
    writeGroupTime('section_start', snapshot.section_start || '00:00:00');
    writeGroupTime('section_end', snapshot.section_end || '00:00:00');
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
    renderJobs({ jobs: state.jobs, running_count: countActiveJobs(state.jobs) });
    if (payload.job.status === 'success' && payload.message !== 'progress') {
      showMessage(t('messages.download_finished'), 'ok', { resultAction: true });
      loadHistory().catch(() => {});
      loadAvailableResults().catch(() => {});
    } else if (['error', 'stopped'].includes(payload.job.status) && !payload.job.worker_active) {
      loadHistory().catch(() => {});
    }
  });

  window.runtime.EventsOn('tool_log', payload => {
    if (!payload) return;
    const out = $('toolOutput');
    if (payload.stage === 'start') {
      out.textContent = t('settings.tool_starting_line', { cmd: payload.command || '' }) + '\n';
    } else if (payload.stage === 'line' && payload.line) {
      out.textContent += payload.line + '\n';
      out.scrollTop = out.scrollHeight;
    }
  });
}

(async () => {
  I18n.onChange(onLanguageChanged);
  const [locales, cfg] = await Promise.all([
    invoke('GetAvailableLocales').catch(() => [{ code: 'ru', name: 'Russian', native_name: 'Русский' }]),
    loadConfig()
  ]);
  await I18n.init(cfg.language || 'ru', locales);
  populateLanguageSelects();
  renderHelpTab();
  setup();
  subscribeEvents();
  estimate();
  await Promise.all([
    loadTargets(),
    refreshEnvironment(),
    refreshLogs(),
    loadHistory(),
    loadAvailableResults()
  ]);
})().catch(e => showMessage(e.message, 'error'));
