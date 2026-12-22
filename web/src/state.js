/**
 * Lightweight reactive state store + zero-alert/confirm/prompt modal & toast UI helpers.
 * Pure DOM node construction only; strictly zero secret persistence in browser storage.
 */

import { t } from './i18n.js';

const listeners = new Map();

export const store = {
  view: 'chat', // 'chat' | 'rooms' | 'characters' | 'worldinfo' | 'presets' | 'sync' | 'pocketagent' | 'extensions'
  mobileDrawerOpen: false,

  health: { ok: false, status: 'connecting', version: '' },
  settings: {},
  secrets: [],
  engines: {
    loaded: false,
    detected: { codex: false, claude: false, grok: false, agy: false },
    routing: {},
    raw: null,
  },

  characters: [],
  activeCharacterAvatar: null,
  activeCharacter: null,

  chats: [],
  activeChatFile: null,
  chatHeader: {},
  messages: [],
  chatSize: 0,
  chatTailHash: '',

  rooms: [],
  activeRoomId: null,
  roomStreaming: false,

  worlds: [],
  activeWorldName: null,
  activeWorldData: null,

  presets: [],
  activePresetName: null,
  activePresetData: null,

  syncStatus: null,
  extensionsEnabled: true,
  extensions: [],
  extensionsDirs: { local: '', global: '' },
  serverPlugins: { status: null, discovered: [] },
  pocketAgentStatus: null,

  agentDrawerOpen: false,
  agentBusy: false,
  agentHistory: [],

  streaming: false,
  generationEpoch: 0,
  abortController: null,
  enterToSend: true,
};

/**
 * Subscribe to a named store event (or '*' for any change).
 * @param {string} event
 * @param {(payload?: any) => void} fn
 * @returns {() => void}
 */
export function onState(event, fn) {
  if (!listeners.has(event)) {
    listeners.set(event, new Set());
  }
  listeners.get(event).add(fn);
  return () => {
    listeners.get(event)?.delete(fn);
  };
}

/**
 * Emit a store event.
 * @param {string} event
 * @param {any} [payload]
 */
export function emitState(event, payload) {
  const set = listeners.get(event);
  if (set) {
    for (const fn of set) {
      fn(payload);
    }
  }
  if (event !== '*') {
    const anySet = listeners.get('*');
    if (anySet) {
      for (const fn of anySet) {
        fn({ event, payload });
      }
    }
  }
}

/**
 * Helper to create an element cleanly with attributes and text/children.
 * @param {string} tag
 * @param {Record<string, any>} [props]
 * @param  {...(Node|string|null|undefined|false)} children
 * @returns {HTMLElement}
 */
export function el(tag, props = null, ...children) {
  const node = document.createElement(tag);
  if (props) {
    for (const [k, v] of Object.entries(props)) {
      if (v === null || v === undefined || v === false) continue;
      if (k === 'className') {
        node.className = String(v);
      } else if (k === 'textContent') {
        node.textContent = String(v);
      } else if (k === 'dataset' && typeof v === 'object') {
        for (const [dk, dv] of Object.entries(v)) {
          if (dv !== undefined && dv !== null) {
            node.dataset[dk] = String(dv);
          }
        }
      } else if (k === 'style' && typeof v === 'object') {
        for (const [sk, sv] of Object.entries(v)) {
          node.style.setProperty(sk, String(sv));
        }
      } else if (k.startsWith('on') && typeof v === 'function') {
        node.addEventListener(k.slice(2).toLowerCase(), v);
      } else if (k in node && k !== 'list' && k !== 'type' && k !== 'form') {
        node[k] = v;
      } else {
        node.setAttribute(k, v === true ? '' : String(v));
      }
    }
  }
  for (const child of children) {
    if (child === null || child === undefined || child === false) continue;
    if (typeof child === 'string' || typeof child === 'number') {
      node.appendChild(document.createTextNode(String(child)));
    } else {
      node.appendChild(child);
    }
  }
  return node;
}

/**
 * Show a non-blocking toast notification.
 * @param {string} message
 * @param {'info'|'success'|'warn'|'error'} [type]
 * @param {number} [durationMs]
 */
export function showToast(message, type = 'info', durationMs = 3400) {
  const root = document.getElementById('vw-toast-root');
  if (!root) return;

  const toast = el('div', { className: `vw-toast is-${type}` });
  const text = el('span', { textContent: String(message) });
  const closeBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-xs vw-btn-ghost',
    textContent: '×',
    'aria-label': t('Dismiss notification'),
  });

  let removed = false;
  const dismiss = () => {
    if (removed) return;
    removed = true;
    toast.remove();
  };

  closeBtn.addEventListener('click', dismiss);
  toast.appendChild(text);
  toast.appendChild(closeBtn);
  root.appendChild(toast);

  if (durationMs > 0) {
    setTimeout(dismiss, durationMs);
  }
}

/**
 * Opens a custom accessible modal with arbitrary DOM body & footer buttons.
 * @param {{ title: string, body: Node, footer?: Node[], large?: boolean, onClose?: () => void }} opts
 * @returns {{ close: () => void }}
 */
export function openModal(opts) {
  const root = document.getElementById('vw-modal-root');
  if (!root) return { close: () => {} };

  const backdrop = el('div', { className: 'vw-modal-backdrop', role: 'dialog', 'aria-modal': 'true' });
  const modal = el('div', { className: opts.large ? 'vw-modal vw-modal-lg' : 'vw-modal' });

  let closed = false;
  const close = () => {
    if (closed) return;
    closed = true;
    document.removeEventListener('keydown', onKey);
    backdrop.remove();
    if (typeof opts.onClose === 'function') {
      opts.onClose();
    }
  };

  const onKey = (ev) => {
    if (ev.key === 'Escape') {
      ev.preventDefault();
      close();
    }
  };
  document.addEventListener('keydown', onKey);

  backdrop.addEventListener('click', (ev) => {
    if (ev.target === backdrop) {
      close();
    }
  });

  const head = el(
    'div',
    { className: 'vw-modal-head' },
    el('span', { textContent: opts.title }),
    el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs vw-btn-ghost',
      textContent: '×',
      title: t('Close'),
      'aria-label': t('Close'),
      onClick: close,
    }),
  );

  const bodyWrap = el('div', { className: 'vw-modal-body' });
  if (opts.body) {
    bodyWrap.appendChild(opts.body);
  }

  modal.appendChild(head);
  modal.appendChild(bodyWrap);

  if (opts.footer && opts.footer.length > 0) {
    const foot = el('div', { className: 'vw-modal-foot' }, ...opts.footer);
    modal.appendChild(foot);
  }

  backdrop.appendChild(modal);
  root.appendChild(backdrop);
  return { close };
}

/**
 * In-app confirmation modal (replaces blocking browser confirm dialogs).
 * @param {{ title: string, message: string, confirmText?: string, cancelText?: string, danger?: boolean }} opts
 * @returns {Promise<boolean>}
 */
export function showConfirm(opts) {
  return new Promise((resolve) => {
    let settled = false;
    const finish = (val) => {
      if (settled) return;
      settled = true;
      resolve(val);
    };

    const body = el('div', { textContent: opts.message });
    const cancelBtn = el('button', {
      type: 'button',
      className: 'vw-btn',
      textContent: opts.cancelText || t('Cancel'),
    });
    const okBtn = el('button', {
      type: 'button',
      className: opts.danger ? 'vw-btn vw-btn-danger' : 'vw-btn vw-btn-primary',
      textContent: opts.confirmText || t('Confirm'),
    });

    const handle = openModal({
      title: opts.title || t('Confirm Action'),
      body,
      footer: [cancelBtn, okBtn],
      onClose: () => finish(false),
    });

    cancelBtn.addEventListener('click', () => {
      finish(false);
      handle.close();
    });
    okBtn.addEventListener('click', () => {
      finish(true);
      handle.close();
    });
    okBtn.focus();
  });
}

/**
 * In-app text input modal (replaces blocking browser input dialogs).
 * @param {{ title: string, label?: string, placeholder?: string, initialValue?: string, confirmText?: string }} opts
 * @returns {Promise<string|null>}
 */
export function showPromptModal(opts) {
  return new Promise((resolve) => {
    let settled = false;
    const finish = (val) => {
      if (settled) return;
      settled = true;
      resolve(val);
    };

    const input = el('input', {
      type: 'text',
      className: 'vw-input',
      placeholder: opts.placeholder || '',
      value: opts.initialValue || '',
    });

    const form = el(
      'form',
      { className: 'vw-field' },
      opts.label ? el('label', { className: 'vw-field-label', textContent: opts.label }) : null,
      input,
    );

    const cancelBtn = el('button', {
      type: 'button',
      className: 'vw-btn',
      textContent: opts.cancelText || t('Cancel'),
    });
    const okBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-primary',
      textContent: opts.confirmText || t('OK'),
    });

    const handle = openModal({
      title: opts.title || t('Input'),
      body: form,
      footer: [cancelBtn, okBtn],
      onClose: () => finish(null),
    });

    const submit = () => {
      const value = input.value.trim();
      finish(value || null);
      handle.close();
    };

    form.addEventListener('submit', (ev) => {
      ev.preventDefault();
      submit();
    });
    cancelBtn.addEventListener('click', () => {
      finish(null);
      handle.close();
    });
    okBtn.addEventListener('click', submit);

    requestAnimationFrame(() => {
      input.focus();
      input.select();
    });
  });
}

/**
 * Extracts active user persona name from settings.json with SillyTavern compatibility.
 */
export function getUserName() {
  return (
    store.settings?.name1 ||
    store.settings?.username ||
    store.settings?.power_user?.persona_name ||
    'User'
  );
}

/**
 * Extracts active user persona description from settings.json.
 */
export function getUserPersona() {
  return (
    store.settings?.persona_description ||
    store.settings?.power_user?.persona_description ||
    ''
  );
}

/**
 * Extracts active global World Info book names from settings.json.
 * @returns {string[]}
 */
export function getGlobalActiveWorlds() {
  const arr = store.settings?.world_info_settings?.world_info?.globalSelect;
  return Array.isArray(arr) ? arr.filter((x) => typeof x === 'string') : [];
}

/**
 * Extracts active OpenAI preset name from settings.json.
 */
export function getActivePresetName() {
  return (
    store.activePresetName ||
    store.settings?.oai_settings?.preset_settings_openai ||
    store.presets[0] ||
    'Default'
  );
}

const PRESET_SYNC_KEYS = [
  'prompts',
  'prompt_order',
  'temperature',
  'temp_openai',
  'top_p',
  'top_p_openai',
  'frequency_penalty',
  'freq_pen_openai',
  'presence_penalty',
  'pres_pen_openai',
  'openai_max_context',
  'openai_max_tokens',
  'stream_openai',
  'custom_prompt_post_processing',
  'squash_system_messages',
  'assistant_prefill',
  'wi_format',
  'scenario_format',
  'personality_format',
  'show_thoughts',
  'function_calling',
];

/**
 * Syncs non-connection SillyTavern preset fields (including extensions.SPreset, prompts,
 * post-processing, and sampling parameters) onto store.activePresetData and
 * store.settings.oai_settings without clobbering active CLI/provider connection routing.
 * @param {Record<string, any>|null} presetData
 * @param {string} [presetName]
 */
export function syncActivePresetToSettings(presetData, presetName) {
  if (presetName) {
    store.activePresetName = presetName;
  }
  if (!presetData || typeof presetData !== 'object') {
    return;
  }
  store.activePresetData = presetData;
  const settings = (store.settings ??= {});
  const oai = (settings.oai_settings ??= {});
  if (presetName) {
    oai.preset_settings_openai = presetName;
  }
  for (const key of PRESET_SYNC_KEYS) {
    if (Object.hasOwn(presetData, key) && presetData[key] !== undefined) {
      oai[key] = presetData[key];
    }
  }
  if (Number.isFinite(presetData.temperature) && !Number.isFinite(presetData.temp_openai)) {
    oai.temp_openai = presetData.temperature;
  }
  if (presetData.extensions && typeof presetData.extensions === 'object') {
    oai.extensions = structuredClone(presetData.extensions);
  } else if (oai.extensions) {
    delete oai.extensions;
  }
}

/**
 * Canonicalizes a provider identifier to match Go backend llm.NormalizeProvider.
 * @param {string} raw
 */
export function normalizeProviderId(raw) {
  const v = String(raw || '').trim().toLowerCase();
  switch (v) {
    case '':
    case 'openai':
    case 'oai':
    case 'openai-compatible':
      return 'openai';
    case 'codex':
    case 'codex-cli':
      return 'codex';
    case 'anthropic':
    case 'claude':
    case 'anthropic-compatible':
      return 'anthropic';
    case 'claude-cli':
    case 'claude-code':
      return 'claude-cli';
    case 'grok':
    case 'grok-cli':
    case 'xai':
      return 'grok-cli';
    case 'agy':
    case 'agy-cli':
      return 'agy-cli';
    case 'google':
    case 'gemini':
    case 'makersuite':
    case 'googleai':
    case 'palm':
      return 'google';
    case 'openrouter':
    case 'deepseek':
    case 'ollama':
    case 'custom':
      return v;
    default:
      return 'custom';
  }
}

/**
 * Reports whether the provider uses a local CLI direct login/config profile
 * (isolated from imported SillyTavern custom_model, custom_url, and reverse_proxy).
 * @param {string} provider
 */
export function isDirectCliProvider(provider) {
  const norm = normalizeProviderId(provider);
  return norm === 'codex' || norm === 'claude-cli' || norm === 'agy-cli' || norm === 'grok-cli';
}

/**
 * Returns the provider-scoped model stored in settings.json without leaking models across engines.
 * Blank string lets the local CLI use its own native default (e.g. ~/.codex/config.toml).
 * @param {Record<string, any>} settings
 * @param {string} provider
 */
export function getStoredModelForProvider(settings, provider) {
  const s = settings || {};
  const oai = s.oai_settings || {};
  const pid = normalizeProviderId(provider);
  const topProvider = s.provider ? normalizeProviderId(s.provider) : '';
  const sameTopModel = topProvider === pid ? String(s.model || '').trim() : '';

  switch (pid) {
    case 'codex':
      return String(oai.codex_model || sameTopModel || '').trim();
    case 'claude-cli':
      return String(oai.claude_cli_model || sameTopModel || '').trim();
    case 'agy-cli':
      return String(oai.agy_model || sameTopModel || '').trim();
    case 'grok-cli':
      return String(oai.grok_model || sameTopModel || '').trim();
    case 'anthropic':
      return String(oai.claude_model || sameTopModel || 'claude-sonnet-4-6').trim();
    case 'google':
      return String(oai.google_model || sameTopModel || 'default').trim();
    case 'openrouter': {
      const m = String(oai.openrouter_model || sameTopModel || '').trim();
      return m.toLowerCase() === 'or_website' ? '' : m;
    }
    case 'deepseek':
      return String(oai.deepseek_model || sameTopModel || 'deepseek-chat').trim();
    case 'custom':
    case 'ollama':
      return String(oai.custom_model || sameTopModel || '').trim();
    case 'openai':
    default:
      return String(oai.openai_model || sameTopModel || '').trim();
  }
}

/**
 * Returns the provider-scoped Base URL without leaking dead custom_url or reverse_proxy into direct CLIs.
 * @param {Record<string, any>} settings
 * @param {string} provider
 */
export function getStoredBaseUrlForProvider(settings, provider) {
  const s = settings || {};
  const oai = s.oai_settings || {};
  const pid = normalizeProviderId(provider);
  const topProvider = s.provider ? normalizeProviderId(s.provider) : '';
  const sameTopUrl = topProvider === pid ? String(s.base_url || '').trim() : '';

  if (isDirectCliProvider(pid)) {
    return sameTopUrl;
  }
  if (pid === 'custom' || pid === 'ollama') {
    return String(sameTopUrl || oai.custom_url || '').trim();
  }
  return String(sameTopUrl || oai.reverse_proxy || '').trim();
}

/**
 * Resolves the active connection profile consistently for both Chat and Presets/Engines views.
 * @param {Record<string, any>} [settings]
 */
export function resolveActiveConnection(settings = store.settings) {
  const s = settings || {};
  const oai = s.oai_settings || {};
  const provider = normalizeProviderId(oai.chat_completion_source || s.provider || 'codex');
  const model = getStoredModelForProvider(s, provider);
  const baseUrl = getStoredBaseUrlForProvider(s, provider);
  const sandbox = s.sandbox || oai.codex_sandbox || 'danger-full-access';
  const workDir = s.work_dir || oai.work_dir || '';
  const reasoningEffort = s.reasoning_effort || oai.reasoning_effort || '';
  return { provider, model, baseUrl, sandbox, workDir, reasoningEffort };
}
