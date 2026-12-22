const $ = id => document.getElementById(id);

const ACTIVE_STATUSES = ['queued', 'preparing', 'downloading', 'retry_wait', 'postprocessing'];
const MAX_HEADER_BARS = 15;
const JOB_COLORS = [
  '#3b82f6', '#10b981', '#f59e0b', '#ef4444', '#8b5cf6',
  '#06b6d4', '#f97316', '#84cc16', '#ec4899', '#14b8a6',
  '#6366f1', '#eab308', '#d946ef', '#0ea5e9', '#fb7185'
];

const TOOL_DOWNLOAD_URLS = {
  yt_dlp: 'https://github.com/yt-dlp/yt-dlp/releases/latest',
  ffmpeg: 'https://www.gyan.dev/ffmpeg/builds/',
  ffprobe: 'https://www.gyan.dev/ffmpeg/builds/',
  deno: 'https://github.com/denoland/deno/releases/latest'
};

const state = {
  formats: [],
  formatsCache: new Map(), // keyed strictly by normalized URL
  lastUrl: '',
  tempVideo: '',
  tempAudio: '',
  lastResult: null,
  availableResults: [],
  jobs: [],
  jobColorMap: new Map(),
  nextColorIdx: 0,
  conflictResolve: null,
  confirmResolve: null,
  toastTimer: null,
  formatsKey: '',
  selection: FormatLogic.empty(),
  formatRequestId: 0,
  selectedLogJob: '',
  logOffset: 0,
  logRequestSeq: 0,
  followLog: true,
  logTimer: null,
  sectionTimeUnit: 'minutes',
  sectionShowMillis: false,
  runningTool: '',
  saveDebounceTimer: null,
  toolPaths: { yt_dlp_path: '', ffmpeg_path: '', ffprobe_path: '', deno_path: '' },
  toolSetupKind: '',
  urlMissingPrompted: false,
  trimItem: null,
  trimDuration: 0,
  trimStart: 0,
  trimEnd: 0,
  trimBusy: false,
  latestReleaseUrl: '',
  theme: 'light',
  updateInfo: null,
  updateInProgress: false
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

function formatSpeed(bps) {
  if (bps == null || !Number.isFinite(bps) || bps < 0) return '';
  if (bps === 0) return `0 ${t('units.b')}${t('jobs.speed_suffix')}`;
  return `${bytes(bps)}${t('jobs.speed_suffix')}`;
}

async function copyTextToClipboard(text) {
  const str = String(text ?? '');
  if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
    try {
      await navigator.clipboard.writeText(str);
      return;
    } catch {}
  }
  const ta = document.createElement('textarea');
  ta.value = str;
  ta.style.position = 'fixed';
  ta.style.left = '-9999px';
  document.body.appendChild(ta);
  ta.select();
  document.execCommand('copy');
  ta.remove();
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
  if (name !== 'logs' && state.selectedLogJob) {
    closeJobLog();
  }
  document.querySelectorAll('.tab').forEach(x => x.classList.toggle('active', x.dataset.tab === name));
  document.querySelectorAll('.panel').forEach(x => x.classList.toggle('active', x.id === name));
  if (name === 'result') {
    loadAvailableResults().catch(() => {});
  } else if (name === 'history') {
    loadHistory().catch(() => {});
  } else if (name === 'settings') {
    refreshEnvironment().catch(() => {});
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

/* ==================== Confirmation Modal ==================== */

function askConfirm(title, bodyText) {
  $('confirmTitle').textContent = title;
  $('confirmBody').textContent = bodyText;
  openModal('confirmModal');
  return new Promise(resolve => { state.confirmResolve = resolve; });
}

/* ==================== Missing Tool Check & Setup Modal ==================== */

function openToolSetupModal(kind, isStartup = false) {
  state.toolSetupKind = kind;
  const displayName = kind === 'yt_dlp' ? 'yt-dlp.exe' : (kind === 'ffmpeg' ? 'ffmpeg.exe / ffprobe.exe' : 'deno.exe');
  $('toolSetupTitle').textContent = t('tool_setup.title', { name: displayName });
  $('toolSetupDesc').textContent = isStartup
    ? `${t('tool_setup.subtitle_startup')} ${t(`tool_setup.desc_${kind}`)}`
    : t(`tool_setup.desc_${kind}`);

  const locateBtn = $('toolSetupLocateBtn');
  const locateProbeBtn = $('toolSetupLocateProbeBtn');
  if (kind === 'ffmpeg') {
    locateBtn.textContent = t('tool_setup.locate_ffmpeg_btn');
    locateProbeBtn.classList.remove('hidden');
  } else {
    locateBtn.textContent = t('tool_setup.locate_btn');
    locateProbeBtn.classList.add('hidden');
  }

  $('toolSetupInstructions').textContent = t(`tool_setup.download_instructions_${kind}`);
  const dlUrl = TOOL_DOWNLOAD_URLS[kind] || TOOL_DOWNLOAD_URLS.yt_dlp;
  const urlLink = $('toolSetupUrlLink');
  urlLink.href = dlUrl;
  urlLink.textContent = dlUrl;
  $('toolSetupDownloadBox').classList.add('hidden');

  openModal('toolSetupModal');
}

async function ensureToolAvailable(kind, opts = {}) {
  const status = await invoke('CheckToolsStatus');
  if (kind === 'yt_dlp') {
    if (status.yt_dlp?.exists) return true;
    openToolSetupModal('yt_dlp', Boolean(opts.isStartup));
    return false;
  }
  if (kind === 'ffmpeg') {
    if (status.ffmpeg?.exists && status.ffprobe?.exists) return true;
    openToolSetupModal('ffmpeg', Boolean(opts.isStartup));
    return false;
  }
  if (kind === 'deno') {
    if (status.deno?.exists) return true;
    openToolSetupModal('deno', Boolean(opts.isStartup));
    return false;
  }
  return true;
}

async function checkStartupTools() {
  try {
    const status = await invoke('CheckToolsStatus');
    if (!status.yt_dlp?.exists) {
      openToolSetupModal('yt_dlp', true);
    } else if (!status.ffmpeg?.exists || !status.ffprobe?.exists) {
      openToolSetupModal('ffmpeg', true);
    }
  } catch {}
}

async function locateToolFromModal(toolKey) {
  try {
    const selected = await invoke('SelectToolExecutable', toolKey);
    if (!selected) return;
    await loadToolPathsFromConfig();
    await refreshEnvironment().catch(() => {});
    const status = await invoke('CheckToolsStatus');
    const kind = state.toolSetupKind;
    const ready = kind === 'ffmpeg'
      ? (status.ffmpeg?.exists && status.ffprobe?.exists)
      : Boolean(status[kind]?.exists);
    showMessage(t('tool_setup.found_toast', { path: selected }), 'ok');
    if (ready) {
      state.urlMissingPrompted = false;
      closeModal('toolSetupModal');
    }
  } catch (err) {
    showMessage(err.message, 'error');
  }
}

async function loadToolPathsFromConfig() {
  const resp = await invoke('GetConfig');
  const c = resp.config || {};
  state.toolPaths = {
    yt_dlp_path: c.yt_dlp_path || '',
    ffmpeg_path: c.ffmpeg_path || '',
    ffprobe_path: c.ffprobe_path || '',
    deno_path: c.deno_path || ''
  };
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

function formatSecondsFull(sec) {
  const safe = Math.max(0, Number.isFinite(sec) ? sec : 0);
  const totalMs = Math.round(safe * 1000);
  const ms = totalMs % 1000;
  const totalS = Math.floor(totalMs / 1000);
  const s = totalS % 60;
  const totalM = Math.floor(totalS / 60);
  const m = totalM % 60;
  const h = Math.floor(totalM / 60);
  return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}.${String(ms).padStart(3, '0')}`;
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

      seg.addEventListener('focus', () => requestAnimationFrame(() => seg.select()));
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
    theme: state.theme,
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
    max_concurrent: Number.isFinite(maxConc) && maxConc >= 1 ? maxConc : 5,
    yt_dlp_path: state.toolPaths.yt_dlp_path || '',
    ffmpeg_path: state.toolPaths.ffmpeg_path || '',
    ffprobe_path: state.toolPaths.ffprobe_path || '',
    deno_path: state.toolPaths.deno_path || ''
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

function urlCacheKey() {
  return $('url').value.trim();
}

function updateControls() {
  const url = urlCacheKey();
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
  $('chooseCachedFormatsBtn').disabled = !url || !state.formatsCache.has(url);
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
  state.lastUrl = (c.last_url || '').trim();
  state.toolPaths = {
    yt_dlp_path: c.yt_dlp_path || '',
    ffmpeg_path: c.ffmpeg_path || '',
    ffprobe_path: c.ffprobe_path || '',
    deno_path: c.deno_path || ''
  };
  state.sectionTimeUnit = c.section_time_unit || 'minutes';
  state.sectionShowMillis = Boolean(c.section_show_millis);
  applyTheme(c.theme || localStorage.getItem('ytm_theme') || 'light', false);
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
  updateThemeButtonUI();
  updateHeaderUpdateBanner();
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

/* ==================== Theme Switcher (Light / Dark) ==================== */

function updateThemeButtonUI() {
  const isDark = state.theme === 'dark';
  const icon = $('themeToggleIcon');
  const btn = $('themeToggleBtn');
  if (icon) icon.textContent = isDark ? '☀️' : '🌙';
  if (btn) {
    const label = isDark ? t('app.theme_switch_to_light') : t('app.theme_switch_to_dark');
    btn.title = label;
    btn.setAttribute('aria-label', label);
  }
}

function applyTheme(theme, persist = false) {
  const normalized = theme === 'dark' ? 'dark' : 'light';
  state.theme = normalized;
  if (normalized === 'dark') {
    document.documentElement.dataset.theme = 'dark';
  } else {
    delete document.documentElement.dataset.theme;
  }
  try {
    localStorage.setItem('ytm_theme', normalized);
  } catch {}
  updateThemeButtonUI();
  invoke('SetWindowTheme', normalized).catch(() => {});
  if (persist) {
    scheduleAutoSave();
  }
}

function toggleTheme() {
  applyTheme(state.theme === 'dark' ? 'light' : 'dark', true);
}

/* ==================== GitHub Releases Update Check & Safe Self-Update ==================== */

function updateHeaderUpdateBanner() {
  const btn = $('headerUpdateBtn');
  const txt = $('headerUpdateText');
  if (!btn || !txt) return;
  const info = state.updateInfo;
  if (info && info.update_available && info.latest_version) {
    txt.textContent = t('update.header_badge', { version: info.latest_version });
    btn.title = t('update.header_hint');
    btn.classList.remove('hidden');
  } else {
    btn.classList.add('hidden');
  }
}

function renderUpdateStatusBox(res) {
  const box = $('appUpdateStatus');
  const spin = $('appUpdateSpinner');
  const txt = $('appUpdateText');
  const openBtn = $('appUpdateOpenBtn');
  const installBtn = $('appUpdateInstallBtn');
  if (!box) return;

  spin.classList.add('hidden');
  openBtn.classList.add('hidden');
  installBtn.classList.add('hidden');

  if (res.error) {
    box.className = 'tool-status-bar error';
    txt.textContent = t('help.update_error', { error: res.error });
  } else if (res.no_releases) {
    box.className = 'tool-status-bar idle';
    txt.textContent = t('help.update_no_releases');
  } else if (res.update_available) {
    box.className = 'tool-status-bar ok';
    txt.textContent = t('help.update_available', { latest: res.latest_version, current: res.current_version });
    state.latestReleaseUrl = res.release_url || res.repository_url;
    if (res.can_self_update) {
      installBtn.classList.remove('hidden');
    }
    openBtn.classList.remove('hidden');
  } else {
    box.className = 'tool-status-bar ok';
    txt.textContent = t('help.update_latest', { current: res.current_version });
  }
}

async function checkAppUpdates(silent = false) {
  const btn = $('checkAppUpdateBtn');
  const box = $('appUpdateStatus');
  const spin = $('appUpdateSpinner');
  const txt = $('appUpdateText');
  const openBtn = $('appUpdateOpenBtn');
  const installBtn = $('appUpdateInstallBtn');

  if (!silent) {
    btn.disabled = true;
    box.className = 'tool-status-bar running';
    spin.classList.remove('hidden');
    openBtn.classList.add('hidden');
    installBtn.classList.add('hidden');
    txt.textContent = t('help.update_checking');
  }

  try {
    const res = await invoke('CheckAppUpdate');
    state.updateInfo = res;
    if (res.release_url || res.repository_url) {
      state.latestReleaseUrl = res.release_url || res.repository_url;
    }
    updateHeaderUpdateBanner();
    if (!silent || res.update_available) {
      renderUpdateStatusBox(res);
    }
  } catch (err) {
    if (!silent) {
      spin.classList.add('hidden');
      box.className = 'tool-status-bar error';
      txt.textContent = t('help.update_error', { error: err.message });
    }
  } finally {
    if (!silent) btn.disabled = false;
  }
}

function setAppUpdateModalState(stage, payload = {}) {
  const fill = $('appUpdateProgressFill');
  const bar = $('appUpdateStageBar');
  const spin = $('appUpdateModalSpinner');
  const txt = $('appUpdateStageText');
  const closeBtn = $('appUpdateModalCloseBtn');
  const xBtn = $('closeAppUpdateModal');
  const openBtn = $('appUpdateModalOpenBtn');

  openBtn.classList.add('hidden');

  if (stage === 'checksum') {
    bar.className = 'tool-status-bar running';
    spin.classList.remove('hidden');
    fill.className = 'job-progress-fill indeterminate';
    txt.textContent = t('update.stage_checksum');
  } else if (stage === 'downloading') {
    bar.className = 'tool-status-bar running';
    spin.classList.remove('hidden');
    const dl = Number(payload.downloaded) || 0;
    const tot = Number(payload.total) || 0;
    const pct = Number(payload.percent) || 0;
    let detail = '';
    if (tot > 0) {
      fill.className = 'job-progress-fill';
      fill.style.width = `${Math.max(2, Math.min(100, pct))}%`;
      detail = `${pct.toFixed(0)}% (${bytes(dl)} / ${bytes(tot)})`;
    } else if (dl > 0) {
      fill.className = 'job-progress-fill indeterminate';
      detail = bytes(dl);
    } else {
      fill.className = 'job-progress-fill indeterminate';
    }
    txt.textContent = t('update.stage_downloading', { detail }).trim();
  } else if (stage === 'verifying') {
    bar.className = 'tool-status-bar running';
    spin.classList.remove('hidden');
    fill.className = 'job-progress-fill';
    fill.style.width = '100%';
    txt.textContent = t('update.stage_verifying');
  } else if (stage === 'installing') {
    bar.className = 'tool-status-bar running';
    spin.classList.remove('hidden');
    fill.className = 'job-progress-fill';
    fill.style.width = '100%';
    txt.textContent = t('update.stage_installing');
  } else if (stage === 'restarting') {
    bar.className = 'tool-status-bar ok';
    spin.classList.remove('hidden');
    fill.className = 'job-progress-fill is-success';
    fill.style.width = '100%';
    txt.textContent = t('update.stage_restarting');
  } else if (stage === 'error') {
    bar.className = 'tool-status-bar error';
    spin.classList.add('hidden');
    fill.className = 'job-progress-fill is-error';
    fill.style.width = '100%';
    txt.textContent = t('update.failed', { error: payload.message || '' });
    if (state.latestReleaseUrl) openBtn.classList.remove('hidden');
  }

  const locked = state.updateInProgress && stage !== 'error';
  closeBtn.disabled = locked;
  xBtn.disabled = locked;
}

async function startAppSelfUpdate() {
  if (state.updateInProgress) return;
  const info = state.updateInfo;
  if (!info || !info.update_available) return;

  if (!info.can_self_update) {
    if (state.latestReleaseUrl) {
      invoke('OpenExternalURL', state.latestReleaseUrl).catch(() => {});
    }
    return;
  }

  const activeCount = countActiveJobs(state.jobs);
  if (activeCount > 0) {
    const ok = await askConfirm(
      t('update.confirm_active_title'),
      t('update.confirm_active_body', { count: activeCount })
    );
    if (!ok) return;
  }

  state.updateInProgress = true;
  $('appUpdateModalVersion').textContent = t('update.version_line', {
    current: info.current_version,
    latest: info.latest_version
  });
  setAppUpdateModalState('checksum');
  openModal('appUpdateModal');

  try {
    await invoke('StartAppUpdate');
    setAppUpdateModalState('restarting');
  } catch (err) {
    state.updateInProgress = false;
    setAppUpdateModalState('error', { message: err.message });
  }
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

const TOOL_KEYS = new Set(['yt_dlp', 'ffmpeg', 'ffprobe', 'deno']);

async function refreshEnvironment() {
  const e = await invoke('GetEnvironment', true);
  $('environment').innerHTML = Object.entries(e).map(([k, v]) => {
    const isTool = TOOL_KEYS.has(k);
    const sourceBadge = isTool && v.exists && v.source
      ? `<span class="env-source-badge">${esc(t(`settings.source_${v.source}`))}</span>`
      : '';
    const toolActions = isTool ? `
      <div class="env-card-actions">
        <button type="button" class="small" data-locate-tool="${esc(k)}">${esc(t('settings.locate_btn'))}</button>
        ${v.custom_path ? `<button type="button" class="small" data-reset-tool="${esc(k)}">${esc(t('settings.reset_path_btn'))}</button>` : ''}
        ${TOOL_DOWNLOAD_URLS[k] ? `<a href="${TOOL_DOWNLOAD_URLS[k]}" target="_blank" rel="noreferrer">${esc(t('settings.download_page'))}</a>` : ''}
      </div>
    ` : '';
    return `<div class="env-card">
      <div class="env-card-head">
        <strong>${esc(k)}${v.optional ? ` <span class="hint-text">(${esc(t('settings.env_optional'))})</span>` : ''}</strong>
        ${sourceBadge}
      </div>
      <p class="${v.exists ? 'ok' : 'warn'}">${v.exists ? esc(t('settings.env_ok')) : esc(t('settings.env_missing'))}</p>
      <p>${esc(v.path || '')}</p>
      ${(v.version || v.error) ? `<p>${esc(v.version || v.error)}</p>` : ''}
      ${toolActions}
    </div>`;
  }).join('');
}

/* ==================== Modals & Formats (Cached by URL Only) ==================== */

function openModal(id) { $(id).classList.remove('hidden'); }
function closeModal(id) {
  $(id).classList.add('hidden');
  if (id === 'resultModal') {
    const media = $('resultModalPreview').querySelector('video,audio');
    if (media) {
      media.pause();
      media.removeAttribute('src');
      media.load();
    }
  }
  if (id === 'trimModal') {
    const v = $('trimVideo');
    if (v) {
      v.pause();
      v.removeAttribute('src');
      v.load();
    }
  }
}

function currentFormats() {
  const key = urlCacheKey();
  if (state.formatsKey === key && state.formats.length) return state.formats;
  const cached = state.formatsCache.get(key);
  if (cached && Array.isArray(cached.formats)) {
    state.formats = cached.formats;
    state.formatsKey = key;
    return state.formats;
  }
  return [];
}

function restoreFormats() {
  state.selection = FormatLogic.restore($('formatFieldMirror').value, currentFormats());
  state.tempVideo = state.selection.muxed || state.selection.video;
  state.tempAudio = state.selection.audio;
  renderFormats();
}

function prepareFormats() {
  $('formatFieldMirror').value = $('selected_format').value.trim();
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
  state.formatsKey = urlCacheKey();
  $('rawFormats').textContent = JSON.stringify({ metadata: d.diagnostic || {}, stderr: d.stderr || '' }, null, 2);
  $('formatCommandLine').value = d.command || '';
  $('formatsContent').classList.remove('hidden');
  restoreFormats();
  estimate();
  showMessage(cached ? t('messages.cached_formats_shown') : t('messages.formats_loaded', { count: state.formats.length }));
}

async function requestFormats(sizeOnly = false) {
  if (!(await ensureToolAvailable('yt_dlp'))) return;
  const err = validate(true);
  if (err) return showMessage(err, 'error');
  const request = formatRequest();
  const key = urlCacheKey();
  const requestId = ++state.formatRequestId;
  if (!sizeOnly) {
    prepareFormats();
    $('formatsLoading').classList.remove('hidden');
    $('formatsContent').classList.add('hidden');
  }
  try {
    const d = await invoke('GetFormats', request);
    if (requestId !== state.formatRequestId || key !== urlCacheKey()) return;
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
  if (!(await ensureToolAvailable('yt_dlp'))) return;
  if ($('section_enabled').checked && !(await ensureToolAvailable('ffmpeg'))) return;
  if ($('deno_enabled').checked && !(await ensureToolAvailable('deno'))) return;
  const e = validate();
  if (e) return showMessage(e, 'error');
  await saveConfig(false);
  await performDownload();
}

/* ==================== Jobs Rendering & Inline Logs ==================== */

function localizedStatus(code) {
  const translated = t(`status.${code}`);
  return translated === `status.${code}` ? code : translated;
}

function computeJobDisplay(j) {
  const stageLabel = localizedStatus(j.stage || j.status);
  const hasProgress = typeof j.progress === 'number' && Number.isFinite(j.progress);
  const clampedPct = hasProgress ? Math.max(0, Math.min(100, j.progress)) : 0;

  let statusClass = '';
  let statusParts = [stageLabel];
  let barWidth = 0;
  let barClass = 'job-progress-fill';

  if (j.status === 'success') {
    statusClass = 'is-success';
    statusParts.push('100%');
    barWidth = 100;
    barClass += ' is-success';
  } else if (j.status === 'downloading') {
    if (hasProgress) {
      statusParts.push(`${clampedPct.toFixed(1)}%`);
      barWidth = clampedPct;
    } else if (j.downloaded_bytes > 0) {
      statusParts.push(bytes(j.downloaded_bytes));
      barClass += ' indeterminate';
    } else {
      statusParts.push(t('jobs.size_unknown'));
      barClass += ' indeterminate';
    }
    const spd = formatSpeed(j.speed == null ? 0 : j.speed);
    if (spd) statusParts.push(spd);
  } else if (j.status === 'preparing' || j.status === 'postprocessing') {
    barClass += ' indeterminate';
  } else if (j.status === 'queued') {
    barWidth = 0;
  } else if (j.status === 'retry_wait') {
    statusClass = 'is-warn';
    if (hasProgress && clampedPct > 0 && clampedPct < 100) {
      statusParts.push(`${clampedPct.toFixed(1)}%`);
      barWidth = clampedPct;
    }
    statusParts.push(formatSpeed(0));
    barClass += ' is-warn';
  } else if (j.status === 'error') {
    statusClass = 'is-error';
    if (hasProgress && clampedPct > 0 && clampedPct < 100) {
      statusParts.push(`${clampedPct.toFixed(1)}%`);
      barWidth = clampedPct;
    }
    barClass += ' is-error';
  } else if (j.status === 'stopped' || j.status === 'interrupted') {
    if (hasProgress && clampedPct > 0 && clampedPct < 100) {
      statusParts.push(`${clampedPct.toFixed(1)}%`);
      barWidth = clampedPct;
    }
    barClass += ' is-stopped';
  }

  let noticeText = '';
  let noticeClass = '';
  if (j.status === 'error') {
    noticeText = j.reason || '';
    noticeClass = 'is-error';
  } else if (j.status === 'retry_wait') {
    const retryInfo = t('jobs.retry_scheduled', {
      time: j.next_retry_at || '',
      current: j.attempt,
      total: Math.max(j.attempt, j.max_restarts + 1)
    });
    noticeText = [j.reason, retryInfo].filter(Boolean).join(' · ');
    noticeClass = 'is-warn';
  } else if (j.status === 'stopped' || j.status === 'interrupted') {
    noticeText = j.reason || '';
    noticeClass = 'is-muted';
  }

  const maxTotal = j.max_restarts + 1;
  const attemptText = j.attempt > maxTotal
    ? t('jobs.attempt_simple', { current: j.attempt })
    : t('jobs.attempt_label', { current: j.attempt, total: maxTotal });

  return {
    statusText: statusParts.join(' · '),
    statusClass,
    barWidth,
    barClass,
    noticeText,
    noticeClass,
    attemptText
  };
}

function buildJobLogDrawer(j) {
  const drawer = document.createElement('div');
  drawer.className = 'job-log-drawer';
  drawer.dataset.drawerFor = j.id;
  drawer.innerHTML = `
    <div class="job-log-head">
      <p class="job-log-meta"></p>
      <div class="actions">
        <button type="button" class="small" data-copy-job-cmd="${esc(j.id)}">${esc(t('jobs.copy_command'))}</button>
        <button type="button" class="small" data-copy-job-log="${esc(j.id)}">${esc(t('jobs.copy_log'))}</button>
        <button type="button" class="small" data-close-job-log="${esc(j.id)}">${esc(t('jobs.hide_log'))}</button>
      </div>
    </div>
    <label class="job-log-cmd-label">
      <span class="field-label">${esc(t('jobs.command_label'))}</span>
      <input class="job-log-cmd-input" readonly>
    </label>
    <pre class="job-log-output"></pre>
  `;
  const pre = drawer.querySelector('.job-log-output');
  pre.addEventListener('scroll', () => {
    state.followLog = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 24;
  });
  return drawer;
}

function syncJobLogDrawerHeader(card, j, lastMsgOverride = '') {
  const drawer = card?.querySelector('.job-log-drawer');
  if (!drawer) return;
  const cmdInput = drawer.querySelector('.job-log-cmd-input');
  if (cmdInput && cmdInput.value !== (j.command || '')) {
    cmdInput.value = j.command || '';
  }
  const meta = drawer.querySelector('.job-log-meta');
  if (meta) {
    meta.textContent = t('jobs.log_meta', {
      name: j.filename || j.url,
      attempt: j.attempt,
      last: lastMsgOverride || j.last_message_at || t('jobs.log_meta_none')
    });
  }
}

function updateJobCardDOM(card, j) {
  const color = getJobColor(j.id);
  const info = computeJobDisplay(j);
  const isActive = ACTIVE_STATUSES.includes(j.status);
  const canRetry = ['retry_wait', 'error', 'interrupted', 'stopped'].includes(j.status) && (!j.worker_active || j.status === 'retry_wait');
  const isLogOpen = state.selectedLogJob === j.id;

  card.classList.toggle('is-log-open', isLogOpen);

  const dot = card.querySelector('.job-color-dot');
  if (dot) dot.style.background = color;

  const titleEl = card.querySelector('.job-title-text');
  if (titleEl) titleEl.textContent = j.filename || j.url;

  const statusEl = card.querySelector('.job-status');
  if (statusEl) {
    statusEl.className = `job-status ${info.statusClass}`.trim();
    statusEl.textContent = info.statusText;
  }

  const fillEl = card.querySelector('.job-progress-fill');
  if (fillEl) {
    fillEl.className = info.barClass;
    fillEl.style.width = `${info.barWidth}%`;
  }

  const noticeSlot = card.querySelector('.job-notice-slot');
  if (noticeSlot) {
    if (info.noticeText) {
      let noticeEl = noticeSlot.firstElementChild;
      if (!noticeEl) {
        noticeEl = document.createElement('div');
        noticeSlot.appendChild(noticeEl);
      }
      noticeEl.className = `job-notice ${info.noticeClass}`;
      noticeEl.textContent = info.noticeText;
    } else if (noticeSlot.childNodes.length) {
      noticeSlot.innerHTML = '';
    }
  }

  const metaEl = card.querySelector('.job-meta');
  if (metaEl) {
    const actionsSig = `${isActive ? 1 : 0}|${canRetry ? (j.status === 'stopped' ? 2 : 1) : 0}|${isLogOpen ? 1 : 0}|${info.attemptText}|${I18n.getLanguage()}`;
    if (metaEl.dataset.sig !== actionsSig) {
      metaEl.dataset.sig = actionsSig;
      const actions =
        (isActive ? `<button class="danger small" data-stop-job="${esc(j.id)}">${esc(t('jobs.stop'))}</button>` : '') +
        (canRetry ? `<button class="small" data-retry-job="${esc(j.id)}">${esc(j.status === 'stopped' ? t('jobs.continue') : t('jobs.retry_now'))}</button>` : '') +
        `<button class="small${isLogOpen ? ' log-toggle-active' : ''}" data-log-job="${esc(j.id)}" aria-expanded="${isLogOpen ? 'true' : 'false'}">${esc(isLogOpen ? t('jobs.log_open') : t('jobs.log'))}</button>`;
      metaEl.innerHTML = `<span>${esc(info.attemptText)}</span>${actions}`;
    }
  }

  const drawerSlot = card.querySelector('.job-log-drawer-slot');
  if (drawerSlot) {
    if (isLogOpen) {
      let drawer = drawerSlot.querySelector('.job-log-drawer');
      if (!drawer || drawer.dataset.drawerFor !== j.id) {
        drawerSlot.innerHTML = '';
        drawer = buildJobLogDrawer(j);
        drawerSlot.appendChild(drawer);
      }
      syncJobLogDrawerHeader(card, j);
    } else if (drawerSlot.childNodes.length) {
      drawerSlot.innerHTML = '';
    }
  }
}

function createJobCardDOM(j) {
  const card = document.createElement('article');
  card.className = 'job-card';
  card.dataset.job = j.id;
  card.innerHTML = `
    <div class="job-head">
      <strong class="job-title-wrap">
        <span class="job-color-dot"></span>
        <span class="job-title-text"></span>
      </strong>
      <span class="job-status"></span>
    </div>
    <div class="job-progress-wrap">
      <div class="job-progress-fill"></div>
    </div>
    <div class="job-notice-slot"></div>
    <div class="job-meta"></div>
    <div class="job-log-drawer-slot"></div>
  `;
  updateJobCardDOM(card, j);
  return card;
}

function renderJobs(d) {
  state.jobs = d.jobs || [];
  renderActiveJobsHeader(state.jobs);

  if (state.selectedLogJob && !state.jobs.some(j => j.id === state.selectedLogJob)) {
    closeJobLog(false);
  }

  const listEl = $('jobsList');
  if (!state.jobs.length) {
    listEl.innerHTML = `<p class="hint-text">${esc(t('jobs.empty'))}</p>`;
  } else {
    const existingMap = new Map();
    listEl.querySelectorAll(':scope > .job-card[data-job]').forEach(el => {
      existingMap.set(el.dataset.job, el);
    });
    // Remove empty placeholder if present
    listEl.querySelectorAll(':scope > :not(.job-card)').forEach(el => el.remove());

    const activeIds = new Set(state.jobs.map(j => j.id));
    existingMap.forEach((el, id) => {
      if (!activeIds.has(id)) el.remove();
    });

    state.jobs.forEach((j, idx) => {
      let card = existingMap.get(j.id);
      if (!card) {
        card = createJobCardDOM(j);
      } else {
        updateJobCardDOM(card, j);
      }
      const currentAtIdx = listEl.children[idx];
      if (currentAtIdx !== card) {
        listEl.insertBefore(card, currentAtIdx || null);
      }
    });
  }

  const latest = state.jobs
    .filter(j => j.status === 'success' && j.result?.file)
    .sort((a, b) => (b.completed_at || '').localeCompare(a.completed_at || ''))[0];
  if (latest) state.lastResult = latest.result;
  updateControls();
}

async function refreshLogs() {
  renderJobs(await invoke('GetJobs'));
}

function getJobCardEl(id) {
  if (!id) return null;
  return Array.from($('jobsList').querySelectorAll(':scope > .job-card[data-job]')).find(el => el.dataset.job === id) || null;
}

function closeJobLog(rerender = true) {
  clearTimeout(state.logTimer);
  state.logTimer = null;
  state.logRequestSeq++;
  const prevId = state.selectedLogJob;
  state.selectedLogJob = '';
  state.logOffset = 0;
  state.followLog = true;
  if (rerender && prevId) {
    const prevJob = state.jobs.find(j => j.id === prevId);
    const prevCard = getJobCardEl(prevId);
    if (prevJob && prevCard) updateJobCardDOM(prevCard, prevJob);
  }
}

function toggleJobLog(id) {
  if (state.selectedLogJob === id) {
    closeJobLog(true);
    return Promise.resolve();
  }
  return showJobLog(id, true);
}

async function showJobLog(id, reset = true) {
  if (!id) return;
  if (reset) {
    const prevId = state.selectedLogJob;
    clearTimeout(state.logTimer);
    state.logTimer = null;
    state.logRequestSeq++;
    state.selectedLogJob = id;
    state.logOffset = 0;
    state.followLog = true;

    if (prevId && prevId !== id) {
      const prevJob = state.jobs.find(j => j.id === prevId);
      const prevCard = getJobCardEl(prevId);
      if (prevJob && prevCard) updateJobCardDOM(prevCard, prevJob);
    }
    const job = state.jobs.find(j => j.id === id);
    const card = getJobCardEl(id);
    if (job && card) {
      updateJobCardDOM(card, job);
      const pre = card.querySelector('.job-log-output');
      if (pre) pre.textContent = '';
    }
  }

  const seq = state.logRequestSeq;
  const d = await invoke('GetJobLog', id, 500, state.logOffset);
  if (state.selectedLogJob !== id || state.logRequestSeq !== seq) return;

  const job = state.jobs.find(j => j.id === id);
  const card = getJobCardEl(id);
  if (!card) return;

  if (job) {
    syncJobLogDrawerHeader(card, job, d.last_message_at || '');
  }
  const pre = card.querySelector('.job-log-output');
  if (pre) {
    if (d.lines && d.lines.length) {
      const hadContent = state.logOffset > 0 && pre.textContent && pre.dataset.empty !== '1';
      if (pre.dataset.empty === '1') {
        pre.textContent = '';
        pre.dataset.empty = '0';
      }
      pre.textContent += (hadContent ? '\n' : '') + d.lines.join('\n');
      state.logOffset = d.next_offset;
      if (state.followLog) pre.scrollTop = pre.scrollHeight;
    } else if (state.logOffset === 0 && !pre.textContent) {
      pre.textContent = t('jobs.log_empty');
      pre.dataset.empty = '1';
    }
  }

  clearTimeout(state.logTimer);
  state.logTimer = setTimeout(() => {
    if (state.selectedLogJob === id && state.logRequestSeq === seq) {
      showJobLog(id, false).catch(() => {});
    }
  }, 1000);
}

/* ==================== Results Playlist, Player Modal & Video Trimmer ==================== */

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
        ${item.is_video ? `<button type="button" class="small-btn" data-trim-result="${idx}">${esc(t('results.trim'))}</button>` : ''}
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
  const isVideo = r.is_video || r.preview_type === 'video';
  $('modalTrimBtn').classList.toggle('hidden', !isVideo);

  $('resultModalPreview').innerHTML = r.preview_type
    ? `<${r.preview_type} controls preload="metadata" src="${esc(r.preview_url)}"></${r.preview_type}>`
    : `<p class="hint-text" style="padding:1rem;">${esc(t('results.no_preview'))}</p>`;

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

function updateTrimUI(seekTarget = null) {
  const dur = Math.max(0.1, state.trimDuration || 0.1);
  state.trimStart = Math.max(0, Math.min(state.trimStart, dur));
  state.trimEnd = Math.max(0, Math.min(state.trimEnd, dur));
  if (state.trimEnd < state.trimStart) {
    state.trimEnd = state.trimStart;
  }

  const s1 = $('trimSliderStart');
  const s2 = $('trimSliderEnd');
  s1.value = String(state.trimStart);
  s2.value = String(state.trimEnd);
  // Keep the draggable thumb accessible when both thumbs overlap at 0 or at dur.
  if (Math.abs(state.trimEnd - state.trimStart) < 0.05) {
    if (state.trimStart >= dur * 0.5) {
      s1.style.zIndex = '3';
      s2.style.zIndex = '2';
    } else {
      s1.style.zIndex = '2';
      s2.style.zIndex = '3';
    }
  } else {
    s1.style.zIndex = '2';
    s2.style.zIndex = '2';
  }

  $('trimStartInput').value = formatSecondsFull(state.trimStart);
  $('trimEndInput').value = formatSecondsFull(state.trimEnd);

  const leftPct = (state.trimStart / dur) * 100;
  const rightPct = (state.trimEnd / dur) * 100;
  const hl = $('trimRangeHighlight');
  hl.style.left = `${Math.min(leftPct, rightPct)}%`;
  hl.style.width = `${Math.max(0, rightPct - leftPct)}%`;

  const cutDur = Math.max(0, state.trimEnd - state.trimStart);
  const keepDur = Math.max(0, dur - cutDur);
  const atStart = state.trimStart <= 0.05;
  const atEnd = state.trimEnd >= dur - 0.05;
  const validRange = cutDur >= 0.05 && !(atStart && atEnd);

  $('trimDurationSummary').textContent = t('trim.selected_duration', {
    cut: formatSecondsFull(cutDur),
    keep: formatSecondsFull(keepDur),
    total: formatSecondsFull(dur)
  });

  const opBadge = $('trimOpBadge');
  if (opBadge) {
    if (cutDur < 0.05) {
      opBadge.className = 'trim-op-badge';
      opBadge.textContent = t('trim.op_none');
    } else if (atStart && atEnd) {
      opBadge.className = 'trim-op-badge is-invalid';
      opBadge.textContent = t('trim.op_all_invalid');
    } else if (atStart) {
      opBadge.className = 'trim-op-badge is-ready';
      opBadge.textContent = t('trim.op_trim_start');
    } else if (atEnd) {
      opBadge.className = 'trim-op-badge is-ready';
      opBadge.textContent = t('trim.op_trim_end');
    } else {
      opBadge.className = 'trim-op-badge is-ready';
      opBadge.textContent = t('trim.op_cut_middle');
    }
  }

  $('trimApplyBtn').disabled = state.trimBusy || !validRange;

  if (seekTarget !== null) {
    const v = $('trimVideo');
    if (v && Number.isFinite(seekTarget) && v.readyState >= 1) {
      v.currentTime = seekTarget;
    }
  }
}

async function openTrimModal(item) {
  if (!item || !item.file) return;
  if (!(await ensureToolAvailable('ffmpeg'))) return;

  closeModal('resultModal');
  state.trimItem = item;
  state.trimBusy = false;
  $('trimFileName').textContent = item.file_name || item.file;
  $('trimBusyBar').classList.add('hidden');
  $('trimLoading').classList.remove('hidden');
  $('trimEditorBody').classList.add('hidden');
  $('trimApplyBtn').disabled = true;
  openModal('trimModal');

  try {
    const info = await invoke('ProbeMediaInfo', item.file);
    const dur = info.duration > 0 ? info.duration : 1;
    state.trimDuration = dur;
    state.trimStart = 0;
    state.trimEnd = 0;

    const s1 = $('trimSliderStart');
    const s2 = $('trimSliderEnd');
    s1.min = '0';
    s1.max = String(dur);
    s2.min = '0';
    s2.max = String(dur);
    const step = dur > 600 ? '0.2' : '0.05';
    s1.step = step;
    s2.step = step;

    const v = $('trimVideo');
    v.src = item.preview_url;
    const savedVol = parseFloat(localStorage.getItem('ytm_volume'));
    if (Number.isFinite(savedVol) && savedVol >= 0 && savedVol <= 1) {
      v.volume = savedVol;
    }

    $('trimLoading').classList.add('hidden');
    $('trimEditorBody').classList.remove('hidden');
    updateTrimUI();
  } catch (err) {
    closeModal('trimModal');
    showMessage(err.message, 'error');
  }
}

async function applyTrimVideo() {
  if (!state.trimItem || state.trimBusy) return;
  const dur = Math.max(0.1, state.trimDuration || 0.1);
  const atStart = state.trimStart <= 0.05;
  const atEnd = state.trimEnd >= dur - 0.05;
  if (state.trimEnd <= state.trimStart + 0.05 || (atStart && atEnd)) {
    return showMessage(t('trim.invalid_range'), 'error');
  }

  state.trimBusy = true;
  $('trimBusyBar').classList.remove('hidden');
  $('trimApplyBtn').disabled = true;
  $('trimCancelBtn').disabled = true;

  // Release active video element before overwriting file on Windows.
  const v = $('trimVideo');
  v.pause();
  v.removeAttribute('src');
  v.load();

  try {
    const res = await invoke('TrimVideo', {
      file_path: state.trimItem.file,
      start_seconds: state.trimStart,
      end_seconds: state.trimEnd,
      mode: 'remove'
    });
    const updatedItem = {
      ...state.trimItem,
      size: res.size,
      preview_url: res.preview_url,
      thumbnail_url: res.thumbnail_url
    };
    state.lastResult = updatedItem;
    closeModal('trimModal');
    showMessage(t('trim.done', { size: bytes(res.size) }), 'ok');
    await loadAvailableResults();
  } catch (err) {
    v.src = state.trimItem.preview_url;
    showMessage(err.message, 'error');
  } finally {
    state.trimBusy = false;
    $('trimBusyBar').classList.add('hidden');
    $('trimCancelBtn').disabled = false;
    updateTrimUI();
  }
}

/* ==================== History ==================== */

let cachedHistoryItems = [];

function formatHistoryFormatDisplay(h) {
  const reqFmt = (h.format || '').trim();
  const resFmt = (h.resolved_format || '').trim();
  if (reqFmt && resFmt && reqFmt !== resFmt) return `${reqFmt} → ${resFmt}`;
  return reqFmt || resFmt || '—';
}

function renderHistoryTable() {
  if (!cachedHistoryItems.length) {
    $('historyBody').innerHTML = `<tr><td colspan="7">${esc(t('history.empty'))}</td></tr>`;
    return;
  }
  const copyHint = t('history.copy_url_hint');
  $('historyBody').innerHTML = cachedHistoryItems.map((h, i) => {
    const fmtDisplay = formatHistoryFormatDisplay(h);
    const urlText = h.url || '';
    const fileText = h.output_file || '';
    const statusText = localizedStatus(h.status);
    return `
    <tr>
      <td class="history-date">${esc((h.datetime || '').replace('T', ' '))}</td>
      <td>
        ${urlText
          ? `<button type="button" class="history-url-btn" data-copy-history-url="${i}" title="${esc(urlText)} — ${esc(copyHint)}">${esc(urlText)}</button>`
          : '—'}
      </td>
      <td><span class="history-cell-ellipsis" title="${esc(fileText)}">${esc(fileText || '—')}</span></td>
      <td><span class="history-cell-ellipsis" title="${esc(h.mode || '')}">${esc(h.mode || '—')}</span></td>
      <td><span class="history-cell-ellipsis" title="${esc(fmtDisplay)}">${esc(fmtDisplay)}</span></td>
      <td><span class="history-cell-ellipsis" title="${esc(statusText)}">${esc(statusText)}</span></td>
      <td>
        <div class="history-actions">
          <button class="small" data-repeat="${i}">${esc(t('history.repeat'))}</button>
          <button class="small" data-repeat-formats="${i}">${esc(t('history.pick_formats'))}</button>
        </div>
      </td>
    </tr>
  `;
  }).join('');
}

async function loadHistory() {
  const d = await invoke('GetHistory');
  cachedHistoryItems = d.history || [];
  renderHistoryTable();
}

function applyHistoryItemToHome(h) {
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

  const nextUrl = (snapshot.url || h.url || '').trim();
  if (nextUrl !== state.lastUrl) {
    state.lastUrl = nextUrl;
    state.formats = [];
    state.formatsKey = '';
    state.selection = FormatLogic.empty();
  }
  $('url').value = nextUrl;
  $('download_dir').value = snapshot.download_dir || h.download_dir || 'Downloads';
  $('filename_template').value = snapshot.filename_template || h.filename_template || '';
  const restoredFmt = snapshot.selected_format || h.resolved_format || (h.mode === 'manual' ? h.format : '') || '';
  $('selected_format').value = restoredFmt;
  setMode(snapshot.download_mode || h.mode || 'video');
  estimate();
  updateControls();
  switchTab('download');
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
  document.addEventListener('keydown', e => {
    if (e.key !== 'Escape') return;
    hideNow();
    let closedModal = false;
    ['formatsModal', 'resultModal', 'trimModal', 'toolSetupModal'].forEach(id => {
      if (!$(id).classList.contains('hidden')) {
        closeModal(id);
        closedModal = true;
      }
    });
    if (!closedModal && state.selectedLogJob) {
      closeJobLog(true);
    }
  });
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

  if (action === 'yt-dlp-update') {
    const status = await invoke('CheckToolsStatus');
    if (!status.yt_dlp?.exists) {
      openToolSetupModal('yt_dlp', false);
      return;
    }
    if (!status.yt_dlp.is_local) {
      const ok = await askConfirm(
        t('confirm.external_ytdlp_title'),
        t('confirm.external_ytdlp_body', { path: status.yt_dlp.full_path || status.yt_dlp.path })
      );
      if (!ok) return;
    }
  } else if (action === 'yt-dlp-version') {
    if (!(await ensureToolAvailable('yt_dlp'))) return;
  } else if (action === 'ffmpeg-version') {
    if (!(await ensureToolAvailable('ffmpeg'))) return;
  } else if (action === 'deno-version') {
    if (!(await ensureToolAvailable('deno'))) return;
  }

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
      if (action === 'yt-dlp-update') {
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
  $('themeToggleBtn').onclick = () => toggleTheme();
  $('headerUpdateBtn').onclick = () => startAppSelfUpdate();

  ['headerLangSelect', 'settingsLangSelect'].forEach(id => {
    $(id).addEventListener('change', e => changeLanguage(e.target.value));
  });

  $('max_concurrent').addEventListener('input', () => {
    updateMaxConcurrentWarning();
    scheduleAutoSave();
  });

  $('saveSettingsBtn').onclick = () => saveConfig(true).catch(err => showMessage(err.message, 'error'));
  $('openBinFromEnvBtn').onclick = () => invoke('OpenBinFolder').catch(err => showMessage(err.message, 'error'));

  $('environment').onclick = async e => {
    const locBtn = e.target.closest('[data-locate-tool]');
    if (locBtn) {
      try {
        const selected = await invoke('SelectToolExecutable', locBtn.dataset.locateTool);
        if (selected) {
          await loadToolPathsFromConfig();
          await refreshEnvironment();
          showMessage(t('tool_setup.found_toast', { path: selected }), 'ok');
        }
      } catch (err) {
        showMessage(err.message, 'error');
      }
      return;
    }
    const resetBtn = e.target.closest('[data-reset-tool]');
    if (resetBtn) {
      try {
        await invoke('ClearToolPath', resetBtn.dataset.resetTool);
        await loadToolPathsFromConfig();
        await refreshEnvironment();
      } catch (err) {
        showMessage(err.message, 'error');
      }
    }
  };

  $('toggleProxyPasswordBtn').onclick = () => {
    const pwd = $('proxy_password');
    pwd.type = pwd.type === 'password' ? 'text' : 'password';
  };

  $('helpTocList').onclick = e => {
    const btn = e.target.closest('[data-jump-help]');
    if (btn) jumpToHelpSection(btn.dataset.jumpHelp);
  };
  $('checkAppUpdateBtn').onclick = () => checkAppUpdates(false);
  $('appUpdateInstallBtn').onclick = () => startAppSelfUpdate();
  $('appUpdateOpenBtn').onclick = () => {
    if (state.latestReleaseUrl) invoke('OpenExternalURL', state.latestReleaseUrl).catch(() => {});
  };
  $('appUpdateModalOpenBtn').onclick = () => {
    if (state.latestReleaseUrl) invoke('OpenExternalURL', state.latestReleaseUrl).catch(() => {});
  };
  $('closeAppUpdateModal').onclick = () => { if (!state.updateInProgress) closeModal('appUpdateModal'); };
  $('appUpdateModalCloseBtn').onclick = () => { if (!state.updateInProgress) closeModal('appUpdateModal'); };

  document.addEventListener('click', e => {
    const link = e.target.closest('a[href^="http"]');
    if (link) {
      e.preventDefault();
      invoke('OpenExternalURL', link.href).catch(() => {});
    }
  });

  // URL change is the ONLY field edit that invalidates fetched formats/selected format.
  const handleUrlChanged = (checkMissing = false) => {
    const currentUrl = urlCacheKey();
    if (currentUrl !== state.lastUrl) {
      state.lastUrl = currentUrl;
      state.formatRequestId++;
      $('formatsLoading').classList.add('hidden');
      $('formatsContent').classList.add('hidden');
      if (state.formatsCache.has(currentUrl)) {
        const cached = state.formatsCache.get(currentUrl);
        state.formats = cached.formats || [];
        state.formatsKey = currentUrl;
      } else {
        state.formats = [];
        state.formatsKey = '';
        state.selection = FormatLogic.empty();
        state.tempAudio = state.tempVideo = '';
        $('selected_format').value = '';
      }
      state.urlMissingPrompted = false;
    }
    if (checkMissing && currentUrl && !state.urlMissingPrompted) {
      state.urlMissingPrompted = true;
      ensureToolAvailable('yt_dlp').catch(() => {});
    }
    estimate();
    updateControls();
  };

  $('url').addEventListener('paste', () => {
    setTimeout(() => handleUrlChanged(true), 0);
  });
  $('url').addEventListener('input', () => handleUrlChanged(true));
  $('url').addEventListener('change', () => handleUrlChanged(true));

  // Non-URL fields NEVER wipe fetched formats or selected_format!
  fields.filter(id => id !== 'url').forEach(id => {
    const el = $(id);
    if (!el) return;
    const handler = () => {
      estimate();
      updateControls();
    };
    el.addEventListener('input', handler);
    if (el.type === 'checkbox' || el.tagName === 'SELECT') {
      el.addEventListener('change', handler);
    }
  });

  // Feature-specific missing tool checks
  $('section_enabled').addEventListener('change', () => {
    if ($('section_enabled').checked) {
      ensureToolAvailable('ffmpeg').catch(() => {});
    }
  });
  $('deno_enabled').addEventListener('change', () => {
    if ($('deno_enabled').checked) {
      ensureToolAvailable('deno').catch(() => {});
    }
  });

  // Switching download mode preserves selected_format & cached formats list.
  document.querySelectorAll('[name=download_mode]').forEach(x => x.onchange = () => {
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
        updateControls();
      }
    } catch (err) {
      showMessage(err.message, 'error');
    }
  };

  $('saveConfigBtn').onclick = () => saveConfig(true).catch(err => showMessage(err.message, 'error'));
  $('formatsBtn').onclick = () => requestFormats().catch(err => showMessage(err.message, 'error'));
  $('estimateSizeBtn').onclick = () => requestFormats(true).catch(err => showMessage(err.message, 'error'));
  $('chooseCachedFormatsBtn').onclick = () => {
    const cached = state.formatsCache.get(urlCacheKey());
    if (!cached) return;
    prepareFormats();
    showFormats(cached, true);
  };
  $('downloadBtn').onclick = () => startDownload().catch(e => showMessage(e.message, 'error'));
  $('stopBtn').onclick = () => invoke('StopDownload', '').then(refreshLogs).catch(e => showMessage(e.message, 'error'));

  $('jobsList').onclick = e => {
    const closeLog = e.target.closest('[data-close-job-log]');
    if (closeLog) {
      closeJobLog(true);
      return;
    }
    const copyCmd = e.target.closest('[data-copy-job-cmd]');
    if (copyCmd) {
      const card = copyCmd.closest('.job-card');
      const val = card?.querySelector('.job-log-cmd-input')?.value || '';
      copyTextToClipboard(val).then(() => showMessage(t('messages.copied'))).catch(err => showMessage(err.message, 'error'));
      return;
    }
    const copyLog = e.target.closest('[data-copy-job-log]');
    if (copyLog) {
      const card = copyLog.closest('.job-card');
      const pre = card?.querySelector('.job-log-output');
      const val = pre?.dataset.empty === '1' ? '' : (pre?.textContent || '');
      copyTextToClipboard(val).then(() => showMessage(t('messages.copied'))).catch(err => showMessage(err.message, 'error'));
      return;
    }
    const log = e.target.closest('[data-log-job]');
    if (log) {
      toggleJobLog(log.dataset.logJob).catch(err => showMessage(err.message, 'error'));
      return;
    }
    const stop = e.target.closest('[data-stop-job]');
    const retry = e.target.closest('[data-retry-job]');
    const clickedCard = e.target.closest('.job-card[data-job]');
    if (state.selectedLogJob && (!clickedCard || clickedCard.dataset.job !== state.selectedLogJob)) {
      closeJobLog(true);
    }
    if (stop) invoke('StopDownload', stop.dataset.stopJob).then(refreshLogs).catch(err => showMessage(err.message, 'error'));
    if (retry) retryJob(retry.dataset.retryJob).catch(err => showMessage(err.message, 'error'));
  };

  $('logs').addEventListener('click', e => {
    if (!state.selectedLogJob) return;
    if (e.target.closest('.job-card[data-job]')?.dataset.job === state.selectedLogJob) return;
    if (e.target.closest('[data-log-job]')) return;
    closeJobLog(true);
  });

  $('refreshResultsBtn').onclick = () => loadAvailableResults().catch(err => showMessage(err.message, 'error'));
  $('resultsPlaylist').onclick = e => {
    const trim = e.target.closest('[data-trim-result]');
    if (trim) {
      const item = state.availableResults[+trim.dataset.trimResult];
      if (item) openTrimModal(item);
      return;
    }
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

  // Trimmer modal controls
  $('modalTrimBtn').onclick = () => state.lastResult && openTrimModal(state.lastResult);
  $('closeTrimModal').onclick = () => !state.trimBusy && closeModal('trimModal');
  $('trimCancelBtn').onclick = () => !state.trimBusy && closeModal('trimModal');
  $('trimApplyBtn').onclick = () => applyTrimVideo();

  $('trimSliderStart').addEventListener('input', e => {
    const val = Math.max(0, Math.min(state.trimDuration, parseFloat(e.target.value) || 0));
    state.trimStart = val;
    if (state.trimEnd < state.trimStart) {
      state.trimEnd = state.trimStart;
    }
    updateTrimUI(state.trimStart);
  });
  $('trimSliderEnd').addEventListener('input', e => {
    const val = Math.max(0, Math.min(state.trimDuration, parseFloat(e.target.value) || 0));
    state.trimEnd = val;
    if (state.trimStart > state.trimEnd) {
      state.trimStart = state.trimEnd;
    }
    updateTrimUI(state.trimEnd);
  });
  $('trimStartInput').addEventListener('change', e => {
    const sec = Math.max(0, Math.min(state.trimDuration, timeStringToSeconds(e.target.value)));
    state.trimStart = sec;
    if (state.trimEnd <= state.trimStart + 0.05) {
      state.trimEnd = state.trimDuration;
    }
    updateTrimUI(state.trimStart);
  });
  $('trimEndInput').addEventListener('change', e => {
    const sec = Math.max(0, Math.min(state.trimDuration, timeStringToSeconds(e.target.value)));
    state.trimEnd = sec;
    if (state.trimStart >= state.trimEnd - 0.05) {
      state.trimStart = 0;
    }
    updateTrimUI(state.trimEnd);
  });
  $('trimSetStartNowBtn').onclick = () => {
    const v = $('trimVideo');
    if (!v || !Number.isFinite(v.currentTime)) return;
    state.trimStart = Math.max(0, Math.min(state.trimDuration, v.currentTime));
    if (state.trimEnd <= state.trimStart + 0.05) {
      state.trimEnd = state.trimDuration;
    }
    updateTrimUI();
  };
  $('trimSetEndNowBtn').onclick = () => {
    const v = $('trimVideo');
    if (!v || !Number.isFinite(v.currentTime)) return;
    state.trimEnd = Math.max(0, Math.min(state.trimDuration, v.currentTime));
    if (state.trimStart >= state.trimEnd - 0.05) {
      state.trimStart = 0;
    }
    updateTrimUI();
  };

  // Tool setup modal controls
  $('closeToolSetupModal').onclick = () => closeModal('toolSetupModal');
  $('toolSetupLaterBtn').onclick = () => closeModal('toolSetupModal');
  $('toolSetupLocateBtn').onclick = () => locateToolFromModal(state.toolSetupKind);
  $('toolSetupLocateProbeBtn').onclick = () => locateToolFromModal('ffprobe');
  $('toolSetupDownloadBtn').onclick = () => $('toolSetupDownloadBox').classList.remove('hidden');
  $('toolSetupOpenUrlBtn').onclick = () => {
    const url = TOOL_DOWNLOAD_URLS[state.toolSetupKind] || TOOL_DOWNLOAD_URLS.yt_dlp;
    invoke('OpenExternalURL', url).catch(() => {});
  };
  $('toolSetupOpenBinBtn').onclick = () => invoke('OpenBinFolder').catch(err => showMessage(err.message, 'error'));
  $('toolSetupRecheckBtn').onclick = async () => {
    const status = await invoke('CheckToolsStatus');
    await refreshEnvironment().catch(() => {});
    const kind = state.toolSetupKind;
    const ready = kind === 'ffmpeg'
      ? (status.ffmpeg?.exists && status.ffprobe?.exists)
      : Boolean(status[kind]?.exists);
    if (ready) {
      const p = status[kind]?.path || '';
      state.urlMissingPrompted = false;
      closeModal('toolSetupModal');
      showMessage(t('tool_setup.found_toast', { path: p }), 'ok');
    } else {
      showMessage(t('tool_setup.still_missing_toast'), 'error');
    }
  };

  // Confirmation modal controls
  $('confirmOkBtn').onclick = () => { closeModal('confirmModal'); state.confirmResolve?.(true); };
  $('confirmCancelBtn').onclick = () => { closeModal('confirmModal'); state.confirmResolve?.(false); };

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

  document.querySelectorAll('[data-close-modal]').forEach(x => x.onclick = () => {
    if (x.dataset.closeModal === 'trimModal' && state.trimBusy) return;
    closeModal(x.dataset.closeModal);
  });
  $('closeFormatsModal').onclick = () => closeModal('formatsModal');
  $('closeResultModal').onclick = () => closeModal('resultModal');
  $('showResultBtn').onclick = () => openResultModal(state.lastResult || state.availableResults[0]);

  $('modalOpenFileBtn').onclick = () => state.lastResult && invoke('OpenFile', state.lastResult.file).catch(err => showMessage(err.message, 'error'));
  $('modalOpenFolderBtn').onclick = () => state.lastResult && invoke('OpenFolder', state.lastResult.folder).catch(err => showMessage(err.message, 'error'));

  $('clearLogBtn').onclick = () => invoke('ClearLogs').then(() => {
    closeJobLog(true);
    return refreshLogs();
  }).catch(err => showMessage(err.message, 'error'));
  $('refreshEnvBtn').onclick = () => refreshEnvironment().catch(err => showMessage(err.message, 'error'));

  document.querySelectorAll('[data-tool]').forEach(btn => {
    btn.onclick = () => runToolAction(btn);
  });

  $('clearHistoryBtn').onclick = () => invoke('ClearHistory').then(() => Promise.all([loadHistory(), loadAvailableResults()])).catch(err => showMessage(err.message, 'error'));
  $('historyBody').onclick = e => {
    const copyUrlBtn = e.target.closest('[data-copy-history-url]');
    if (copyUrlBtn) {
      const h = cachedHistoryItems[+copyUrlBtn.dataset.copyHistoryUrl];
      if (h?.url) {
        copyTextToClipboard(h.url)
          .then(() => showMessage(t('history.url_copied'), 'ok'))
          .catch(err => showMessage(err.message, 'error'));
      }
      return;
    }
    const repeatBtn = e.target.closest('[data-repeat]');
    if (repeatBtn) {
      const h = cachedHistoryItems[+repeatBtn.dataset.repeat];
      if (h) applyHistoryItemToHome(h);
      return;
    }
    const fmtBtn = e.target.closest('[data-repeat-formats]');
    if (fmtBtn) {
      const h = cachedHistoryItems[+fmtBtn.dataset.repeatFormats];
      if (h) {
        applyHistoryItemToHome(h);
        requestFormats().catch(() => {});
      }
    }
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

  window.runtime.EventsOn('app_update', payload => {
    if (!payload || !payload.stage) return;
    if (payload.stage === 'error') {
      state.updateInProgress = false;
    }
    setAppUpdateModalState(payload.stage, payload);
  });
}

(async () => {
  I18n.onChange(onLanguageChanged);
  const [locales, cfg, appVer] = await Promise.all([
    invoke('GetAvailableLocales').catch(() => [{ code: 'ru', name: 'Russian', native_name: 'Русский' }]),
    loadConfig(),
    invoke('GetAppVersion').catch(() => '0.1.0')
  ]);
  $('appVersionText').textContent = `v${appVer}`;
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
  await checkStartupTools();
  setTimeout(() => { checkAppUpdates(true).catch(() => {}); }, 1500);
})().catch(e => showMessage(e.message, 'error'));
