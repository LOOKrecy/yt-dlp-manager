/* Lightweight extensible i18n engine. Drop a <lang>.json into frontend/locales/ to add a language. */
const I18n = (() => {
  const cache = new Map();
  let locales = [{ code: 'ru', name: 'Russian', native_name: 'Русский' }];
  let current = 'ru';
  let fallback = 'ru';
  let listeners = [];

  function resolve(obj, path) {
    if (!obj || !path) return undefined;
    return path.split('.').reduce((acc, part) => (acc != null && typeof acc === 'object' ? acc[part] : undefined), obj);
  }

  function interpolate(text, params) {
    if (typeof text !== 'string' || !params) return text;
    return text.replace(/\{(\w+)\}/g, (_, k) => (params[k] !== undefined ? String(params[k]) : `{${k}}`));
  }

  async function loadDict(code) {
    const norm = String(code || 'ru').toLowerCase();
    if (cache.has(norm)) return cache.get(norm);
    try {
      const resp = await fetch(`/locales/${encodeURIComponent(norm)}.json`);
      if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
      const dict = await resp.json();
      cache.set(norm, dict);
      return dict;
    } catch {
      return null;
    }
  }

  async function init(preferredLang, availableLocales) {
    if (Array.isArray(availableLocales) && availableLocales.length) {
      locales = availableLocales;
    }
    await loadDict(fallback);
    if (fallback !== 'en' && locales.some(l => l.code === 'en')) {
      await loadDict('en');
    }
    const target = locales.some(l => l.code === preferredLang) ? preferredLang : locales[0].code;
    await setLanguage(target, false);
    return current;
  }

  async function setLanguage(code, notify = true) {
    const norm = String(code || fallback).toLowerCase();
    const dict = await loadDict(norm);
    current = dict ? norm : fallback;
    document.documentElement.lang = current;
    applyDOM();
    if (notify) {
      listeners.forEach(fn => {
        try { fn(current); } catch {}
      });
    }
    return current;
  }

  function raw(key) {
    const activeDict = cache.get(current);
    let val = resolve(activeDict, key);
    if (val !== undefined) return val;
    const fbDict = cache.get(fallback);
    val = resolve(fbDict, key);
    if (val !== undefined) return val;
    const enDict = cache.get('en');
    return resolve(enDict, key);
  }

  function t(key, params) {
    const val = raw(key);
    if (typeof val === 'string') return interpolate(val, params);
    return key;
  }

  function applyDOM(root = document) {
    root.querySelectorAll('[data-i18n]').forEach(el => {
      el.textContent = t(el.dataset.i18n);
    });
    root.querySelectorAll('[data-i18n-placeholder]').forEach(el => {
      el.placeholder = t(el.dataset.i18nPlaceholder);
    });
    root.querySelectorAll('[data-i18n-title]').forEach(el => {
      el.title = t(el.dataset.i18nTitle);
    });
    root.querySelectorAll('[data-i18n-aria]').forEach(el => {
      el.setAttribute('aria-label', t(el.dataset.i18nAria));
    });
  }

  function getLanguage() { return current; }
  function getLocales() { return locales.slice(); }
  function onChange(fn) { listeners.push(fn); }

  return { init, setLanguage, t, raw, applyDOM, getLanguage, getLocales, onChange };
})();
