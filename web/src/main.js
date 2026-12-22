/**
 * VoidWaifu Web UI Entrypoint.
 * Parallel sub-100ms bootstrap, crisp top navigation, Cmd/Ctrl+K quick character filter,
 * and live 17-language SillyTavern-compatible i18n switching with zero page reloads.
 * Pure DOM construction only, zero external CDN calls, zero browser storage for secrets.
 */

import * as api from './api.js';
import { store, el, onState, emitState, showToast, openModal, getUserName, getActivePresetName, syncActivePresetToSettings } from './state.js';
import {
  initI18n,
  setLanguage,
  getLanguage,
  getLanguages,
  normalizeLanguage,
  onLanguageChange,
  t,
} from './i18n.js';
import { createChatView } from './views/chat.js';
import { createRoomsView } from './views/rooms.js';
import { createCharactersView } from './views/characters.js';
import { createWorldInfoView } from './views/worldinfo.js';
import { createPresetsView, normalizeSecretsList, normalizeEngineStatus } from './views/presets.js';
import { createSyncView } from './views/sync.js';
import { initSTCompat, loadSTExtensions, getRuntime, extensionLoader } from './st_compat/index.js';
import { createExtensionsView, ensureSTDomHosts, applyExtensionResources, refreshExtensions } from './views/extensions.js';
import { createPocketAgentView } from './views/pocketagent.js';

function getNavItems() {
  return [
    { id: 'chat', label: t('Chat') },
    { id: 'rooms', label: t('Arena') },
    { id: 'characters', label: t('Characters') },
    { id: 'worldinfo', label: t('World Info') },
    { id: 'presets', label: t('Engines') },
    { id: 'sync', label: t('Cloud Sync') },
    { id: 'extensions', label: t('Extensions') },
    { id: 'pocketagent', label: t('PocketAgent') },
  ];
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

// Extensions often retain a reference to their settings in event handlers.
// Reconcile server snapshots in place so a save-triggered SSE refresh keeps those references live.
function reconcileExtensionSettings(current, incoming) {
  if (!current || !incoming || typeof current !== 'object' || typeof incoming !== 'object' ||
      Array.isArray(current) !== Array.isArray(incoming) || !Object.isExtensible(current)) return incoming;
  for (const key of Object.keys(current)) {
    if (!Object.hasOwn(incoming, key)) delete current[key];
  }
  for (const [key, value] of Object.entries(incoming)) {
    if (Object.hasOwn(current, key)) current[key] = reconcileExtensionSettings(current[key], value);
    else Object.defineProperty(current, key, { value, enumerable: true, writable: true, configurable: true });
  }
  if (Array.isArray(current)) current.length = incoming.length;
  return current;
}

async function boot() {
  const appRoot = document.getElementById('app');
  if (!appRoot) return;

  // Auto-detect browser language & load active locale BEFORE first view mount
  await initI18n();
  ensureSTDomHosts();
  initSTCompat();

  let activeViewController = null;

  // ============================================================
  // Top Bar Shell
  // ============================================================
  const mobileMenuBtn = el('button', {
    type: 'button',
    className: 'vw-mobile-menu-btn',
    'aria-label': t('Toggle navigation drawer'),
    textContent: '☰',
    onClick: () => {
      if (store.view !== 'chat' && store.view !== 'rooms') {
        store.view = 'chat';
        emitState('view');
      }
      store.mobileDrawerOpen = !store.mobileDrawerOpen;
      emitState('drawer');
    },
  });

  const versionBadge = el('span', { className: 'vw-brand-version', textContent: 'v0' });

  const brand = el(
    'div',
    { className: 'vw-brand' },
    el('img', { className: 'vw-brand-logo', src: '/assets/logo.svg', alt: 'VoidWaifu' }),
    el('span', { className: 'vw-brand-name', textContent: 'VoidWaifu' }),
    versionBadge,
  );

  const navButtons = new Map();
  const nav = el('nav', { className: 'vw-nav', 'aria-label': t('Primary views') });
  for (const item of getNavItems()) {
    const btn = el('button', {
      type: 'button',
      className: item.id === store.view ? 'vw-nav-btn is-active' : 'vw-nav-btn',
      dataset: { view: item.id },
      textContent: item.label,
      onClick: () => {
        if (store.view !== item.id) {
          store.view = item.id;
          store.mobileDrawerOpen = false;
          emitState('drawer');
          emitState('view');
        }
      },
    });
    navButtons.set(item.id, btn);
    nav.appendChild(btn);
  }

  const statusDot = el('span', { className: 'vw-status-dot' });
  const statusLabel = el('span', { className: 'vw-status-text-hide-sm', textContent: t('connecting') });
  const statusPill = el(
    'div',
    { className: 'vw-status-pill', title: t('Backend health status') },
    statusDot,
    statusLabel,
  );

  const langSelect = el('select', {
    className: 'vw-select vw-lang-select',
    'aria-label': t('Language'),
    title: t('Language'),
  });
  for (const entry of getLanguages()) {
    const opt = el('option', { value: entry.lang, textContent: entry.display });
    if (entry.lang === getLanguage()) {
      opt.selected = true;
    }
    langSelect.appendChild(opt);
  }
  langSelect.addEventListener('change', () => {
    const nextLang = langSelect.value;
    if (store.settings && typeof store.settings === 'object') {
      store.settings.language = nextLang;
    }
    setLanguage(nextLang, true);
  });

  let currentTheme = document.documentElement.dataset.theme === 'obsidian' ? 'obsidian' : 'light';
  const themeIconEl = el('span', { className: 'vw-theme-icon', textContent: currentTheme === 'light' ? '☾' : '☀' });
  const themeLabelEl = el('span', { className: 'vw-theme-label', textContent: currentTheme === 'light' ? t('Dark') : t('Light') });
  const themeBtn = el(
    'button',
    {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-mono vw-theme-btn',
      title: t('Toggle Light / Dark theme'),
      onClick: () => {
        applyTheme(currentTheme === 'light' ? 'obsidian' : 'light', true);
      },
    },
    themeIconEl,
    themeLabelEl,
  );

  function applyTheme(theme, persist) {
    currentTheme = theme === 'obsidian' ? 'obsidian' : 'light';
    document.documentElement.dataset.theme = currentTheme;
    themeIconEl.textContent = currentTheme === 'light' ? '☾' : '☀';
    themeLabelEl.textContent = currentTheme === 'light' ? t('Dark') : t('Light');
    const metaTheme = document.querySelector('meta[name="theme-color"]');
    if (metaTheme) {
      metaTheme.setAttribute('content', currentTheme === 'light' ? '#F4F5F8' : '#09090D');
    }
    if (persist) {
      api.patchSettings({ voidwaifu_theme: currentTheme }).catch(() => {});
    }
  }

  const quickJumpBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-sm vw-mono vw-quick-jump-btn',
    title: t('Quick character filter (Cmd/Ctrl+K)'),
    textContent: '⌘K',
    onClick: () => focusQuickFilter(),
  });

  const topbar = el(
    'header',
    { className: 'vw-topbar' },
    el('div', { className: 'vw-topbar-left' }, mobileMenuBtn, brand),
    nav,
    el('div', { className: 'vw-topbar-right' }, langSelect, themeBtn, quickJumpBtn, statusPill),
  );

  const workspace = el('div', { className: 'vw-workspace' });

  // ============================================================
  // Live Resource Auto-Refresh & UI Action Executor
  // ============================================================
  const pendingResources = new Set();
  let refreshTimer = 0;

  function isUserEditingWorkspace() {
    const active = document.activeElement;
    if (!active || !workspace.contains(active)) return false;
    return /^(INPUT|TEXTAREA|SELECT)$/.test(active.tagName) || Boolean(active.isContentEditable);
  }

  function normalizeStringList(res, ...keys) {
    return unwrapArray(res, ...keys)
      .map((item) => (typeof item === 'string' ? item : (item?.name || item?.file || '')))
      .filter(Boolean);
  }

  function extractChatFileName(item) {
    if (typeof item === 'string') return item;
    if (item && typeof item === 'object') {
      return item.file_name || item.file || item.name || '';
    }
    return '';
  }

  function refreshResources(resources) {
    if (!resources) return;
    const list = Array.isArray(resources) ? resources : [resources];
    let added = false;
    for (const item of list) {
      const norm = String(item || '').trim().toLowerCase();
      if (norm) {
        pendingResources.add(norm);
        added = true;
      }
    }
    if (!added) return;
    if (refreshTimer) {
      clearTimeout(refreshTimer);
    }
    refreshTimer = window.setTimeout(() => {
      refreshTimer = 0;
      const batch = Array.from(pendingResources);
      pendingResources.clear();
      flushResourceRefresh(batch);
    }, 40);
  }

  async function flushResourceRefresh(batch) {
    if (!Array.isArray(batch) || batch.length === 0) return;
    const batchSet = new Set(batch);
    const jobs = [];
    let languageChanged = false;
    let activeCharacterRemoved = false;

    if (batchSet.has('extensions')) jobs.push(refreshExtensions());
    if (batchSet.has('characters')) {
      jobs.push(
        api.listCharacters().then(async (res) => {
          store.characters = unwrapArray(res, 'characters', 'items');
          if (store.activeCharacterAvatar) {
            const existing = store.characters.find((c) => c.avatar === store.activeCharacterAvatar);
            if (existing) {
              try {
                const full = await api.getCharacter(store.activeCharacterAvatar);
                store.activeCharacter = full || existing;
              } catch {
                store.activeCharacter = existing;
              }
            } else {
              activeCharacterRemoved = true;
              store.activeCharacterAvatar = null;
              store.activeCharacter = null;
              store.chats = [];
              store.activeChatFile = null;
              store.messages = [];
            }
          }
          emitState('characters');
        }),
      );
    }

    if (batchSet.has('worlds')) {
      jobs.push(
        api.listWorlds().then((res) => {
          store.worlds = normalizeStringList(res, 'worlds', 'books', 'items');
          emitState('worlds');
        }),
      );
    }

    if (batchSet.has('presets')) {
      jobs.push(
        api.listPresets().then((res) => {
          store.presets = normalizeStringList(res, 'presets', 'items');
          emitState('presets');
        }),
      );
    }

    if (batchSet.has('rooms')) {
      jobs.push(
        api.listRooms().then((res) => {
          store.rooms = unwrapArray(res, 'rooms', 'items');
          emitState('rooms');
        }),
      );
    }

    if (batchSet.has('settings')) {
      jobs.push(
        api.getSettings().then(async (res) => {
          if (res && typeof res === 'object') {
            res.extension_settings = reconcileExtensionSettings(store.settings.extension_settings, res.extension_settings);
            store.settings = res;
            if (
              (res.voidwaifu_theme === 'obsidian' || res.voidwaifu_theme === 'light') &&
              res.voidwaifu_theme !== currentTheme
            ) {
              applyTheme(res.voidwaifu_theme, false);
            }
            if (res.language && typeof res.language === 'string') {
              const savedLang = normalizeLanguage(res.language);
              if (savedLang && savedLang !== getLanguage()) {
                languageChanged = true;
                await setLanguage(savedLang, false);
              }
            }
            emitState('settings');
          }
        }),
      );
    }

    if (batchSet.has('chats')) {
      jobs.push(
        (async () => {
          if (store.activeCharacterAvatar && !store.streaming) {
            try {
              const { activeCharacterAvatar: avatar, activeChatFile: file, generationEpoch } = store;
              const current = () => !store.streaming && generationEpoch === store.generationEpoch &&
                avatar === store.activeCharacterAvatar && file === store.activeChatFile;
              const chatsRes = await api.listChats(avatar);
              if (!current()) return;
              store.chats = unwrapArray(chatsRes, 'chats', 'files', 'items');
              const targetFile = store.activeChatFile || extractChatFileName(store.chats[0]);
              if (targetFile) {
                try {
                  await loadChat(targetFile);
                } catch (err) {
                  if (!current() || err.status !== 404) return;
                  const fallbackFile = extractChatFileName(store.chats[0]);
                  if (fallbackFile && fallbackFile !== targetFile) {
                    await loadChat(fallbackFile);
                  } else {
                    store.activeChatFile = null;
                    store.messages = [];
                  }
                }
              }

              async function loadChat(name) {
                const data = await api.getChat(avatar, name);
                if (!current()) return;
                store.activeChatFile = data?.file_name || data?.file || name;
                store.chatHeader = data?.header || {};
                store.messages = Array.isArray(data?.messages) ? data.messages : [];
                store.chatSize = Number(data?.file_size ?? data?.size ?? 0);
                store.chatTailHash = String(data?.tail_hash || data?.tailHash || '');
              }
            } catch {
              // Ignore transient chat reload failures
            }
          }
          emitState('chats');
        })(),
      );
    }

    if (batchSet.has('sync')) {
      jobs.push(
        api.getSyncStatus().then((res) => {
          store.syncStatus = res;
          emitState('sync');
        }),
      );
    }

    if (batchSet.has('pocketagent')) {
      jobs.push(
        api.getPocketAgentStatus().then((res) => {
          store.pocketAgentStatus = res;
          emitState('pocketagent');
        }),
      );
    }

    if (batchSet.has('engines')) {
      jobs.push(
        api.getEngineStatus().then((res) => {
          if (res) {
            store.engines = normalizeEngineStatus(res);
            emitState('engines');
          }
        }),
      );
    }

    if (batchSet.has('secrets')) {
      jobs.push(
        api.getSecrets().then((res) => {
          store.secrets = normalizeSecretsList(res);
          emitState('secrets');
        }),
      );
    }

    await Promise.allSettled(jobs);

    // Language switch already triggers mountView via onLanguageChange
    if (languageChanged) return;

    const editing = isUserEditingWorkspace();
    const view = store.view;

    if (view === 'characters' && batchSet.has('characters')) {
      if (!editing) {
        mountView('characters');
      } else {
        activeViewController?.refresh?.();
      }
    } else if (view === 'worldinfo' && (batchSet.has('worlds') || batchSet.has('settings'))) {
      if (!editing) {
        mountView('worldinfo');
      } else {
        activeViewController?.refresh?.();
      }
    } else if (
      view === 'presets' &&
      (batchSet.has('presets') || batchSet.has('settings') || batchSet.has('engines') || batchSet.has('secrets'))
    ) {
      if (!editing) {
        mountView('presets');
      } else {
        activeViewController?.refresh?.();
      }
    } else if (view === 'rooms' && batchSet.has('rooms') && !store.roomStreaming) {
      if (!editing) {
        mountView('rooms');
      } else {
        activeViewController?.refresh?.();
      }
    } else if (view === 'sync' && batchSet.has('sync')) {
      activeViewController?.refresh?.();
    } else if (view === 'pocketagent' && batchSet.has('pocketagent')) {
      activeViewController?.refresh?.();
    } else if (view === 'chat' && !store.streaming) {
      if (batchSet.has('chats') || activeCharacterRemoved) {
        mountView('chat');
      } else if (batchSet.has('characters')) {
        activeViewController?.refresh?.();
      }
    }
  }

  let lastUIActionKey = '';
  let lastUIActionTime = 0;

  function resolveViewId(raw) {
    const key = String(raw || '').trim().toLowerCase();
    const aliases = {
      chat: 'chat',
      rooms: 'rooms',
      room: 'rooms',
      arena: 'rooms',
      characters: 'characters',
      character: 'characters',
      chars: 'characters',
      worldinfo: 'worldinfo',
      world_info: 'worldinfo',
      worlds: 'worldinfo',
      world: 'worldinfo',
      lorebook: 'worldinfo',
      presets: 'presets',
      preset: 'presets',
      engines: 'presets',
      settings: 'presets',
      sync: 'sync',
      cloud: 'sync',
      extensions: 'extensions', extension: 'extensions', plugins: 'extensions', plugin: 'extensions',
      pocketagent: 'pocketagent',
      pocket_agent: 'pocketagent',
      pa: 'pocketagent',
    };
    return aliases[key] || null;
  }

  function findCharacterMatch(params) {
    const rawAvatar = String(params?.avatar || params?.character || '').trim();
    const rawName = String(params?.name || '').trim();
    const queries = [rawAvatar, rawName].filter(Boolean);
    if (queries.length === 0) return null;

    const stripExt = (s) => s.replace(/\.(png|json|webp|jpg|jpeg)$/i, '').toLowerCase();

    for (const q of queries) {
      const exactAvatar = store.characters.find((c) => c.avatar === q);
      if (exactAvatar) return exactAvatar;
    }
    for (const q of queries) {
      const ql = q.toLowerCase();
      const ciAvatar = store.characters.find((c) => String(c.avatar || '').toLowerCase() === ql);
      if (ciAvatar) return ciAvatar;
    }
    for (const q of queries) {
      const exactName = store.characters.find((c) => c.name === q);
      if (exactName) return exactName;
    }
    for (const q of queries) {
      const ql = q.toLowerCase();
      const ciName = store.characters.find((c) => String(c.name || '').toLowerCase() === ql);
      if (ciName) return ciName;
    }
    for (const q of queries) {
      const qs = stripExt(q);
      const stemHit = store.characters.find(
        (c) => stripExt(String(c.avatar || '')) === qs || stripExt(String(c.name || '')) === qs,
      );
      if (stemHit) return stemHit;
    }
    for (const q of queries) {
      const ql = q.toLowerCase();
      const subHit = store.characters.find(
        (c) =>
          String(c.name || '').toLowerCase().includes(ql) ||
          String(c.avatar || '').toLowerCase().includes(ql),
      );
      if (subHit) return subHit;
    }
    return null;
  }

  async function executeUIAction(action, params = {}) {
    const normalizedAction = String(action || '').trim().toLowerCase();
    if (!normalizedAction) return;

    const safeParams = params && typeof params === 'object' ? params : {};
    let fingerprint = normalizedAction;
    try {
      fingerprint = `${normalizedAction}:${JSON.stringify(safeParams)}`;
    } catch {
      fingerprint = normalizedAction;
    }
    const now = Date.now();
    if (fingerprint === lastUIActionKey && now - lastUIActionTime < 220) {
      return;
    }
    lastUIActionKey = fingerprint;
    lastUIActionTime = now;

    if (normalizedAction === 'navigate') {
      const targetView = resolveViewId(safeParams.view || safeParams.target || safeParams.route);
      if (targetView) {
        store.view = targetView;
        store.mobileDrawerOpen = false;
        emitState('drawer');
        emitState('view');
      }
      return;
    }

    if (normalizedAction === 'select_character') {
      try {
        const charsRes = await api.listCharacters();
        store.characters = unwrapArray(charsRes, 'characters', 'items');
        emitState('characters');
      } catch {
        // Proceed with existing character cache
      }

      const matched = findCharacterMatch(safeParams);
      const targetAvatar = matched?.avatar || String(safeParams.avatar || '').trim();
      if (!targetAvatar) {
        store.view = 'characters';
        store.mobileDrawerOpen = false;
        emitState('drawer');
        emitState('view');
        return;
      }

      store.activeCharacterAvatar = targetAvatar;
      store.activeCharacter = matched || null;
      store.activeChatFile = safeParams.chat_file ? String(safeParams.chat_file) : null;
      store.chats = [];
      store.messages = [];
      store.chatHeader = {};
      store.chatSize = 0;
      store.chatTailHash = '';

      try {
        const [fullCard, chatsRes] = await Promise.all([
          api.getCharacter(targetAvatar).catch(() => matched || null),
          api.listChats(targetAvatar).catch(() => []),
        ]);
        store.activeCharacter = fullCard || matched || null;
        store.chats = unwrapArray(chatsRes, 'chats', 'files', 'items');

        let chatFile = store.activeChatFile || extractChatFileName(store.chats[0]);
        if (!chatFile) {
          const created = await api.createChat(targetAvatar, getUserName());
          chatFile = extractChatFileName(created);
          const refreshedChats = await api.listChats(targetAvatar).catch(() => []);
          store.chats = unwrapArray(refreshedChats, 'chats', 'files', 'items');
          if (!chatFile) {
            chatFile = extractChatFileName(store.chats[0]);
          }
          if (!chatFile && created && Array.isArray(created.messages)) {
            store.activeChatFile = 'chat.jsonl';
            store.chatHeader = created.header || {};
            store.messages = created.messages;
          }
        }

        if (chatFile) {
          const chatData = await api.getChat(targetAvatar, chatFile);
          store.activeChatFile = chatData?.file_name || chatData?.file || chatFile;
          store.chatHeader = chatData?.header || {};
          store.messages = Array.isArray(chatData?.messages) ? chatData.messages : [];
          store.chatSize = Number(chatData?.file_size ?? chatData?.size ?? 0);
          store.chatTailHash = String(chatData?.tail_hash || chatData?.tailHash || '');
        }
      } catch {
        // Fallback: chat view will still mount with activeCharacterAvatar selected
      }

      store.view = 'chat';
      store.mobileDrawerOpen = false;
      emitState('drawer');
      emitState('view');
      return;
    }

    if (normalizedAction === 'select_room') {
      try {
        const roomsRes = await api.listRooms();
        store.rooms = unwrapArray(roomsRes, 'rooms', 'items');
        emitState('rooms');
      } catch {
        // Use cached rooms
      }

      const rawId = String(safeParams.room_id || safeParams.id || '').trim();
      const rawName = String(safeParams.name || '').trim();
      let resolvedId = rawId;
      if (store.rooms.length > 0) {
        const hit =
          store.rooms.find((r) => rawId && r.id === rawId) ||
          store.rooms.find((r) => rawId && String(r.id || '').toLowerCase() === rawId.toLowerCase()) ||
          store.rooms.find((r) => rawName && String(r.name || '').toLowerCase() === rawName.toLowerCase()) ||
          (rawId
            ? store.rooms.find((r) => String(r.name || '').toLowerCase() === rawId.toLowerCase())
            : null);
        if (hit && hit.id) {
          resolvedId = hit.id;
        }
      }

      if (resolvedId) {
        store.activeRoomId = resolvedId;
      }
      store.view = 'rooms';
      store.mobileDrawerOpen = false;
      emitState('drawer');
      emitState('view');
      return;
    }

    if (normalizedAction === 'select_world') {
      try {
        const worldsRes = await api.listWorlds();
        store.worlds = normalizeStringList(worldsRes, 'worlds', 'books', 'items');
        emitState('worlds');
      } catch {
        // Use cached worlds
      }

      const rawName = String(safeParams.name || safeParams.world || safeParams.book || '').trim();
      if (rawName) {
        const exact = store.worlds.find((w) => w === rawName);
        const ci = store.worlds.find((w) => w.toLowerCase() === rawName.toLowerCase());
        store.activeWorldName = exact || ci || rawName;
      }
      store.view = 'worldinfo';
      store.mobileDrawerOpen = false;
      emitState('drawer');
      emitState('view');
      return;
    }

    if (normalizedAction === 'select_preset') {
      try {
        const presetsRes = await api.listPresets();
        store.presets = normalizeStringList(presetsRes, 'presets', 'items');
        emitState('presets');
      } catch {
        // Use cached presets
      }

      const rawName = String(safeParams.name || safeParams.preset || '').trim();
      if (rawName) {
        const exact = store.presets.find((p) => p === rawName);
        const ci = store.presets.find((p) => p.toLowerCase() === rawName.toLowerCase());
        store.activePresetName = exact || ci || rawName;
      }
      store.view = 'presets';
      store.mobileDrawerOpen = false;
      emitState('drawer');
      emitState('view');
      return;
    }

    if (normalizedAction === 'set_theme') {
      const rawTheme = String(safeParams.theme || '').trim().toLowerCase();
      if (rawTheme === 'toggle') {
        applyTheme(currentTheme === 'light' ? 'obsidian' : 'light', true);
      } else if (rawTheme === 'dark' || rawTheme === 'obsidian') {
        applyTheme('obsidian', true);
      } else if (rawTheme === 'light' || rawTheme === 'porcelain') {
        applyTheme('light', true);
      }
      return;
    }

    if (normalizedAction === 'set_language') {
      const rawLang = String(safeParams.language || safeParams.lang || '').trim();
      if (rawLang) {
        const nextLang = normalizeLanguage(rawLang);
        if (store.settings && typeof store.settings === 'object') {
          store.settings.language = nextLang;
        }
        await setLanguage(nextLang, true);
      }
    }
  }

  appRoot.replaceChildren(topbar, workspace);

  // ============================================================
  // View Mounting & Live i18n Re-Labeling
  // ============================================================
  function mountView(viewId) {
    viewId = resolveViewId(viewId) || viewId;
    for (const [id, btn] of navButtons.entries()) {
      btn.classList.toggle('is-active', id === viewId);
    }

    if (activeViewController && typeof activeViewController.destroy === 'function') {
      activeViewController.destroy();
      activeViewController = null;
    }

    if (viewId === 'rooms') {
      activeViewController = createRoomsView();
    } else if (viewId === 'characters') {
      activeViewController = createCharactersView();
    } else if (viewId === 'worldinfo') {
      activeViewController = createWorldInfoView();
    } else if (viewId === 'presets') {
      activeViewController = createPresetsView();
    } else if (viewId === 'sync') {
      activeViewController = createSyncView();
    } else if (viewId === 'extensions') {
      activeViewController = createExtensionsView();
    } else if (viewId === 'pocketagent') {
      activeViewController = createPocketAgentView();
    } else {
      activeViewController = createChatView();
    }

    workspace.replaceChildren(activeViewController.root);
  }

  function updateHealthBadge() {
    statusDot.className = 'vw-status-dot';
    if (store.streaming || store.roomStreaming) {
      statusDot.classList.add('busy');
      statusLabel.textContent = t('streaming');
    } else if (store.health.ok) {
      statusDot.classList.add('ok');
      statusLabel.textContent = t('online');
    } else if (store.health.status === 'connecting') {
      statusLabel.textContent = t('connecting');
    } else {
      statusDot.classList.add('err');
      statusLabel.textContent = !store.health.status || store.health.status === 'offline'
        ? t('offline')
        : store.health.status;
    }
    if (store.health.version) {
      versionBadge.textContent = store.health.version;
    }
  }

  function updateTopbarLabels() {
    mobileMenuBtn.setAttribute('aria-label', t('Toggle navigation drawer'));
    nav.setAttribute('aria-label', t('Primary views'));
    for (const item of getNavItems()) {
      const btn = navButtons.get(item.id);
      if (btn) btn.textContent = item.label;
    }
    statusPill.title = t('Backend health status');
    themeBtn.title = t('Toggle Light / Dark theme');
    themeIconEl.textContent = currentTheme === 'light' ? '☾' : '☀';
    themeLabelEl.textContent = currentTheme === 'light' ? t('Dark') : t('Light');
    quickJumpBtn.title = t('Quick character filter (Cmd/Ctrl+K)');
    langSelect.setAttribute('aria-label', t('Language'));
    langSelect.title = t('Language');
    langSelect.value = getLanguage();
    updateHealthBadge();
  }

  function focusQuickFilter() {
    if (store.view !== 'chat') {
      store.view = 'chat';
      emitState('view');
    }
    requestAnimationFrame(() => {
      if (activeViewController && typeof activeViewController.focusCharacterFilter === 'function') {
        activeViewController.focusCharacterFilter();
      }
    });
  }

  // Global keyboard shortcut (Cmd/Ctrl+K quick character filter)
  document.addEventListener('keydown', (ev) => {
    if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === 'k') {
      ev.preventDefault();
      focusQuickFilter();
    }
  });

  onState('view', () => mountView(store.view));
  onState('streaming', updateHealthBadge);
  onState('health', updateHealthBadge);
  onLanguageChange(() => {
    updateTopbarLabels();
    mountView(store.view);
  });

  // Subscribe to backend live SSE resource & UI action bus (/api/v1/events)
  const unsubscribeLiveEvents = api.subscribeLiveEvents((ev) => {
    const type = String(ev?.type || '');
    if (type === 'resource.changed') {
      const resources = ev.resources || ev.payload?.resources || ev.data?.resources;
      refreshResources(resources);
    } else if (type === 'ui.action') {
      const action = ev.action || ev.ui_action || ev.payload?.action || ev.data?.action;
      const params =
        (ev.payload && typeof ev.payload === 'object' ? ev.payload : null) ||
        (ev.params && typeof ev.params === 'object' ? ev.params : null) ||
        (ev.data && typeof ev.data === 'object' ? ev.data : {});
      executeUIAction(action, params);
    }
  });
  window.addEventListener('beforeunload', unsubscribeLiveEvents);

  // Mount initial view immediately so first paint happens in <16ms
  mountView(store.view);

  // Parallel bootstrap of all backend resources
  Promise.allSettled([
    api.getHealth(),
    api.getVersion(),
    api.getSettings(),
    api.getSecrets(),
    api.listCharacters(),
    api.listWorlds(),
    api.listPresets(),
    api.getEngineStatus(),
    api.listExtensions(),
    api.getServerPluginsStatus(),
  ]).then(([healthR, versionR, settingsR, secretsR, charsR, worldsR, presetsR, enginesR, extensionsR, pluginsR]) => {
    if (healthR.status === 'fulfilled') {
      store.health.ok = true;
      store.health.status = healthR.value?.status || 'ok';
      store.health.cwd = healthR.value?.cwd || '';
    } else {
      store.health.ok = false;
      store.health.status = 'offline';
      showToast(t('Backend unreachable — check VoidWaifu server'), 'error');
    }

    if (versionR.status === 'fulfilled' && versionR.value) {
      store.health.version = versionR.value.version || versionR.value.tag || '';
    }
    emitState('health');

    if (settingsR.status === 'fulfilled' && settingsR.value && typeof settingsR.value === 'object') {
      store.settings = settingsR.value;
      if (settingsR.value.voidwaifu_theme === 'obsidian' || settingsR.value.voidwaifu_theme === 'light') {
        applyTheme(settingsR.value.voidwaifu_theme, false);
      }
      if (settingsR.value.language && typeof settingsR.value.language === 'string') {
        const savedLang = normalizeLanguage(settingsR.value.language);
        if (savedLang && savedLang !== getLanguage()) {
          setLanguage(savedLang, false);
        }
      }
      emitState('settings');
    }

    if (secretsR.status === 'fulfilled') {
      store.secrets = normalizeSecretsList(secretsR.value);
      emitState('secrets');
    }

    if (worldsR.status === 'fulfilled') {
      const rawW = unwrapArray(worldsR.value, 'worlds', 'books', 'items');
      store.worlds = rawW.map((w) => (typeof w === 'string' ? w : (w.name || w.file || ''))).filter(Boolean);
      emitState('worlds');
    }

    if (presetsR.status === 'fulfilled') {
      const rawP = unwrapArray(presetsR.value, 'presets', 'items');
      store.presets = rawP.map((p) => (typeof p === 'string' ? p : (p.name || ''))).filter(Boolean);
      emitState('presets');
    }

    if (enginesR.status === 'fulfilled' && enginesR.value) {
      store.engines = normalizeEngineStatus(enginesR.value);
      emitState('engines');
    }

    if (charsR.status === 'fulfilled') {
      store.characters = unwrapArray(charsR.value, 'characters', 'items');
      emitState('characters');
    }

    applyExtensionResources(extensionsR.value, pluginsR.value);
    const initialPreset = getActivePresetName();
    const bootPresetReady = initialPreset
      ? api.getPreset(initialPreset).then((p) => {
          if (p && typeof p === 'object') {
            syncActivePresetToSettings(p, initialPreset);
          }
        }).catch(() => {})
      : Promise.resolve();
    bootPresetReady
      .then(() => loadSTExtensions())
      .catch(console.error)
      .finally(() => emitState('extensions'));

    // Auto-scan local SillyTavern installations on fresh startup and offer safe 1-click import
    api.scanMigration()
      .then((mig) => {
        if (!mig || !mig.should_prompt || !Array.isArray(mig.candidates) || mig.candidates.length === 0) {
          return;
        }
        openSillyTavernImportModal(mig.candidates);
      })
      .catch(() => {});
  });

  function openSillyTavernImportModal(candidates) {
    let selectedPath = candidates[0].root_path;

    const selectEl = el('select', { className: 'vw-select vw-mono' });
    const summaryEl = el('div', { className: 'vw-field-hint' });

    const renderSummary = (cand) => {
      if (!cand) return;
      const parts = [
        t('${count} characters', { count: cand.characters || 0 }),
        t('${count} chats', { count: cand.chats || 0 }),
        t('${count} worlds', { count: cand.worlds || 0 }),
        t('${count} presets', { count: cand.presets || 0 }),
      ];
      const extensions = cand.counts?.extensions ?? cand.extensions;
      if (extensions != null) parts.push(t('Extensions') + ' × ' + extensions);
      if (cand.groups > 0) parts.push(t('${count} groups', { count: cand.groups }));
      if (cand.has_settings) parts.push('settings.json');
      if (cand.has_secrets) parts.push('secrets.json');
      summaryEl.textContent = parts.join(' · ');
    };

    for (const c of candidates) {
      const opt = el('option', { value: c.root_path, textContent: c.root_path });
      selectEl.appendChild(opt);
    }
    renderSummary(candidates[0]);
    selectEl.addEventListener('change', () => {
      selectedPath = selectEl.value;
      const found = candidates.find((c) => c.root_path === selectedPath);
      renderSummary(found);
    });

    const secretsChk = el('input', { type: 'checkbox', checked: true });
    const body = el(
      'div',
      { className: 'vw-field' },
      el('div', {
        textContent: t('VoidWaifu detected an existing SillyTavern data directory on this machine. Would you like to copy your characters, chats, World Info, presets, and settings into VoidWaifu? Your original SillyTavern folder will not be modified.'),
      }),
      el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Detected SillyTavern Directory') }), selectEl, summaryEl),
      el('label', { className: 'vw-toggle' }, secretsChk, t('Also import secrets.json (stored server-side with mode 0600)')),
    );

    const skipBtn = el('button', {
      type: 'button',
      className: 'vw-btn',
      textContent: t('Skip'),
    });
    const importBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-primary',
      textContent: t('Import SillyTavern Data'),
    });

    const modal = openModal({
      title: t('Import from SillyTavern'),
      body,
      footer: [skipBtn, importBtn],
    });

    skipBtn.addEventListener('click', () => {
      modal.close();
      api.dismissMigration().catch(() => {});
    });

    importBtn.addEventListener('click', async () => {
      importBtn.disabled = true;
      skipBtn.disabled = true;
      importBtn.textContent = t('Importing...');
      try {
        const res = await api.importSillyTavern({
          source_path: selectedPath,
          include_secrets: secretsChk.checked,
          overwrite: false,
        });
        const count = res?.result?.total_copied ?? 0;
        modal.close();
        const imported = res.extensions_imported ?? res.result?.extensions ?? res.extensions;
        const suffix = imported == null ? '' : ' · ' + t('Extensions') + ' × ' + imported;
        showToast(t('Imported ${count} items from SillyTavern', { count }) + suffix, 'success', 5000);
        refreshResources(['characters', 'chats', 'worlds', 'presets', 'rooms', 'settings', 'secrets', 'extensions']);
        if (imported) {
          api.getSettings().then(settings => {
            store.settings = settings;
            emitState('settings');
            return extensionLoader.loadAllExtensions(getRuntime());
          }).catch(console.error).finally(() => emitState('extensions'));
        }
      } catch (err) {
        importBtn.disabled = false;
        skipBtn.disabled = false;
        importBtn.textContent = t('Import SillyTavern Data');
        showToast(err?.message || t('Import failed'), 'error', 5000);
      }
    });
  }
}

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', boot);
} else {
  boot();
}
