/**
 * VoidWaifu Multi-Language (i18n) Module — SillyTavern-Compatible 17-Locale Engine.
 * - Zero dependencies, lazy-loaded JSON dictionaries with in-memory Map cache.
 * - English ("en") is the source key language and requires zero network fetches.
 * - Persists user language choice to server settings.json (`language` field), never browser storage.
 * - Supports automatic RTL direction switching for Arabic (`ar-sa`).
 */

import { patchSettings } from './api.js';

/**
 * Fallback language catalog (pure English display labels; replaced at boot by /assets/locales/lang.json).
 * Matches the 17 SillyTavern-compatible locales 1:1.
 * @type {ReadonlyArray<{ lang: string, display: string }>}
 */
export const SUPPORTED_LANGUAGES = Object.freeze([
  { lang: 'en', display: 'English' },
  { lang: 'zh-cn', display: 'Chinese (Simplified)' },
  { lang: 'zh-tw', display: 'Chinese (Traditional)' },
  { lang: 'ja-jp', display: 'Japanese' },
  { lang: 'ko-kr', display: 'Korean' },
  { lang: 'de-de', display: 'German' },
  { lang: 'fr-fr', display: 'French' },
  { lang: 'es-es', display: 'Spanish' },
  { lang: 'ru-ru', display: 'Russian' },
  { lang: 'pt-pt', display: 'Portuguese' },
  { lang: 'it-it', display: 'Italian' },
  { lang: 'nl-nl', display: 'Dutch' },
  { lang: 'uk-ua', display: 'Ukrainian' },
  { lang: 'vi-vn', display: 'Vietnamese' },
  { lang: 'th-th', display: 'Thai' },
  { lang: 'ar-sa', display: 'Arabic' },
  { lang: 'is-is', display: 'Icelandic' },
]);

const SUPPORTED_SET = new Set(SUPPORTED_LANGUAGES.map((item) => item.lang));

const PREFIX_MAP = Object.freeze({
  en: 'en',
  zh: 'zh-cn',
  ja: 'ja-jp',
  ko: 'ko-kr',
  de: 'de-de',
  fr: 'fr-fr',
  es: 'es-es',
  ru: 'ru-ru',
  pt: 'pt-pt',
  it: 'it-it',
  nl: 'nl-nl',
  uk: 'uk-ua',
  vi: 'vi-vn',
  th: 'th-th',
  ar: 'ar-sa',
  is: 'is-is',
});

const RTL_LOCALES = new Set(['ar-sa']);

/** @type {Map<string, Record<string, string>>} */
const localeCache = new Map([['en', {}]]);

/** @type {Set<(lang: string) => void>} */
const changeListeners = new Set();

/** @type {Array<{ lang: string, display: string }>} */
let availableLanguages = SUPPORTED_LANGUAGES.map((item) => ({ ...item }));
let manifestLoaded = false;

let currentLang = 'en';
/** @type {Record<string, string>} */
let activeDict = {};
let switchEpoch = 0;

/**
 * Resolves a raw BCP-47 / SillyTavern language tag to a supported code, or null if unsupported.
 * @param {string|null|undefined} code
 * @returns {string|null}
 */
function matchLanguage(code) {
  if (!code || typeof code !== 'string') return null;
  const cleaned = code.trim().toLowerCase().replace(/_/g, '-');
  if (!cleaned) return null;

  if (SUPPORTED_SET.has(cleaned)) {
    return cleaned;
  }

  // Handle Traditional Chinese regional/script subtags explicitly
  if (
    cleaned === 'zh-tw' ||
    cleaned === 'zh-hk' ||
    cleaned === 'zh-mo' ||
    cleaned === 'zh-hant' ||
    cleaned.startsWith('zh-hant-') ||
    cleaned.startsWith('zh-tw-') ||
    cleaned.startsWith('zh-hk-') ||
    cleaned.startsWith('zh-mo-')
  ) {
    return 'zh-tw';
  }

  // Handle Simplified Chinese regional/script subtags
  if (
    cleaned === 'zh-cn' ||
    cleaned === 'zh-sg' ||
    cleaned === 'zh-hans' ||
    cleaned.startsWith('zh-hans-') ||
    cleaned.startsWith('zh-')
  ) {
    return 'zh-cn';
  }

  const primary = cleaned.split('-')[0];
  if (Object.prototype.hasOwnProperty.call(PREFIX_MAP, primary)) {
    return PREFIX_MAP[primary];
  }

  return null;
}

/**
 * Normalizes any language tag or short prefix to one of the 17 supported codes (defaults to 'en').
 * @param {string|null|undefined} code
 * @returns {string}
 */
export function normalizeLanguage(code) {
  return matchLanguage(code) || 'en';
}

/**
 * Detects the best supported language from the browser's navigator preferences.
 * @returns {string}
 */
export function detectBrowserLanguage() {
  if (typeof navigator === 'undefined') return 'en';
  const candidates = [];
  if (Array.isArray(navigator.languages)) {
    candidates.push(...navigator.languages);
  }
  if (navigator.language) {
    candidates.push(navigator.language);
  }
  for (const cand of candidates) {
    const matched = matchLanguage(cand);
    if (matched) return matched;
  }
  return 'en';
}

/**
 * Fetches /assets/locales/lang.json once to populate native display names.
 * @returns {Promise<Array<{ lang: string, display: string }>>}
 */
async function loadLanguagesManifest() {
  if (manifestLoaded) return availableLanguages;
  try {
    const res = await fetch('/assets/locales/lang.json', {
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
    });
    if (res.ok) {
      const data = await res.json();
      if (Array.isArray(data) && data.length > 0) {
        const valid = data
          .filter((item) => item && typeof item.lang === 'string' && typeof item.display === 'string')
          .map((item) => ({ lang: normalizeLanguage(item.lang), display: item.display }));
        if (valid.length > 0) {
          availableLanguages = valid;
          manifestLoaded = true;
        }
      }
    }
  } catch {
    // Keep English fallback catalog silently
  }
  return availableLanguages;
}

/**
 * Lazy-loads a single locale JSON dictionary with in-memory Map caching.
 * English ('en') returns an empty dictionary with zero network fetches.
 * @param {string} lang
 * @returns {Promise<Record<string, string>>}
 */
export async function loadLocale(lang) {
  const target = normalizeLanguage(lang);
  if (target === 'en') {
    return {};
  }
  if (localeCache.has(target)) {
    return localeCache.get(target);
  }

  try {
    const res = await fetch(`/assets/locales/${encodeURIComponent(target)}.json`, {
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
    });
    if (!res.ok) {
      return {};
    }
    const parsed = await res.json();
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      localeCache.set(target, parsed);
      return parsed;
    }
  } catch {
    // Fall back to English keys if locale fetch fails
  }
  return {};
}

/**
 * Applies DOM language & text direction attributes.
 * @param {string} lang
 */
function applyDocumentLocale(lang) {
  if (typeof document === 'undefined' || !document.documentElement) return;
  document.documentElement.lang = lang;
  document.documentElement.dir = RTL_LOCALES.has(lang) ? 'rtl' : 'ltr';
}

/**
 * Switches the active UI language, updates <html lang/dir>, notifies subscribers,
 * and optionally persists `{ language }` to SillyTavern-compatible settings.json.
 * @param {string} lang
 * @param {boolean} [persist]
 * @returns {Promise<string>}
 */
export async function setLanguage(lang, persist = false) {
  const target = normalizeLanguage(lang);
  const myEpoch = ++switchEpoch;

  const dict = await loadLocale(target);
  if (myEpoch !== switchEpoch) {
    return currentLang;
  }

  currentLang = target;
  activeDict = dict || {};
  applyDocumentLocale(target);

  for (const fn of changeListeners) {
    try {
      fn(target);
    } catch {
      // Isolate subscriber errors
    }
  }

  if (persist) {
    patchSettings({ language: target }).catch(() => {});
  }

  return target;
}

/**
 * Initializes i18n before first view mount: loads lang.json + active locale in parallel.
 * @param {string} [preferredLang]
 * @returns {Promise<string>}
 */
export async function initI18n(preferredLang = '') {
  const target = matchLanguage(preferredLang) || detectBrowserLanguage();
  const [, dict] = await Promise.all([
    loadLanguagesManifest(),
    loadLocale(target),
  ]);
  currentLang = target;
  activeDict = dict || {};
  applyDocumentLocale(target);
  return currentLang;
}

/**
 * Translates an English key using the active locale dictionary with optional `${var}` interpolation.
 * Falls back cleanly to the English key if missing.
 * @param {string} key
 * @param {Record<string, string|number|boolean|null|undefined>} [vars]
 * @returns {string}
 */
export function t(key, vars) {
  const source = String(key ?? '');
  const translated =
    activeDict &&
    Object.prototype.hasOwnProperty.call(activeDict, source) &&
    typeof activeDict[source] === 'string' &&
    activeDict[source].length > 0
      ? activeDict[source]
      : source;

  if (!vars || typeof vars !== 'object') {
    return translated;
  }

  return translated.replace(/\$\{([a-zA-Z0-9_]+)\}/g, (match, name) => {
    if (Object.prototype.hasOwnProperty.call(vars, name) && vars[name] !== undefined && vars[name] !== null) {
      return String(vars[name]);
    }
    return match;
  });
}

/**
 * Returns the active normalized language code (e.g. 'en', 'zh-cn').
 * @returns {string}
 */
export function getLanguage() {
  return currentLang;
}

/**
 * Returns the catalog of supported languages with native display names.
 * @returns {Array<{ lang: string, display: string }>}
 */
export function getLanguages() {
  return availableLanguages.map((item) => ({ ...item }));
}

/**
 * Registers a listener called whenever setLanguage completes.
 * @param {(lang: string) => void} fn
 * @returns {() => void}
 */
export function onLanguageChange(fn) {
  changeListeners.add(fn);
  return () => {
    changeListeners.delete(fn);
  };
}
