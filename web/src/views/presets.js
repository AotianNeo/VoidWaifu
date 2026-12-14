/**
 * VoidWaifu CLI Engine Router, OpenAI Preset Manager, Masked Secrets Vault & User Persona Panel.
 * 100% CLI-Engine-Only Architecture: every provider routes exclusively to local CLI binaries
 * (codex, claude, grok, agy) with zero direct HTTP LLM SDK calls.
 * Zero secret persistence in browser storage — secrets live exclusively on backend /api/v1/secrets.
 * Pure DOM APIs and custom in-app modals only.
 */

import * as api from '../api.js';
import {
  store,
  el,
  onState,
  emitState,
  showToast,
  showConfirm,
  showPromptModal,
  openModal,
  getUserName,
  getUserPersona,
  getActivePresetName,
} from '../state.js';
import { t } from '../i18n.js';

function getCliEngineRoutes() {
  return [
    {
      engine: 'codex',
      binary: 'codex',
      family: t('OpenAI / OpenAI-Compatible'),
      providers: 'openai, codex, openrouter, deepseek, ollama, custom',
      accentClass: 'vw-pill-cyan',
    },
    {
      engine: 'claude',
      binary: 'claude',
      family: t('Anthropic / Claude-Compatible'),
      providers: 'anthropic, claude, claude-cli',
      accentClass: 'vw-pill-violet',
    },
    {
      engine: 'grok',
      binary: 'grok',
      family: 'Grok / xAI',
      providers: 'grok, grok-cli, xai',
      accentClass: 'vw-pill-magenta',
    },
    {
      engine: 'agy',
      binary: 'agy',
      family: 'Antigravity / Google',
      providers: 'agy, agy-cli, google, gemini',
      accentClass: 'vw-pill-green',
    },
  ];
}

function getProviders() {
  return [
    { id: 'openai', label: t('OpenAI / OpenAI-Compatible (via codex CLI)'), engine: 'codex', secretKey: 'api_key_openai', defaultUrl: 'https://api.openai.com/v1', defaultModel: 'gpt-5.4' },
    { id: 'codex', label: t('Codex CLI Direct Login (via codex CLI)'), engine: 'codex', secretKey: 'api_key_openai', defaultUrl: 'https://api.openai.com/v1', defaultModel: 'gpt-5.3-codex' },
    { id: 'anthropic', label: t('Anthropic / Claude-Compatible (via claude CLI)'), engine: 'claude', secretKey: 'api_key_claude', defaultUrl: 'https://api.anthropic.com/v1', defaultModel: 'claude-sonnet-4-6' },
    { id: 'claude-cli', label: t('Claude Code CLI Direct Login (via claude CLI)'), engine: 'claude', secretKey: 'api_key_claude', defaultUrl: 'https://api.anthropic.com/v1', defaultModel: 'claude-sonnet-4-6' },
    { id: 'grok-cli', label: t('Grok / xAI (via grok CLI)'), engine: 'grok', secretKey: 'api_key_xai', defaultUrl: 'https://api.x.ai/v1', defaultModel: 'grok-4' },
    { id: 'agy-cli', label: t('Antigravity / Google (via agy CLI)'), engine: 'agy', secretKey: 'api_key_makersuite', defaultUrl: 'https://generativelanguage.googleapis.com/v1beta', defaultModel: 'default' },
    { id: 'google', label: t('Google / Gemini-Compatible (via agy CLI)'), engine: 'agy', secretKey: 'api_key_makersuite', defaultUrl: 'https://generativelanguage.googleapis.com/v1beta', defaultModel: 'default' },
    { id: 'openrouter', label: t('OpenRouter (via codex CLI)'), engine: 'codex', secretKey: 'api_key_openrouter', defaultUrl: 'https://openrouter.ai/api/v1', defaultModel: 'anthropic/claude-sonnet-4-6' },
    { id: 'deepseek', label: t('DeepSeek (via codex CLI)'), engine: 'codex', secretKey: 'api_key_deepseek', defaultUrl: 'https://api.deepseek.com/v1', defaultModel: 'deepseek-chat' },
    { id: 'ollama', label: t('Ollama Local (via codex CLI)'), engine: 'codex', secretKey: '', defaultUrl: 'http://127.0.0.1:11434/v1', defaultModel: 'llama3.2' },
    { id: 'custom', label: t('Custom OpenAI-Compatible (via codex CLI)'), engine: 'codex', secretKey: 'api_key_custom', defaultUrl: 'http://127.0.0.1:8080/v1', defaultModel: '' },
  ];
}

function getSecretSlots() {
  return [
    { key: 'api_key_openai', label: t('OpenAI / Codex Override (OPENAI_API_KEY)') },
    { key: 'api_key_claude', label: t('Anthropic / Claude Override (ANTHROPIC_API_KEY)') },
    { key: 'api_key_xai', label: t('Grok / xAI Override (XAI_API_KEY)') },
    { key: 'api_key_makersuite', label: t('Antigravity / Google Override (GEMINI_API_KEY)') },
    { key: 'api_key_openrouter', label: t('OpenRouter Override (via codex CLI)') },
    { key: 'api_key_deepseek', label: t('DeepSeek Override (via codex CLI)') },
    { key: 'api_key_custom', label: t('Custom Compatible Override (via codex CLI)') },
  ];
}

function getSandboxOptions() {
  return [
    { value: 'read-only', label: t('read-only (Safe Default — no file writes or shell mutations)') },
    { value: 'workspace-write', label: t('workspace-write (Allow workspace edits only)') },
    { value: 'danger-full-access', label: t('danger-full-access (Full local tool access)') },
  ];
}

function getReasoningEffortOptions() {
  return [
    { value: '', label: t('CLI Default') },
    { value: 'low', label: t('low (Fast reasoning)') },
    { value: 'medium', label: t('medium (Balanced reasoning)') },
    { value: 'high', label: t('high (Deep reasoning)') },
    { value: 'minimal', label: 'minimal' },
    { value: 'none', label: 'none' },
    { value: 'xhigh', label: 'xhigh' },
    { value: 'max', label: 'max' },
  ];
}

/**
 * Normalizes GET /api/v1/engines responses into { loaded, detected: { codex, claude, grok, agy }, routing, raw }.
 * @param {any} raw
 */
export function normalizeEngineStatus(raw) {
  const detected = { codex: false, claude: false, grok: false, agy: false };
  let routing = {};
  if (raw && typeof raw === 'object') {
    const src = (raw.engines && typeof raw.engines === 'object' && !Array.isArray(raw.engines))
      ? raw.engines
      : (raw.detected && typeof raw.detected === 'object' ? raw.detected : raw);

    if (Array.isArray(raw.engines)) {
      for (const item of raw.engines) {
        const name = String(item?.name || item?.engine || item?.id || '').toLowerCase().replace(/-cli$/, '');
        if (name in detected) {
          detected[name] = Boolean(item?.available ?? item?.installed ?? item?.ok);
        }
      }
    } else if (src && typeof src === 'object') {
      for (const key of ['codex', 'claude', 'grok', 'agy']) {
        const val = src[key] ?? src[`${key}-cli`];
        if (typeof val === 'boolean') {
          detected[key] = val;
        } else if (val && typeof val === 'object') {
          detected[key] = Boolean(val.available ?? val.installed ?? val.ok ?? val.path);
        }
      }
    }

    if (raw.routing && typeof raw.routing === 'object') {
      routing = raw.routing;
    } else if (raw.routing_table && typeof raw.routing_table === 'object') {
      routing = raw.routing_table;
    }
  }
  return { loaded: true, detected, routing, raw: raw || null };
}

function unwrapArray(res, ...keys) {
  if (Array.isArray(res)) return res;
  if (res && typeof res === 'object') {
    for (const k of keys) {
      if (Array.isArray(res[k])) return res[k];
    }
  }
  return [];
}

function getPromptOrderList(preset) {
  if (!preset) return [];
  if (!Array.isArray(preset.prompt_order)) {
    preset.prompt_order = [{ character_id: 100001, order: [] }];
  }
  let bucket = preset.prompt_order.find((b) => b && b.character_id === 100001)
    || preset.prompt_order.find((b) => b && b.character_id === 100000)
    || preset.prompt_order[0];
  if (!bucket) {
    bucket = { character_id: 100001, order: [] };
    preset.prompt_order.push(bucket);
  }
  if (!Array.isArray(bucket.order)) {
    bucket.order = [];
  }
  return bucket.order;
}

function defaultPresetTemplate() {
  return {
    temperature: 1.0,
    top_p: 1.0,
    frequency_penalty: 0,
    presence_penalty: 0,
    openai_max_context: 16384,
    openai_max_tokens: 1024,
    stream_openai: true,
    prompts: [
      {
        identifier: 'main',
        name: 'Main Prompt',
        system_prompt: true,
        role: 'system',
        content: 'Write {{char}}\'s next reply in a fictional roleplay chat between {{char}} and {{user}}.',
      },
      { identifier: 'worldInfoBefore', name: 'World Info (before)', system_prompt: true, marker: true },
      { identifier: 'personaDescription', name: 'Persona Description', system_prompt: true, marker: true },
      { identifier: 'charDescription', name: 'Char Description', system_prompt: true, marker: true },
      { identifier: 'charPersonality', name: 'Char Personality', system_prompt: true, marker: true },
      { identifier: 'scenario', name: 'Scenario', system_prompt: true, marker: true },
      { identifier: 'worldInfoAfter', name: 'World Info (after)', system_prompt: true, marker: true },
      { identifier: 'dialogueExamples', name: 'Chat Examples', system_prompt: true, marker: true },
      { identifier: 'chatHistory', name: 'Chat History', system_prompt: true, marker: true },
      {
        identifier: 'jailbreak',
        name: 'Post-History Instructions',
        system_prompt: true,
        role: 'system',
        content: '',
      },
    ],
    prompt_order: [
      {
        character_id: 100001,
        order: [
          { identifier: 'main', enabled: true },
          { identifier: 'worldInfoBefore', enabled: true },
          { identifier: 'personaDescription', enabled: true },
          { identifier: 'charDescription', enabled: true },
          { identifier: 'charPersonality', enabled: true },
          { identifier: 'scenario', enabled: true },
          { identifier: 'worldInfoAfter', enabled: true },
          { identifier: 'dialogueExamples', enabled: true },
          { identifier: 'chatHistory', enabled: true },
          { identifier: 'jailbreak', enabled: true },
        ],
      },
    ],
  };
}

export function createPresetsView() {
  let selectedPresetName = getActivePresetName();
  let presetData = null;
  let selectedPromptId = 'main';
  let promptFilterQuery = '';
  let mobileActiveTab = 'preset'; // 'preset' | 'engines'
  let fetchedModels = [];

  const root = el('div', { className: 'vw-view-split vw-presets-view', dataset: { mobileTab: mobileActiveTab } });

  // Mobile-only Segmented Switcher (Presets vs CLI Engines / Secrets / Persona)
  const mobileTabPresetBtn = el('button', {
    type: 'button',
    className: 'vw-presets-tab-btn is-active',
    dataset: { presetMobileTab: 'preset' },
    textContent: t('OpenAI Presets'),
    onClick: () => setMobileTab('preset'),
  });
  const mobileTabEnginesBtn = el('button', {
    type: 'button',
    className: 'vw-presets-tab-btn',
    dataset: { presetMobileTab: 'engines' },
    textContent: t('Engines'),
    onClick: () => setMobileTab('engines'),
  });
  const mobileTabBar = el('div', { className: 'vw-presets-mobile-tabs' }, mobileTabPresetBtn, mobileTabEnginesBtn);

  function setMobileTab(tab) {
    mobileActiveTab = tab === 'engines' ? 'engines' : 'preset';
    root.dataset.mobileTab = mobileActiveTab;
    mobileTabPresetBtn.classList.toggle('is-active', mobileActiveTab === 'preset');
    mobileTabEnginesBtn.classList.toggle('is-active', mobileActiveTab === 'engines');
  }

  // ============================================================
  // Left Pane: Presets List (Desktop)
  // ============================================================
  const leftPane = el('aside', { className: 'vw-pane-left vw-presets-left-pane' });
  const presetListEl = el('div', { className: 'vw-scroll-list' });

  const newPresetBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-primary vw-btn-sm',
    textContent: `+ ${t('New Preset')}`,
    onClick: () => handleCreatePreset(),
  });

  leftPane.appendChild(
    el('div', { className: 'vw-section-title' }, el('span', { textContent: t('OpenAI Presets') }), newPresetBtn),
  );
  leftPane.appendChild(presetListEl);

  // ============================================================
  // Center Pane: Sampler & Prompt Order Editor
  // ============================================================
  const mainPane = el('main', { className: 'vw-pane-main vw-presets-main-pane' });

  // ============================================================
  // Right Pane: API Connection, Secrets Vault & User Persona
  // ============================================================
  const rightPane = el('aside', { className: 'vw-pane-right vw-presets-right-pane' });

  root.appendChild(mobileTabBar);
  root.appendChild(leftPane);
  root.appendChild(mainPane);
  root.appendChild(rightPane);

  // ============================================================
  // Preset CRUD
  // ============================================================
  async function reloadPresets(selectName = null) {
    try {
      const res = await api.listPresets();
      const raw = unwrapArray(res, 'presets', 'items');
      store.presets = raw.map((p) => (typeof p === 'string' ? p : (p.name || ''))).filter(Boolean);
      emitState('presets');
      if (selectName) {
        await openPreset(selectName);
      } else {
        renderPresetList();
      }
    } catch (err) {
      showToast(err.message || t('Failed to list presets'), 'error');
    }
  }

  async function openPreset(name) {
    if (!name) return;
    selectedPresetName = name;
    renderPresetList();
    try {
      const data = await api.getPreset(name);
      presetData = data && typeof data === 'object' ? data : defaultPresetTemplate();
      if (!Array.isArray(presetData.prompts)) presetData.prompts = [];
      store.activePresetName = name;
      store.activePresetData = presetData;
      const order = getPromptOrderList(presetData);
      if (order.length > 0 && !presetData.prompts.some((p) => p.identifier === selectedPromptId)) {
        selectedPromptId = order[0].identifier;
      }
      renderPresetEditor();
    } catch (err) {
      showToast(err.message || t('Failed to load preset'), 'error');
    }
  }

  async function handleCreatePreset() {
    const name = await showPromptModal({
      title: t('Create OpenAI Preset'),
      label: t('Preset name'),
      placeholder: t('e.g. Claude-Roleplay-v2'),
      confirmText: t('Create'),
    });
    if (!name) return;
    const clean = name.replace(/\.json$/i, '').trim();
    if (!clean) return;
    try {
      const tpl = presetData ? structuredClone(presetData) : defaultPresetTemplate();
      await api.savePreset(clean, tpl);
      showToast(t('Created preset "${name}"', { name: clean }), 'success');
      await reloadPresets(clean);
    } catch (err) {
      showToast(err.message || t('Create preset failed'), 'error');
    }
  }

  async function handleSavePreset() {
    if (!selectedPresetName || !presetData) return;
    try {
      await api.savePreset(selectedPresetName, presetData);
      await activatePreset(selectedPresetName, true);
      showToast(t('Saved & activated preset "${name}"', { name: selectedPresetName }), 'success');
    } catch (err) {
      showToast(err.message || t('Failed to save preset'), 'error');
    }
  }

  async function activatePreset(name, silent = false) {
    const nextOai = {
      ...(store.settings.oai_settings || {}),
      preset_settings_openai: name,
    };
    try {
      const updated = await api.patchSettings({ oai_settings: nextOai });
      store.settings = updated && typeof updated === 'object' ? { ...store.settings, ...updated } : { ...store.settings, oai_settings: nextOai };
      store.activePresetName = name;
      emitState('settings');
      renderPresetList();
      if (!silent) showToast(t('Active preset: "${name}"', { name }), 'info');
    } catch (err) {
      showToast(err.message || t('Failed to set active preset'), 'error');
    }
  }

  async function handleDeletePreset() {
    if (!selectedPresetName) return;
    const ok = await showConfirm({
      title: t('Delete Preset'),
      message: t('Permanently delete preset "${name}"?', { name: selectedPresetName }),
      confirmText: t('Delete Preset'),
      danger: true,
    });
    if (!ok) return;
    try {
      await api.deletePreset(selectedPresetName);
      showToast(t('Deleted "${name}"', { name: selectedPresetName }), 'info');
      selectedPresetName = null;
      presetData = null;
      await reloadPresets(null);
      renderPresetEditor();
    } catch (err) {
      showToast(err.message || t('Delete failed'), 'error');
    }
  }

  // ============================================================
  // Rendering: Left Preset List & Center Editor
  // ============================================================
  function renderPresetList() {
    const frag = document.createDocumentFragment();
    const activeSettingName = store.settings?.oai_settings?.preset_settings_openai || '';

    if (store.presets.length === 0) {
      frag.appendChild(el('div', { className: 'vw-field-hint', textContent: t('No presets found.') }));
      presetListEl.replaceChildren(frag);
      return;
    }

    for (const name of store.presets) {
      const isSelected = name === selectedPresetName;
      const isActive = name === activeSettingName;

      frag.appendChild(
        el(
          'div',
          {
            className: isSelected ? 'vw-wi-book-item is-active' : 'vw-wi-book-item',
            onClick: () => openPreset(name),
          },
          el('span', { className: 'vw-char-name', textContent: name }),
          isActive ? el('span', { className: 'vw-pill vw-pill-magenta', textContent: t('ACTIVE') }) : null,
        ),
      );
    }

    presetListEl.replaceChildren(frag);
  }

  function makeNumberField(label, value, step, min, max, onChange) {
    const numInput = el('input', {
      type: 'number',
      className: 'vw-input vw-mono',
      step: String(step),
      min: String(min),
      max: String(max),
      value: String(value ?? 0),
    });
    numInput.addEventListener('input', () => {
      const parsed = Number(numInput.value);
      if (!Number.isNaN(parsed)) onChange(parsed);
    });
    return el(
      'div',
      { className: 'vw-field' },
      el('label', { className: 'vw-field-label', textContent: label }),
      numInput,
    );
  }

  function renderPresetEditor() {
    if (!selectedPresetName || !presetData) {
      mainPane.replaceChildren(
        el(
          'div',
          { className: 'vw-empty' },
          el('div', { className: 'vw-empty-title', textContent: t('OpenAI Preset Manager') }),
          el('div', { textContent: t('Select or create a preset to edit sampler parameters and prompt ordering.') }),
        ),
      );
      return;
    }

    const frag = document.createDocumentFragment();

    const activeSettingName = store.settings?.oai_settings?.preset_settings_openai || '';
    const isCurrentActive = selectedPresetName === activeSettingName;

    // Mobile-friendly sticky preset switcher + always-reachable Save bar
    const mobilePresetSelect = el('select', {
      className: 'vw-select vw-preset-mobile-select',
      'aria-label': t('OpenAI Presets'),
    });
    for (const pName of store.presets) {
      const label = pName === activeSettingName ? `★ ${pName}` : pName;
      const opt = el('option', { value: pName, textContent: label });
      if (pName === selectedPresetName) opt.selected = true;
      mobilePresetSelect.appendChild(opt);
    }
    mobilePresetSelect.addEventListener('change', () => {
      if (mobilePresetSelect.value && mobilePresetSelect.value !== selectedPresetName) {
        openPreset(mobilePresetSelect.value);
      }
    });

    const mobileNewBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-cyan',
      textContent: '+',
      title: t('New Preset'),
      'aria-label': t('New Preset'),
      onClick: () => handleCreatePreset(),
    });

    const setActiveBtn = el('button', {
      type: 'button',
      className: isCurrentActive ? 'vw-btn vw-btn-sm' : 'vw-btn vw-btn-sm vw-btn-cyan',
      textContent: isCurrentActive ? `★ ${t('ACTIVE')}` : t('Set Active'),
      onClick: () => activatePreset(selectedPresetName),
    });

    const savePresetBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-primary',
      textContent: t('Save Preset'),
      onClick: handleSavePreset,
    });

    const deletePresetBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-danger',
      textContent: t('Delete'),
      onClick: handleDeletePreset,
    });

    frag.appendChild(
      el(
        'div',
        { className: 'vw-preset-header-bar' },
        el(
          'div',
          { className: 'vw-preset-desktop-title vw-section-title' },
          el('span', { textContent: t('Preset: ${name}', { name: selectedPresetName }) }),
        ),
        el(
          'div',
          { className: 'vw-preset-mobile-picker' },
          mobilePresetSelect,
          mobileNewBtn,
        ),
        el('div', { className: 'vw-preset-header-actions' }, setActiveBtn, savePresetBtn, deletePresetBtn),
      ),
    );

    // Sampler Parameters Card (collapsible accordion with live compact summary on mobile, open on desktop)
    const streamToggle = el('input', {
      type: 'checkbox',
      checked: presetData.stream_openai !== false,
    });
    streamToggle.addEventListener('change', () => {
      presetData.stream_openai = streamToggle.checked;
    });

    const samplerSummaryPill = el('span', { className: 'vw-pill vw-pill-cyan vw-mono vw-sampler-summary-pill' });
    const updateSamplerSummary = () => {
      const temp = presetData.temperature ?? 1.0;
      const topP = presetData.top_p ?? 1.0;
      const maxCtx = presetData.openai_max_context ?? 8192;
      const maxTok = presetData.openai_max_tokens ?? 1024;
      samplerSummaryPill.textContent = `T ${temp} · P ${topP} · ${maxCtx}/${maxTok}`;
    };
    updateSamplerSummary();

    const samplerDetails = el(
      'details',
      { className: 'vw-card vw-preset-sampler-details', open: window.innerWidth > 860 },
      el(
        'summary',
        { className: 'vw-preset-sampler-summary' },
        el('span', { className: 'vw-preset-sampler-title', textContent: t('Sampler & Context Budget') }),
        samplerSummaryPill,
      ),
      el(
        'div',
        { className: 'vw-preset-sampler-body vw-field' },
        el(
          'div',
          { className: 'vw-row-wrap', style: { 'justify-content': 'space-between' } },
          el('label', { className: 'vw-toggle' }, streamToggle, t('Stream Responses (SSE)')),
        ),
        el(
          'div',
          { className: 'vw-sampler-grid' },
          makeNumberField(t('Temperature'), presetData.temperature ?? 1.0, 0.05, 0, 2, (v) => {
            presetData.temperature = v;
            updateSamplerSummary();
          }),
          makeNumberField(t('Top P'), presetData.top_p ?? 1.0, 0.01, 0, 1, (v) => {
            presetData.top_p = v;
            updateSamplerSummary();
          }),
          makeNumberField(t('Frequency Penalty'), presetData.frequency_penalty ?? 0, 0.05, -2, 2, (v) => {
            presetData.frequency_penalty = v;
          }),
          makeNumberField(t('Presence Penalty'), presetData.presence_penalty ?? 0, 0.05, -2, 2, (v) => {
            presetData.presence_penalty = v;
          }),
          makeNumberField(t('Max Context (Tokens)'), presetData.openai_max_context ?? 8192, 256, 512, 2000000, (v) => {
            presetData.openai_max_context = Math.round(v);
            updateSamplerSummary();
          }),
          makeNumberField(t('Max Response Tokens'), presetData.openai_max_tokens ?? 1024, 64, 16, 128000, (v) => {
            presetData.openai_max_tokens = Math.round(v);
            updateSamplerSummary();
          }),
        ),
      ),
    );
    frag.appendChild(samplerDetails);

    // Prompt Order + Prompt Editor Card
    const orderList = getPromptOrderList(presetData);
    const promptById = new Map((presetData.prompts || []).map((p) => [p.identifier, p]));

    const promptFilterInput = el('input', {
      type: 'search',
      className: 'vw-input vw-prompt-filter-input',
      value: promptFilterQuery,
      placeholder: t('Search'),
      'aria-label': t('Search'),
    });

    const orderContainer = el('div', { className: 'vw-prompt-order-list' });
    const promptDetailContainer = el('div', { className: 'vw-field vw-prompt-detail-inline' });

    const openPromptEditModal = (def, orderItem) => {
      if (!def || def.marker) {
        showToast(t('This is a dynamic SillyTavern insertion marker. Toggle or reorder it in Prompt Order to control where it appears.'), 'info');
        return;
      }

      const nameIn = el('input', { type: 'text', className: 'vw-input', value: String(def.name || '') });
      const roleSel = el('select', { className: 'vw-select' });
      for (const r of ['system', 'user', 'assistant']) {
        const opt = el('option', { value: r, textContent: r.toUpperCase() });
        if ((def.role || 'system') === r) opt.selected = true;
        roleSel.appendChild(opt);
      }
      const enabledChk = el('input', { type: 'checkbox', checked: Boolean(orderItem?.enabled) });
      const contentIn = el('textarea', {
        className: 'vw-textarea vw-mono vw-prompt-modal-textarea',
        rows: 12,
        value: String(def.content || ''),
        placeholder: t('Prompt content (supports {{char}}, {{user}}, {{persona}} macros)...'),
      });

      const syncDraftFromModal = () => {
        def.name = nameIn.value;
        def.role = roleSel.value;
        def.content = contentIn.value;
        if (orderItem) orderItem.enabled = enabledChk.checked;
      };
      nameIn.addEventListener('input', syncDraftFromModal);
      roleSel.addEventListener('change', syncDraftFromModal);
      enabledChk.addEventListener('change', syncDraftFromModal);
      contentIn.addEventListener('input', syncDraftFromModal);

      const body = el(
        'div',
        { className: 'vw-field' },
        el(
          'div',
          { className: 'vw-prompt-modal-meta' },
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Name') }), nameIn),
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Role') }), roleSel),
        ),
        el('label', { className: 'vw-toggle' }, enabledChk, t('Enabled')),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Prompt Template') }), contentIn),
      );

      const closeBtn = el('button', { type: 'button', className: 'vw-btn', textContent: t('Close') });
      const saveBtn = el('button', { type: 'button', className: 'vw-btn vw-btn-primary', textContent: t('Save Preset') });
      const footerBtns = [];

      if (!def.system_prompt) {
        const delPromptBtn = el('button', {
          type: 'button',
          className: 'vw-btn vw-btn-danger',
          style: { 'margin-inline-end': 'auto' },
          textContent: t('Delete'),
        });
        footerBtns.push(delPromptBtn);
        delPromptBtn.addEventListener('click', () => {
          const pIdx = presetData.prompts.findIndex((p) => p.identifier === def.identifier);
          if (pIdx >= 0) presetData.prompts.splice(pIdx, 1);
          const oIdx = orderList.findIndex((o) => o.identifier === def.identifier);
          if (oIdx >= 0) orderList.splice(oIdx, 1);
          promptById.delete(def.identifier);
          if (selectedPromptId === def.identifier) {
            selectedPromptId = orderList[0]?.identifier || '';
          }
          modal.close();
          renderOrderAndDetail();
        });
      }
      footerBtns.push(closeBtn, saveBtn);

      const modal = openModal({
        title: def.name || t('Edit Prompt: ${id}', { id: def.identifier }),
        body,
        footer: footerBtns,
        large: true,
      });

      closeBtn.addEventListener('click', () => {
        syncDraftFromModal();
        modal.close();
        renderOrderAndDetail();
      });

      saveBtn.addEventListener('click', async () => {
        syncDraftFromModal();
        saveBtn.disabled = true;
        await handleSavePreset();
        modal.close();
        renderOrderAndDetail();
      });
    };

    const renderOrderAndDetail = () => {
      const oFrag = document.createDocumentFragment();
      const q = promptFilterQuery.trim().toLowerCase();

      orderList.forEach((item, idx) => {
        const def = promptById.get(item.identifier) || { identifier: item.identifier, name: item.identifier, marker: true };
        if (q) {
          const hay = `${def.name || ''} ${item.identifier || ''} ${def.content || ''}`.toLowerCase();
          if (!hay.includes(q)) return;
        }
        const isSel = item.identifier === selectedPromptId;
        const rowCls = ['vw-prompt-row'];
        if (isSel) rowCls.push('is-selected');
        if (!item.enabled) rowCls.push('is-disabled');

        const chk = el('input', { type: 'checkbox', checked: Boolean(item.enabled) });
        chk.addEventListener('click', (ev) => ev.stopPropagation());
        chk.addEventListener('change', () => {
          item.enabled = chk.checked;
          renderOrderAndDetail();
        });

        const editBtn = !def.marker
          ? el('button', {
              type: 'button',
              className: 'vw-btn vw-btn-xs vw-btn-cyan vw-prompt-op-btn',
              textContent: '✎',
              title: t('Edit'),
              'aria-label': t('Edit'),
              onClick: (ev) => {
                ev.stopPropagation();
                selectedPromptId = item.identifier;
                openPromptEditModal(def, item);
              },
            })
          : null;

        const upBtn = el('button', {
          type: 'button',
          className: 'vw-btn vw-btn-xs vw-prompt-op-btn',
          textContent: '↑',
          disabled: idx === 0,
          onClick: (ev) => {
            ev.stopPropagation();
            const tmp = orderList[idx - 1];
            orderList[idx - 1] = orderList[idx];
            orderList[idx] = tmp;
            renderOrderAndDetail();
          },
        });

        const downBtn = el('button', {
          type: 'button',
          className: 'vw-btn vw-btn-xs vw-prompt-op-btn',
          textContent: '↓',
          disabled: idx === orderList.length - 1,
          onClick: (ev) => {
            ev.stopPropagation();
            const tmp = orderList[idx + 1];
            orderList[idx + 1] = orderList[idx];
            orderList[idx] = tmp;
            renderOrderAndDetail();
          },
        });

        oFrag.appendChild(
          el(
            'div',
            {
              className: rowCls.join(' '),
              onClick: () => {
                selectedPromptId = item.identifier;
                if (window.innerWidth <= 860) {
                  openPromptEditModal(def, item);
                } else {
                  renderOrderAndDetail();
                }
              },
            },
            el(
              'div',
              { className: 'vw-prompt-row-left' },
              chk,
              el('span', { className: 'vw-char-name vw-prompt-title', textContent: def.name || item.identifier }),
              def.marker
                ? el('span', { className: 'vw-pill vw-prompt-badge', textContent: t('MARKER') })
                : el('span', { className: 'vw-pill vw-pill-violet vw-prompt-badge', textContent: (def.role || 'system').toUpperCase() }),
            ),
            el('div', { className: 'vw-prompt-row-ops' }, editBtn, upBtn, downBtn),
          ),
        );
      });
      orderContainer.replaceChildren(oFrag);

      // Selected Prompt Editor (Desktop inline editor; mobile uses full-screen modal above)
      const activeDef = promptById.get(selectedPromptId);
      if (!activeDef) {
        promptDetailContainer.replaceChildren(el('div', { className: 'vw-field-hint', textContent: t('Select a prompt entry above to inspect or edit.') }));
        return;
      }

      if (activeDef.marker) {
        promptDetailContainer.replaceChildren(
          el(
            'div',
            { className: 'vw-card' },
            el('div', { className: 'vw-section-title', textContent: t('Dynamic Slot: ${name}', { name: activeDef.name || activeDef.identifier }) }),
            el('div', {
              className: 'vw-field-hint',
              textContent: t('This is a dynamic SillyTavern insertion marker. Toggle or reorder it in Prompt Order to control where it appears.'),
            }),
          ),
        );
        return;
      }

      const nameIn = el('input', { type: 'text', className: 'vw-input', value: String(activeDef.name || '') });
      nameIn.addEventListener('input', () => {
        activeDef.name = nameIn.value;
      });

      const roleSel = el('select', { className: 'vw-select' });
      for (const r of ['system', 'user', 'assistant']) {
        const opt = el('option', { value: r, textContent: r.toUpperCase() });
        if ((activeDef.role || 'system') === r) opt.selected = true;
        roleSel.appendChild(opt);
      }
      roleSel.addEventListener('change', () => {
        activeDef.role = roleSel.value;
      });

      const contentIn = el('textarea', {
        className: 'vw-textarea vw-mono',
        rows: 7,
        value: String(activeDef.content || ''),
        placeholder: t('Prompt content (supports {{char}}, {{user}}, {{persona}} macros)...'),
      });
      contentIn.addEventListener('input', () => {
        activeDef.content = contentIn.value;
      });

      promptDetailContainer.replaceChildren(
        el(
          'div',
          { className: 'vw-card vw-field' },
          el('div', { className: 'vw-section-title', textContent: t('Edit Prompt: ${id}', { id: activeDef.identifier }) }),
          el(
            'div',
            { className: 'vw-grid-2' },
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Name') }), nameIn),
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Role') }), roleSel),
          ),
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Prompt Template') }), contentIn),
        ),
      );
    };

    promptFilterInput.addEventListener('input', () => {
      promptFilterQuery = promptFilterInput.value;
      renderOrderAndDetail();
    });

    const addCustomPromptBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs vw-btn-cyan',
      textContent: `+ ${t('Custom Prompt')}`,
      onClick: async () => {
        const title = await showPromptModal({
          title: t('Add Custom Prompt'),
          label: t('Prompt name'),
          placeholder: t('e.g. Style Guidelines'),
          confirmText: t('Add'),
        });
        if (!title) return;
        const id = `custom_${Date.now()}`;
        const newDef = { identifier: id, name: title, role: 'system', system_prompt: false, marker: false, content: '' };
        const newOrderItem = { identifier: id, enabled: true };
        presetData.prompts.push(newDef);
        promptById.set(id, newDef);
        orderList.push(newOrderItem);
        selectedPromptId = id;
        renderOrderAndDetail();
        if (window.innerWidth <= 860) {
          openPromptEditModal(newDef, newOrderItem);
        }
      },
    });

    renderOrderAndDetail();

    frag.appendChild(
      el(
        'div',
        { className: 'vw-card vw-field' },
        el('div', { className: 'vw-section-title' }, el('span', { textContent: t('Prompt Order Manager') }), addCustomPromptBtn),
        promptFilterInput,
        orderContainer,
        promptDetailContainer,
      ),
    );

    mainPane.replaceChildren(frag);
  }

  // ============================================================
  // Right Pane: CLI Engine Matrix + Execution Routing + Secrets Vault + User Persona
  // ============================================================
  async function refreshEngineStatus(silent = false) {
    try {
      const res = await api.getEngineStatus();
      store.engines = normalizeEngineStatus(res);
      emitState('engines');
      if (!silent) showToast(t('Refreshed local CLI engine detection'), 'success');
    } catch (err) {
      if (!silent) showToast(err.message || t('Engine probe failed'), 'error');
    }
  }

  function renderConnectionAndSecretsPane() {
    const s = store.settings || {};
    const oai = s.oai_settings || {};
    let currentProvider = oai.chat_completion_source || s.provider || 'openai';
    const providersList = getProviders();
    const providerMeta = providersList.find((p) => p.id === currentProvider) || providersList[0];
    const detected = store.engines?.detected || { codex: false, claude: false, grok: false, agy: false };

    const frag = document.createDocumentFragment();

    // 0. 100% CLI-Engine-Only Architecture & Live Binary Status Matrix
    const refreshEnginesBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs vw-btn-cyan',
      textContent: `↻ ${t('Probe CLIs')}`,
      onClick: () => refreshEngineStatus(false),
    });

    const enginePillsRow = el('div', { className: 'vw-engine-pill-grid' });
    for (const item of getCliEngineRoutes()) {
      const available = Boolean(detected[item.engine]);
      const statusText = store.engines?.loaded
        ? (available ? t('INSTALLED') : t('NOT IN PATH'))
        : t('CHECKING');
      const pillClass = !store.engines?.loaded
        ? 'vw-pill'
        : (available ? 'vw-pill vw-pill-green' : 'vw-pill vw-pill-warn');
      const dotClass = !store.engines?.loaded
        ? 'vw-status-dot'
        : (available ? 'vw-status-dot ok' : 'vw-status-dot warn');

      enginePillsRow.appendChild(
        el(
          'div',
          { className: 'vw-engine-route-row' },
          el(
            'div',
            { className: 'vw-engine-route-main' },
            el('div', { className: 'vw-engine-route-family', textContent: item.family }),
            el(
              'div',
              { className: 'vw-engine-route-sub' },
              el('span', { className: 'vw-mono', textContent: `→ ${item.binary} CLI` }),
              el('span', { className: 'vw-field-hint', textContent: `(${item.providers})` }),
            ),
          ),
          el('span', { className: pillClass }, el('span', { className: dotClass }), statusText),
        ),
      );
    }

    frag.appendChild(
      el(
        'div',
        { className: 'vw-card vw-field vw-engine-banner' },
        el(
          'div',
          { className: 'vw-section-title' },
          el('span', { textContent: t('CLI-Engine-Only Architecture') }),
          refreshEnginesBtn,
        ),
        el('div', {
          className: 'vw-field-hint',
          textContent: t('Zero direct HTTP LLM SDK calls. Every provider routes strictly through allow-listed local CLI engines (codex, claude, grok, agy) using your local CLI login or optional env overrides.'),
        }),
        enginePillsRow,
      ),
    );

    // 1. CLI Provider, Model, Codex Sandbox & Reasoning Effort Card
    const providerSelect = el('select', { className: 'vw-select' });
    for (const p of providersList) {
      const opt = el('option', { value: p.id, textContent: p.label });
      if (p.id === currentProvider) opt.selected = true;
      providerSelect.appendChild(opt);
    }

    const activeRouteBadge = el('span', { className: 'vw-pill vw-pill-cyan' });
    const updateActiveRouteBadge = (pid) => {
      const meta = providersList.find((p) => p.id === pid) || providersList[0];
      const ok = Boolean(detected[meta.engine]);
      activeRouteBadge.className = !store.engines?.loaded
        ? 'vw-pill vw-pill-cyan'
        : (ok ? 'vw-pill vw-pill-green' : 'vw-pill vw-pill-warn');
      activeRouteBadge.textContent = !store.engines?.loaded
        ? t('Engine: ${engine} CLI', { engine: meta.engine })
        : (ok
            ? t('Routed → ${engine} CLI (Ready)', { engine: meta.engine })
            : t('Routed → ${engine} CLI (Missing)', { engine: meta.engine }));
    };
    updateActiveRouteBadge(currentProvider);

    const baseUrlInput = el('input', {
      type: 'url',
      className: 'vw-input vw-mono',
      value: String(oai.custom_url || oai.reverse_proxy || s.base_url || ''),
      placeholder: t('${url} (leave blank for CLI default)', { url: providerMeta.defaultUrl }),
    });

    const getStoredModelForProvider = (pid) => {
      if (pid === 'anthropic' || pid === 'claude-cli') return oai.claude_model || s.model || 'claude-sonnet-4-6';
      if (pid === 'grok-cli') return oai.grok_model || s.model || 'grok-4';
      if (pid === 'agy-cli' || pid === 'google') return oai.google_model || s.model || 'default';
      if (pid === 'openrouter') return oai.openrouter_model || s.model || '';
      if (pid === 'deepseek') return oai.deepseek_model || s.model || 'deepseek-chat';
      if (pid === 'custom' || pid === 'ollama') return oai.custom_model || s.model || '';
      if (pid === 'codex') return oai.codex_model || oai.openai_model || s.model || 'gpt-5.4';
      return oai.openai_model || s.model || 'gpt-5.4';
    };

    const modelInput = el('input', {
      type: 'text',
      className: 'vw-input vw-mono',
      value: String(getStoredModelForProvider(currentProvider)),
      placeholder: providerMeta.defaultModel || 'model-id',
    });

    const sandboxSelect = el('select', { className: 'vw-select vw-mono' });
    const currentSandbox = s.sandbox || oai.codex_sandbox || 'danger-full-access';
    for (const optDef of getSandboxOptions()) {
      const opt = el('option', { value: optDef.value, textContent: optDef.label });
      if (optDef.value === currentSandbox) opt.selected = true;
      sandboxSelect.appendChild(opt);
    }

    const workDirInput = el('input', {
      type: 'text',
      className: 'vw-input vw-mono',
      value: String(s.work_dir || oai.work_dir || ''),
      placeholder: store.health?.cwd || '/path/to/workspace',
    });

    const effortSelect = el('select', { className: 'vw-select vw-mono' });
    const currentEffort = s.reasoning_effort ?? oai.reasoning_effort ?? '';
    for (const optDef of getReasoningEffortOptions()) {
      const opt = el('option', { value: optDef.value, textContent: optDef.label });
      if (optDef.value === currentEffort) opt.selected = true;
      effortSelect.appendChild(opt);
    }

    const modelPicker = el('select', { className: 'vw-select vw-mono', hidden: fetchedModels.length === 0 });
    const populateModelPicker = () => {
      const mFrag = document.createDocumentFragment();
      mFrag.appendChild(el('option', { value: '', textContent: t('— Select from ${count} engine models —', { count: fetchedModels.length }) }));
      for (const m of fetchedModels) {
        const id = typeof m === 'string' ? m : (m.id || m.name || '');
        if (!id) continue;
        const opt = el('option', { value: id, textContent: id });
        if (id === modelInput.value) opt.selected = true;
        mFrag.appendChild(opt);
      }
      modelPicker.replaceChildren(mFrag);
      modelPicker.hidden = fetchedModels.length === 0;
    };
    populateModelPicker();
    modelPicker.addEventListener('change', () => {
      if (modelPicker.value) {
        modelInput.value = modelPicker.value;
      }
    });

    const secretKeySelect = el('select', { className: 'vw-select vw-mono' });
    for (const slot of getSecretSlots()) {
      const opt = el('option', { value: slot.key, textContent: `${slot.label}` });
      if (slot.key === providerMeta.secretKey) opt.selected = true;
      secretKeySelect.appendChild(opt);
    }

    providerSelect.addEventListener('change', () => {
      currentProvider = providerSelect.value;
      const meta = providersList.find((p) => p.id === currentProvider) || providersList[0];
      updateActiveRouteBadge(currentProvider);
      baseUrlInput.placeholder = t('${url} (leave blank for CLI default)', { url: meta.defaultUrl });
      modelInput.value = getStoredModelForProvider(currentProvider);
      modelInput.placeholder = meta.defaultModel || 'model-id';
      if (meta.secretKey) {
        secretKeySelect.value = meta.secretKey;
      }
    });

    const fetchModelsBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-cyan',
      textContent: t('List Engine Models'),
      onClick: async () => {
        fetchModelsBtn.disabled = true;
        fetchModelsBtn.textContent = t('Probing...');
        try {
          const res = await api.listModels({
            provider: providerSelect.value,
            base_url: baseUrlInput.value.trim(),
          });
          fetchedModels = unwrapArray(res, 'models', 'data', 'items');
          populateModelPicker();
          showToast(t('Loaded ${count} curated CLI models', { count: fetchedModels.length }), 'success');
        } catch (err) {
          showToast(err.message || t('Model lookup failed'), 'error');
        } finally {
          fetchModelsBtn.disabled = false;
          fetchModelsBtn.textContent = t('List Engine Models');
        }
      },
    });

    const saveConnBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-primary',
      textContent: t('Save Engine Config'),
      onClick: async () => {
        const pid = providerSelect.value;
        const chosenModel = modelInput.value.trim();
        const chosenUrl = baseUrlInput.value.trim();
        const chosenSandbox = sandboxSelect.value || 'danger-full-access';
        const chosenWorkDir = workDirInput.value.trim();
        const chosenEffort = effortSelect.value || '';

        const nextOai = {
          ...(store.settings.oai_settings || {}),
          chat_completion_source: pid,
          custom_url: (pid === 'custom' || pid === 'ollama') ? chosenUrl : (store.settings.oai_settings?.custom_url || ''),
          reverse_proxy: (pid !== 'custom' && pid !== 'ollama') ? chosenUrl : (store.settings.oai_settings?.reverse_proxy || ''),
          codex_sandbox: chosenSandbox,
          work_dir: chosenWorkDir,
          reasoning_effort: chosenEffort,
        };
        if (pid === 'anthropic' || pid === 'claude-cli') nextOai.claude_model = chosenModel;
        else if (pid === 'grok-cli') nextOai.grok_model = chosenModel;
        else if (pid === 'agy-cli' || pid === 'google') nextOai.google_model = chosenModel;
        else if (pid === 'openrouter') nextOai.openrouter_model = chosenModel;
        else if (pid === 'deepseek') nextOai.deepseek_model = chosenModel;
        else if (pid === 'custom' || pid === 'ollama') nextOai.custom_model = chosenModel;
        else if (pid === 'codex') {
          nextOai.codex_model = chosenModel;
          nextOai.openai_model = chosenModel;
        } else {
          nextOai.openai_model = chosenModel;
        }

        try {
          const updated = await api.patchSettings({
            provider: pid,
            model: chosenModel,
            base_url: chosenUrl,
            sandbox: chosenSandbox,
            work_dir: chosenWorkDir,
            reasoning_effort: chosenEffort,
            oai_settings: nextOai,
          });
          store.settings = updated && typeof updated === 'object'
            ? { ...store.settings, ...updated }
            : {
                ...store.settings,
                provider: pid,
                model: chosenModel,
                base_url: chosenUrl,
                sandbox: chosenSandbox,
                work_dir: chosenWorkDir,
                reasoning_effort: chosenEffort,
                oai_settings: nextOai,
              };
          emitState('settings');
          const meta = providersList.find((p) => p.id === pid) || providersList[0];
          showToast(
            t('Saved (${provider} → ${engine} CLI · ${model})', {
              provider: pid,
              engine: meta.engine,
              model: chosenModel || t('default'),
            }),
            'success',
          );
        } catch (err) {
          showToast(err.message || t('Failed to save engine config'), 'error');
        }
      },
    });

    frag.appendChild(
      el(
        'div',
        { className: 'vw-card vw-field' },
        el('div', { className: 'vw-section-title' }, el('span', { textContent: t('CLI Execution Routing') }), saveConnBtn),
        el(
          'div',
          { className: 'vw-field' },
          el('div', { className: 'vw-field-label' }, el('span', { textContent: t('Provider Profile') }), activeRouteBadge),
          providerSelect,
        ),
        el(
          'div',
          { className: 'vw-field' },
          el('div', { className: 'vw-field-label' }, el('span', { textContent: t('Model ID') }), fetchModelsBtn),
          modelInput,
          modelPicker,
        ),
        el(
          'div',
          { className: 'vw-field' },
          el('label', { className: 'vw-field-label', textContent: t('Codex Sandbox Policy') }),
          sandboxSelect,
        ),
        el(
          'div',
          { className: 'vw-field' },
          el('label', { className: 'vw-field-label', textContent: t('Working Directory') }),
          workDirInput,
          el('div', {
            className: 'vw-field-hint',
            textContent: t('Default directory for local commands executed by characters and agents (leave blank for server directory).'),
          }),
        ),
        el(
          'div',
          { className: 'vw-field' },
          el('label', { className: 'vw-field-label', textContent: t('Codex Reasoning Effort') }),
          effortSelect,
        ),
        el(
          'div',
          { className: 'vw-field' },
          el('label', { className: 'vw-field-label', textContent: t('Custom Base URL (Optional CLI Env Override)') }),
          baseUrlInput,
          el('div', {
            className: 'vw-field-hint',
            textContent: t('Injected strictly into the child CLI process environment when overriding default CLI auth.'),
          }),
        ),
      ),
    );

    // 2. Server-Side Masked Secrets Vault (/api/v1/secrets)
    const secretValueInput = el('input', {
      type: 'password',
      className: 'vw-input vw-mono',
      autocomplete: 'off',
      spellcheck: false,
      placeholder: t('Optional API key override (stored server-side only, never in browser storage)'),
    });

    const saveSecretBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-primary',
      textContent: t('Store Key'),
      onClick: async () => {
        const key = secretKeySelect.value;
        const val = secretValueInput.value.trim();
        if (!val) {
          showToast(t('Enter an API key first'), 'warn');
          return;
        }
        try {
          await api.setSecret(key, val, key);
          secretValueInput.value = '';
          const refreshed = await api.getSecrets();
          store.secrets = normalizeSecretsList(refreshed);
          emitState('secrets');
          showToast(t('Stored masked override key for ${key}', { key }), 'success');
        } catch (err) {
          showToast(err.message || t('Failed to store API key'), 'error');
        }
      },
    });

    const secretsListEl = el('div', { className: 'vw-field' });
    const renderSecretsList = () => {
      const sFrag = document.createDocumentFragment();
      if (!store.secrets || store.secrets.length === 0) {
        sFrag.appendChild(
          el('div', {
            className: 'vw-field-hint',
            textContent: t('No override keys stored — local CLI OAuth/login sessions will be used directly.'),
          }),
        );
      } else {
        for (const item of store.secrets) {
          sFrag.appendChild(
            el(
              'div',
              { className: 'vw-secret-row' },
              el(
                'div',
                { style: { 'min-width': '0', overflow: 'hidden' } },
                el(
                  'div',
                  { className: 'vw-row-wrap' },
                  el('span', { textContent: item.key }),
                  item.source ? el('span', { className: 'vw-pill', textContent: item.source }) : null,
                ),
                el('div', { className: 'vw-field-hint', textContent: item.masked || '••••••••' }),
              ),
              el('button', {
                type: 'button',
                className: 'vw-btn vw-btn-xs vw-btn-danger',
                textContent: t('Remove'),
                onClick: async () => {
                  const ok = await showConfirm({
                    title: t('Delete Stored Override Key'),
                    message: t('Remove "${key}" from server secrets.json?', { key: item.key }),
                    confirmText: t('Remove Key'),
                    danger: true,
                  });
                  if (!ok) return;
                  try {
                    await api.deleteSecret(item.key);
                    const refreshed = await api.getSecrets();
                    store.secrets = normalizeSecretsList(refreshed);
                    emitState('secrets');
                    showToast(t('Removed ${key}', { key: item.key }), 'info');
                  } catch (err) {
                    showToast(err.message || t('Delete failed'), 'error');
                  }
                },
              }),
            ),
          );
        }
      }
      secretsListEl.replaceChildren(sFrag);
    };
    renderSecretsList();

    frag.appendChild(
      el(
        'div',
        { className: 'vw-card vw-field' },
        el('div', { className: 'vw-section-title' }, el('span', { textContent: t('CLI Env Override Keys (Masked)') }), saveSecretBtn),
        el('div', {
          className: 'vw-field-hint',
          textContent: t('Optional: stored exclusively in server secrets.json (0600) and injected strictly into child CLI env when overriding your default CLI login.'),
        }),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Secret Slot') }), secretKeySelect),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('API Key Value') }), secretValueInput),
        secretsListEl,
      ),
    );

    // 3. User Persona Card
    const personaNameInput = el('input', {
      type: 'text',
      className: 'vw-input',
      value: getUserName(),
      placeholder: t('User'),
    });
    const personaDescInput = el('textarea', {
      className: 'vw-textarea',
      rows: 4,
      value: getUserPersona(),
      placeholder: t('Describe {{user}} appearance, background, and role...'),
    });

    const savePersonaBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-accent',
      textContent: t('Save Persona'),
      onClick: async () => {
        const name1 = personaNameInput.value.trim() || 'User';
        const personaDesc = personaDescInput.value;
        const nextPowerUser = {
          ...(store.settings.power_user || {}),
          persona_description: personaDesc,
        };
        try {
          const updated = await api.patchSettings({
            name1,
            username: name1,
            persona_description: personaDesc,
            power_user: nextPowerUser,
          });
          store.settings = updated && typeof updated === 'object'
            ? { ...store.settings, ...updated }
            : { ...store.settings, name1, username: name1, persona_description: personaDesc, power_user: nextPowerUser };
          emitState('settings');
          showToast(t('Persona saved as "${name}"', { name: name1 }), 'success');
        } catch (err) {
          showToast(err.message || t('Failed to save persona'), 'error');
        }
      },
    });

    frag.appendChild(
      el(
        'div',
        { className: 'vw-card vw-field' },
        el('div', { className: 'vw-section-title' }, el('span', { textContent: t('User Persona ({{user}})') }), savePersonaBtn),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Display Name') }), personaNameInput),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Persona Description') }), personaDescInput),
      ),
    );

    rightPane.replaceChildren(frag);
  }

  const unsubs = [
    onState('presets', renderPresetList),
    onState('secrets', renderConnectionAndSecretsPane),
    onState('engines', renderConnectionAndSecretsPane),
    onState('settings', () => {
      renderPresetList();
    }),
  ];

  renderPresetList();
  renderConnectionAndSecretsPane();
  refreshEngineStatus(true);
  if (selectedPresetName && store.presets.includes(selectedPresetName)) {
    openPreset(selectedPresetName);
  } else if (store.presets.length > 0) {
    openPreset(store.presets[0]);
  } else {
    renderPresetEditor();
  }

  return {
    root,
    refresh: () => {
      renderPresetList();
      renderConnectionAndSecretsPane();
    },
    destroy: () => {
      for (const fn of unsubs) fn();
    },
  };
}

/**
 * Normalizes /api/v1/secrets response whether returned as an array or object map.
 * @param {any} raw
 * @returns {Array<{ key: string, masked: string, label?: string }>}
 */
export function normalizeSecretsList(raw) {
  if (!raw) return [];
  if (Array.isArray(raw)) {
    return raw.map((item) => ({
      key: String(item.key || item.name || ''),
      masked: String(item.masked || item.value || '••••••••'),
      label: String(item.label || ''),
      source: String(item.source || ''),
    })).filter((x) => x.key);
  }
  const source = raw.secrets && typeof raw.secrets === 'object' ? raw.secrets : raw;
  if (Array.isArray(source)) return normalizeSecretsList(source);
  if (typeof source === 'object') {
    const out = [];
    for (const [k, v] of Object.entries(source)) {
      if (Array.isArray(v)) {
        for (const entry of v) {
          out.push({
            key: k,
            masked: String(entry?.masked || entry?.value || '••••••••'),
            label: String(entry?.label || ''),
          });
        }
      } else if (typeof v === 'string') {
        out.push({ key: k, masked: v });
      } else if (v && typeof v === 'object') {
        out.push({
          key: String(v.key || k),
          masked: String(v.masked || v.value || '••••••••'),
          label: String(v.label || ''),
        });
      }
    }
    return out;
  }
  return [];
}
