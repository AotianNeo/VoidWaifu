/**
 * VoidWaifu Zero-Truncation 60 FPS Chat View.
 * - Renders ALL messages in the live DOM (Ctrl+F / Cmd+F finds #1 to #1500+ natively).
 * - Progressive rAF hydration for huge chats (>200 messages) with scrollHeight delta anchoring.
 * - Single-node rAF-coalesced SSE streaming updates (zero full-chat re-render).
 * - Pure DOM APIs and custom in-app modals everywhere.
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
  getGlobalActiveWorlds,
  getActivePresetName,
  resolveActiveConnection,
} from '../state.js';
import { renderMarkdown, renderReasoningDetails, extractInlineThink } from '../markdown.js';
import { buildToolEventsBlock, buildActionCardsBlock, upsertActionRecord } from '../tool_cards.js';
import { t } from '../i18n.js';

import {
  eventSource, event_types as E, serializeExtensionPrompts, registerChatHooks, interceptHistory, decodeCarrierStreamDelta, extractCarrierToolText,
  getRegisteredOpenAITools, invokeRegisteredToolCall, functionCalls,
  executeSlashCommandsWithOptions, SlashCommandParser, formatExtensionMessage, syncBindings,
} from '../st_compat/index.js';
import { ensureSTDomHosts, mountExtensionsMenu, parkExtensionsMenu } from './extensions.js';

function notifyST(event, ...args) {
  return eventSource.emit(event, ...args).catch(() => {});
}

// Discovery and chat hydration run in parallel. Late extensions need the initial chat too.
let runtimeReady = false;
eventSource.once(E.APP_READY, () => {
  runtimeReady = true;
  emitState('st-ready');
});

const SYNC_TAIL_COUNT = 40;
const CHUNK_BATCH_SIZE = 60;
const HUGE_CHAT_THRESHOLD = 200;

/**
 * Helper to normalize array or wrapped API responses safely.
 */
function unwrapArray(res, ...keys) {
  if (Array.isArray(res)) return res;
  if (res && typeof res === 'object') {
    for (const k of keys) {
      if (Array.isArray(res[k])) return res[k];
    }
  }
  return [];
}

/**
 * Formats an ISO or SillyTavern timestamp cleanly.
 */
function formatTimestamp(raw) {
  if (!raw) return '';
  if (typeof raw === 'number') {
    return new Date(raw).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }
  const parsed = Date.parse(raw);
  if (!Number.isNaN(parsed)) {
    return new Date(parsed).toLocaleString([], {
      month: 'short',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
    });
  }
  return String(raw).slice(0, 24);
}

/**
 * Resolves the active provider/model/baseUrl from settings.json.
 */
function resolveConnectionConfig() {
  return resolveActiveConnection(store.settings);
}

function formatDirLabel(dirPath) {
  const clean = String(dirPath || '').replace(/[\\/]+$/, '');
  if (!clean) return t('Local Dir');
  const parts = clean.split(/[\\/]/);
  return parts[parts.length - 1] || clean;
}

/**
 * Builds the Chat View root node and binds reactive listeners.
 * @returns {{ root: HTMLElement, focusCharacterFilter: () => void, refresh: () => void, destroy: () => void }}
 */
export function createChatView() {
  let renderEpoch = 0;
  let hydrationRafId = 0;
  let charFilterQuery = '';
  const msgNodeMap = new Map(); // index -> HTMLElement

  const root = el('div', { className: 'vw-chat-layout' });
  const backdrop = el('div', {
    className: 'vw-sidebar-backdrop',
    onClick: () => {
      store.mobileDrawerOpen = false;
      emitState('drawer');
    },
  });

  // ============================================================
  // Left Sidebar: Characters + Chats
  // ============================================================
  const sidebar = el('aside', { className: 'vw-sidebar', 'aria-label': t('Characters and chats') });

  const charFilterInput = el('input', {
    id: 'vw-char-filter',
    type: 'search',
    className: 'vw-input',
    placeholder: t('Filter characters... (Cmd/Ctrl+K)'),
    'aria-label': t('Filter characters'),
  });

  const importFileInput = el('input', {
    type: 'file',
    accept: '.png,.json',
    hidden: true,
  });
  importFileInput.addEventListener('change', async () => {
    const file = importFileInput.files && importFileInput.files[0];
    importFileInput.value = '';
    if (!file) return;
    try {
      const imported = await api.importCharacter(file);
      showToast(t('Imported character: ${name}', { name: imported?.name || file.name }), 'success');
      await reloadCharacters(imported?.avatar || null);
    } catch (err) {
      showToast(err.message || t('Character import failed'), 'error');
    }
  });

  const charHeader = el(
    'div',
    { className: 'vw-section-title' },
    el('span', { textContent: t('Characters') }),
    el(
      'div',
      { className: 'vw-row' },
      el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs vw-btn-cyan',
        textContent: `+ ${t('Import')}`,
        onClick: () => importFileInput.click(),
      }),
      el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs',
        textContent: t('Edit'),
        onClick: () => {
          store.view = 'characters';
          emitState('view');
        },
      }),
    ),
  );

  const charListEl = el('div', { className: 'vw-scroll-list' });
  const charSection = el(
    'div',
    { className: 'vw-sidebar-block vw-sidebar-chars' },
    charHeader,
    charFilterInput,
    importFileInput,
    charListEl,
  );

  const chatHeaderSide = el(
    'div',
    { className: 'vw-section-title' },
    el('span', { textContent: t('Chats') }),
    el(
      'div',
      { className: 'vw-row' },
      el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs',
        textContent: t('Search'),
        onClick: () => openChatSearchModal(),
      }),
      el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs vw-btn-primary',
        textContent: `+ ${t('New')}`,
        onClick: () => handleCreateChat(),
      }),
    ),
  );

  const chatListEl = el('div', { className: 'vw-scroll-list' });
  const chatSection = el(
    'div',
    { className: 'vw-sidebar-block vw-sidebar-chats' },
    chatHeaderSide,
    chatListEl,
  );

  sidebar.appendChild(charSection);
  sidebar.appendChild(chatSection);

  // ============================================================
  // Main Chat Stage
  // ============================================================
  const stage = el('section', { className: 'vw-chat-stage', 'aria-label': t('Active conversation') });

  const headerAvatar = el('img', {
    className: 'vw-chat-header-avatar',
    alt: '',
    src: '/assets/logo.svg',
  });
  headerAvatar.addEventListener('error', () => {
    headerAvatar.src = '/assets/logo.svg';
  });

  const headerCharName = el('span', { textContent: t('Select a Character') });
  const headerMsgCount = el('span', { className: 'vw-pill vw-pill-cyan', textContent: t('${count} msgs', { count: 0 }) });
  const headerFile = el('div', { className: 'vw-chat-header-file', textContent: t('No chat loaded') });

  const sandboxSelect = el('select', {
    className: 'vw-select vw-chat-sandbox-select vw-mono',
    dataset: { testid: 'chat-sandbox-select' },
    title: t('Local command execution permission'),
    'aria-label': t('Local command execution permission'),
  });
  for (const optDef of [
    { value: 'danger-full-access', label: t('Full Access') },
    { value: 'workspace-write', label: t('Workspace Write') },
    { value: 'read-only', label: t('Read Only') },
  ]) {
    sandboxSelect.appendChild(el('option', { value: optDef.value, textContent: optDef.label }));
  }
  sandboxSelect.addEventListener('change', async () => {
    const chosen = sandboxSelect.value || 'danger-full-access';
    const nextOai = { ...(store.settings?.oai_settings || {}), codex_sandbox: chosen };
    store.settings = { ...(store.settings || {}), sandbox: chosen, oai_settings: nextOai };
    try {
      await api.patchSettings({ sandbox: chosen, oai_settings: nextOai });
      emitState('settings');
    } catch (err) {
      showToast(err.message || t('Failed to save engine config'), 'error');
    }
  });

  const workDirPill = el('button', {
    type: 'button',
    className: 'vw-pill vw-pill-cyan vw-workdir-pill vw-mono',
    dataset: { testid: 'chat-workdir-btn' },
    title: t('Set working directory for local commands'),
    textContent: `⌘ ${t('Local Dir')}`,
    onClick: async () => {
      const currentDir = resolveConnectionConfig().workDir || store.health?.cwd || '';
      const next = await showPromptModal({
        title: t('Working Directory'),
        label: t('Local directory where characters execute commands (leave blank for server directory):'),
        initialValue: currentDir,
        placeholder: store.health?.cwd || '/path/to/project',
        confirmText: t('Save'),
      });
      if (next === null) return;
      const trimmed = String(next).trim();
      const nextOai = { ...(store.settings?.oai_settings || {}), work_dir: trimmed };
      store.settings = { ...(store.settings || {}), work_dir: trimmed, oai_settings: nextOai };
      updateStageHeader();
      try {
        await api.patchSettings({ work_dir: trimmed, oai_settings: nextOai });
        emitState('settings');
        showToast(trimmed ? t('Working directory set: ${path}', { path: trimmed }) : t('Reset to server directory'), 'success');
      } catch (err) {
        showToast(err.message || t('Failed to save engine config'), 'error');
      }
    },
  });

  const presetPill = el('button', {
    type: 'button',
    className: 'vw-pill vw-pill-violet',
    title: t('Active OpenAI preset — click to configure'),
    textContent: t('Preset: ${name}', { name: t('Default') }),
    onClick: () => {
      store.view = 'presets';
      emitState('view');
    },
  });

  const worldPill = el('button', {
    type: 'button',
    className: 'vw-pill vw-pill-magenta',
    title: t('Active World Info lorebooks — click to configure'),
    textContent: t('WI: ${count}', { count: 0 }),
    onClick: () => {
      store.view = 'worldinfo';
      emitState('view');
    },
  });

  const inspectBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-sm',
    textContent: t('Inspect Prompt'),
    onClick: () => openPromptInspector(),
  });

  const headerStopBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-sm vw-btn-danger',
    textContent: `■ ${t('Stop')}`,
    hidden: true,
    onClick: () => stopGeneration(),
  });

  let headerMetaOpen = false;
  const headerMetaToggleBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-xs vw-header-meta-toggle',
    textContent: '⚙',
    title: t('Inspect Prompt'),
    'aria-label': t('Local command execution permission'),
    'aria-expanded': 'false',
    onClick: () => {
      headerMetaOpen = !headerMetaOpen;
      chatStageHeader.classList.toggle('is-meta-open', headerMetaOpen);
      headerMetaToggleBtn.classList.toggle('is-active', headerMetaOpen);
      headerMetaToggleBtn.setAttribute('aria-expanded', headerMetaOpen ? 'true' : 'false');
    },
  });

  const chatStageHeader = el(
    'div',
    { className: 'vw-chat-header' },
    el(
      'div',
      { className: 'vw-chat-header-id' },
      headerAvatar,
      el(
        'div',
        { className: 'vw-chat-header-titles' },
        el('div', { className: 'vw-chat-header-char' }, headerCharName, headerMsgCount),
        headerFile,
      ),
    ),
    el('div', { className: 'vw-chat-header-quick' }, headerStopBtn, headerMetaToggleBtn),
    el('div', { className: 'vw-chat-header-meta' }, sandboxSelect, workDirPill, presetPill, worldPill, inspectBtn),
  );

  const hydrateBanner = el('div', { className: 'vw-hydrate-banner' });
  const streamEl = el('div', { id: 'chat-stream', role: 'log', 'aria-live': 'off' });

  // Composer
  const composerInput = el('textarea', {
    id: 'send_textarea', className: 'vw-composer-input',
    rows: 1,
    placeholder: t('Write a message...'),
    'aria-label': t('Message composer'),
  });

  const sendBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-primary',
    textContent: t('Send'),
  });

  const regenLastBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-sm',
    textContent: `↻ ${t('Regenerate')}`,
    onClick: () => handleRegenerateLast(),
  });

  const mobileRegenBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-xs vw-composer-mobile-action',
    textContent: '↻',
    title: t('Regenerate'),
    'aria-label': t('Regenerate'),
    onClick: () => handleRegenerateLast(),
  });

  const enterCheckbox = el('input', { type: 'checkbox', checked: store.enterToSend });
  enterCheckbox.addEventListener('change', () => {
    store.enterToSend = enterCheckbox.checked;
  });

  const composerHint = el('span', {
    className: 'vw-mono',
    textContent: t('Zero-truncation DOM • Ctrl+F searches full history'),
  });

  const popover = el('div', { className: 'vw-ext-menu-popover', hidden: true });
  mountExtensionsMenu(popover);
  popover.append(el('div', { className: 'vw-field-hint' }, t('Extensions Menu')));
  function showMenu(open) {
    popover.hidden = !open;
    menuButton.setAttribute('aria-expanded', String(open));
  }
  const menuButton = el('button', {
    id: 'extensionsMenuButton', type: 'button', className: 'vw-btn vw-btn-sm',
    'data-testid': 'extensions-menu-btn', title: t('Extensions Menu'), 'aria-label': t('Extensions Menu'),
    'aria-expanded': 'false', 'aria-controls': 'extensionsMenu', onClick: () => showMenu(popover.hidden),
  }, '⊞');
  const menuAnchor = el('div', { className: 'vw-ext-menu-anchor' }, menuButton, popover);
  const dismiss = event => {
    if (popover.hidden) return;
    if (event.key === 'Escape' || (event.type === 'pointerdown' && !menuAnchor.contains(event.target))) showMenu(false);
  };
  document.addEventListener('pointerdown', dismiss);
  document.addEventListener('keydown', dismiss);

  const composerWrap = el(
    'div',
    { className: 'vw-composer-wrap' },
    el(
      'div',
      { className: 'vw-composer-inner' },
      ensureSTDomHosts().quickReplies,
      el('div', { className: 'vw-composer-box' }, menuAnchor, composerInput, mobileRegenBtn, sendBtn),
      el(
        'div',
        { className: 'vw-composer-bar' },
        el(
          'div',
          { className: 'vw-row-wrap' },
          el('label', { className: 'vw-toggle' }, enterCheckbox, t('Enter sends (Shift+Enter newline)')),
          regenLastBtn,
        ),
        composerHint,
      ),
    ),
  );

  stage.appendChild(chatStageHeader);
  stage.appendChild(hydrateBanner);
  stage.appendChild(streamEl);
  stage.appendChild(composerWrap);

  root.appendChild(backdrop);
  root.appendChild(sidebar);
  root.appendChild(stage);

  // ============================================================
  // Composer Sizing & Send Wire-up
  // ============================================================
  function autoSizeComposer() {
    const compact = window.innerWidth <= 860;
    const minH = compact ? 32 : 40;
    const maxH = compact ? 110 : 200;
    composerInput.style.height = 'auto';
    const nextH = Math.min(maxH, Math.max(minH, composerInput.scrollHeight));
    composerInput.style.height = `${nextH}px`;
  }

  composerInput.addEventListener('input', autoSizeComposer);
  composerInput.addEventListener('keydown', (ev) => {
    if (ev.key !== 'Enter') return;
    if (store.enterToSend) {
      if (!ev.shiftKey && !ev.isComposing) {
        ev.preventDefault();
        handleSendOrStop();
      }
    } else if ((ev.metaKey || ev.ctrlKey) && !ev.isComposing) {
      ev.preventDefault();
      handleSendOrStop();
    }
  });

  sendBtn.addEventListener('click', handleSendOrStop);

  charFilterInput.addEventListener('input', () => {
    charFilterQuery = charFilterInput.value.trim().toLowerCase();
    renderCharacterList();
  });

  // ============================================================
  // Data Loading Helpers
  // ============================================================
  async function reloadCharacters(selectAvatar = null) {
    try {
      const res = await api.listCharacters();
      store.characters = unwrapArray(res, 'characters', 'items');
      emitState('characters');
      if (selectAvatar) {
        await selectCharacter(selectAvatar);
      } else if (!store.activeCharacterAvatar && store.characters.length > 0) {
        const savedAvatar = store.settings?.active_character;
        const match = store.characters.find((c) => c.avatar === savedAvatar) || store.characters[0];
        await selectCharacter(match.avatar);
      } else {
        renderCharacterList();
      }
    } catch (err) {
      showToast(err.message || t('Failed to load characters'), 'error');
    }
  }

  let pendingSelection;
  function selectCharacter(avatar) {
    let resolveReady;
    const selection = new Promise(resolve => { resolveReady = resolve; });
    pendingSelection = selection;
    // Extension listeners can await sends while selectCharacter still awaits them.
    const ready = () => {
      if (pendingSelection === selection) pendingSelection = null;
      resolveReady();
    };
    return openCharacter(avatar, ready).finally(ready);
  }

  async function openCharacter(avatar, ready) {
    if (!avatar) return;
    stopGeneration();
    store.activeCharacterAvatar = avatar;
    store.mobileDrawerOpen = false;
    emitState('drawer');

    const summary = store.characters.find((c) => c.avatar === avatar) || null;
    store.activeCharacter = summary;
    renderCharacterList();
    updateStageHeader();

    try {
      const [fullCard, chatsRes] = await Promise.all([
        api.getCharacter(avatar).catch(() => summary),
        api.listChats(avatar),
      ]);
      if (store.activeCharacterAvatar !== avatar) return;
      store.activeCharacter = fullCard || summary;
      store.chats = unwrapArray(chatsRes, 'chats', 'files', 'items');
      renderChatList();
      updateStageHeader();

      if (store.chats.length > 0) {
        const firstChat = store.chats[0];
        const fileName = typeof firstChat === 'string' ? firstChat : (firstChat.file_name || firstChat.file || firstChat.name);
        await loadChat(avatar, fileName, ready);
      } else {
        await handleCreateChat(true, ready);
      }
    } catch (err) {
      showToast(err.message || t('Failed to open character'), 'error');
    }
  }

  async function announceChat() {
    if (!runtimeReady || !root.isConnected) return;
    const file = store.activeChatFile;
    syncBindings();
    await notifyST(E.CHAT_CHANGED, file);
    if (store.activeChatFile === file) await notifyST(E.CHAT_LOADED, file);
  }

  async function loadChat(character, fileName, ready) {
    if (!character || !fileName) return;
    stopGeneration();
    try {
      const data = await api.getChat(character, fileName);
      if (store.activeCharacterAvatar !== character) return;
      store.activeChatFile = data?.file_name || data?.file || fileName;
      store.chatHeader = data?.header || {};
      store.messages = Array.isArray(data?.messages) ? data.messages : [];
      store.chatSize = Number(data?.file_size ?? data?.size ?? 0);
      store.chatTailHash = String(data?.tail_hash || data?.tailHash || '');
      renderChatList();
      updateStageHeader();
      renderFullChatStream();
      ready?.();
      await announceChat();
    } catch (err) {
      showToast(err.message || t('Failed to load chat history'), 'error');
    }
  }

  async function handleCreateChat(silent = false, ready) {
    const avatar = store.activeCharacterAvatar;
    if (!avatar) {
      showToast(t('Select a character first'), 'warn');
      return;
    }
    try {
      const created = await api.createChat(avatar, getUserName());
      const fileName = created?.file_name || created?.file || created?.name;
      const chatsRes = await api.listChats(avatar);
      if (store.activeCharacterAvatar !== avatar) return;
      store.chats = unwrapArray(chatsRes, 'chats', 'files', 'items');
      if (fileName) {
        await loadChat(avatar, fileName, ready);
      } else if (created && Array.isArray(created.messages)) {
        store.activeChatFile = fileName || 'chat.jsonl';
        store.chatHeader = created.header || {};
        store.messages = created.messages;
        store.chatSize = Number(created.file_size ?? created.size ?? 0);
        store.chatTailHash = String(created.tail_hash || '');
        renderChatList();
        updateStageHeader();
        renderFullChatStream();
        ready?.();
        await announceChat();
      }
      if (!silent) showToast(t('Started new chat session'), 'success');
    } catch (err) {
      showToast(err.message || t('Failed to create chat'), 'error');
    }
  }

  async function handleRenameChat(oldName) {
    const avatar = store.activeCharacterAvatar;
    if (!avatar || !oldName) return;
    const nextName = await showPromptModal({
      title: t('Rename Chat'),
      label: t('New filename'),
      initialValue: oldName.replace(/\.jsonl$/i, ''),
      confirmText: t('Rename'),
    });
    if (!nextName) return;
    try {
      const res = await api.renameChat(avatar, oldName, nextName);
      const renamedFile = res?.file_name || res?.new_name || (nextName.endsWith('.jsonl') ? nextName : `${nextName}.jsonl`);
      if (store.activeChatFile === oldName) {
        store.activeChatFile = renamedFile;
      }
      const chatsRes = await api.listChats(avatar);
      store.chats = unwrapArray(chatsRes, 'chats', 'files', 'items');
      renderChatList();
      updateStageHeader();
      showToast(t('Chat renamed'), 'success');
    } catch (err) {
      showToast(err.message || t('Rename failed'), 'error');
    }
  }

  async function handleDeleteChat(fileName) {
    const avatar = store.activeCharacterAvatar;
    if (!avatar || !fileName) return;
    const ok = await showConfirm({
      title: t('Delete Chat'),
      message: t('Permanently delete "${name}"? This cannot be undone.', { name: fileName }),
      confirmText: t('Delete Chat'),
      danger: true,
    });
    if (!ok) return;
    try {
      await api.deleteChat(avatar, fileName);
      const chatsRes = await api.listChats(avatar);
      store.chats = unwrapArray(chatsRes, 'chats', 'files', 'items');
      if (store.activeChatFile === fileName) {
        store.activeChatFile = null;
        store.messages = [];
        if (store.chats.length > 0) {
          const next = store.chats[0];
          const nextName = typeof next === 'string' ? next : (next.file_name || next.file || next.name);
          await loadChat(avatar, nextName);
        } else {
          renderChatList();
          updateStageHeader();
          renderFullChatStream();
        }
      } else {
        renderChatList();
      }
      showToast(t('Chat deleted'), 'info');
    } catch (err) {
      showToast(err.message || t('Delete failed'), 'error');
    }
  }

  // ============================================================
  // Rendering: Sidebar & Header
  // ============================================================
  function renderCharacterList() {
    const frag = document.createDocumentFragment();
    const list = store.characters.filter((c) => {
      if (!charFilterQuery) return true;
      const hay = `${c.name || ''} ${(c.tags || []).join(' ')} ${c.avatar || ''}`.toLowerCase();
      return hay.includes(charFilterQuery);
    });

    if (list.length === 0) {
      frag.appendChild(
        el(
          'div',
          { className: 'vw-empty' },
          el('div', { className: 'vw-empty-title', textContent: t('No characters') }),
          el('div', { textContent: t('Import a SillyTavern PNG/JSON card or create one in Characters.') }),
        ),
      );
      charListEl.replaceChildren(frag);
      return;
    }

    for (const ch of list) {
      const avatar = ch.avatar || '';
      const active = avatar === store.activeCharacterAvatar;
      const thumb = el('img', {
        className: 'vw-char-thumb',
        loading: 'lazy',
        alt: '',
        src: avatar ? api.getCharacterThumbUrl(avatar) : '/assets/logo.svg',
      });
      thumb.addEventListener('error', () => {
        thumb.src = '/assets/logo.svg';
      });

      const subText = Array.isArray(ch.tags) && ch.tags.length > 0
        ? ch.tags.slice(0, 3).join(' · ')
        : (ch.description || ch.first_mes || avatar).slice(0, 48);

      const item = el(
        'button',
        {
          type: 'button',
          className: active ? 'vw-char-item is-active' : 'vw-char-item',
          onClick: () => selectCharacter(avatar),
        },
        thumb,
        el(
          'div',
          { className: 'vw-char-meta' },
          el('span', { className: 'vw-char-name', textContent: ch.name || avatar }),
          el('span', { className: 'vw-char-sub', textContent: subText }),
        ),
      );
      frag.appendChild(item);
    }

    charListEl.replaceChildren(frag);
  }

  function renderChatList() {
    const frag = document.createDocumentFragment();
    if (!store.activeCharacterAvatar) {
      frag.appendChild(el('div', { className: 'vw-field-hint', textContent: t('Select a character to view chats.') }));
      chatListEl.replaceChildren(frag);
      return;
    }
    if (store.chats.length === 0) {
      frag.appendChild(el('div', { className: 'vw-field-hint', textContent: t('No saved chats yet.') }));
      chatListEl.replaceChildren(frag);
      return;
    }

    for (const entry of store.chats) {
      const fileName = typeof entry === 'string' ? entry : (entry.file_name || entry.file || entry.name || '');
      const msgCount = typeof entry === 'object' ? (entry.chat_items ?? entry.message_count) : undefined;
      const byteSize = typeof entry === 'object' ? (entry.file_size ?? entry.size) : undefined;
      const count = msgCount !== undefined
        ? t('${count} msgs', { count: msgCount })
        : (byteSize ? `${Math.round(byteSize / 1024)} KB` : '');
      const active = fileName === store.activeChatFile;

      const row = el(
        'div',
        {
          className: active ? 'vw-chat-item is-active' : 'vw-chat-item',
          onClick: () => loadChat(store.activeCharacterAvatar, fileName),
        },
        el(
          'div',
          { className: 'vw-chat-item-info' },
          el('div', { className: 'vw-chat-item-name', textContent: fileName.replace(/\.jsonl$/i, '') }),
          count ? el('div', { className: 'vw-chat-item-meta', textContent: count }) : null,
        ),
        el(
          'div',
          { className: 'vw-chat-item-ops' },
          el('button', {
            type: 'button',
            className: 'vw-btn vw-btn-xs vw-btn-ghost',
            title: t('Rename chat'),
            textContent: '✎',
            onClick: (ev) => {
              ev.stopPropagation();
              handleRenameChat(fileName);
            },
          }),
          el('button', {
            type: 'button',
            className: 'vw-btn vw-btn-xs vw-btn-ghost',
            title: t('Delete chat'),
            textContent: '×',
            onClick: (ev) => {
              ev.stopPropagation();
              handleDeleteChat(fileName);
            },
          }),
        ),
      );
      frag.appendChild(row);
    }

    chatListEl.replaceChildren(frag);
  }

  function updateStageHeader() {
    const ch = store.activeCharacter;
    headerCharName.textContent = ch?.name || t('Select a Character');
    headerAvatar.src = ch?.avatar ? api.getCharacterThumbUrl(ch.avatar) : '/assets/logo.svg';
    headerFile.textContent = store.activeChatFile || t('No active chat');
    headerMsgCount.textContent = t('${count} msgs', { count: store.messages.length });

    const conn = resolveConnectionConfig();
    sandboxSelect.value = conn.sandbox || 'danger-full-access';
    const activeDir = conn.workDir || store.health?.cwd || '';
    workDirPill.textContent = `⌘ ${formatDirLabel(activeDir)}`;
    workDirPill.title = activeDir ? `${t('Working Directory')}: ${activeDir}` : t('Set working directory for local commands');

    presetPill.textContent = t('Preset: ${name}', { name: getActivePresetName() });
    const worlds = getGlobalActiveWorlds();
    worldPill.textContent = t('WI: ${count}', { count: worlds.length });

    headerStopBtn.hidden = !store.streaming;
    sendBtn.textContent = store.streaming ? `■ ${t('Stop')}` : t('Send');
    sendBtn.className = store.streaming ? 'vw-btn vw-btn-danger' : 'vw-btn vw-btn-primary';
    regenLastBtn.disabled = store.streaming || !store.activeCharacterAvatar || store.messages.length === 0;
  }

  // ============================================================
  // Rendering: Zero-Truncation Message Stream & Chunked Hydration
  // ============================================================
  function cancelPendingHydration() {
    renderEpoch += 1;
    if (hydrationRafId) {
      cancelAnimationFrame(hydrationRafId);
      hydrationRafId = 0;
    }
    hydrateBanner.classList.remove('is-visible');
    hydrateBanner.textContent = '';
  }

  function renderFullChatStream() {
    cancelPendingHydration();
    const myEpoch = renderEpoch;
    msgNodeMap.clear();

    const msgs = store.messages;
    if (!store.activeCharacterAvatar) {
      streamEl.replaceChildren(
        el(
          'div',
          { className: 'vw-empty' },
          el('img', { src: '/assets/logo.svg', alt: 'VoidWaifu', width: 64, height: 64 }),
          el('div', { className: 'vw-empty-title', textContent: t('VoidWaifu Studio Ready') }),
          el('div', { textContent: t('Choose a character on the left or import a PNG/JSON card to begin.') }),
        ),
      );
      return;
    }

    if (msgs.length === 0) {
      streamEl.replaceChildren(
        el(
          'div',
          { className: 'vw-empty' },
          el('div', { className: 'vw-empty-title', textContent: t('Empty chat with ${name}', { name: store.activeCharacter?.name || t('Character') }) }),
          el('div', { textContent: t('Send a message below to kick off the conversation.') }),
        ),
      );
      return;
    }

    // Small/medium chats (<=200): synchronous single-fragment mount
    if (msgs.length <= HUGE_CHAT_THRESHOLD) {
      const frag = document.createDocumentFragment();
      for (let i = 0; i < msgs.length; i += 1) {
        const node = buildMessageNode(msgs[i], i, false);
        msgNodeMap.set(i, node);
        frag.appendChild(node);
      }
      streamEl.replaceChildren(frag);
      streamEl.scrollTop = streamEl.scrollHeight;
      return;
    }

    // Huge chats (>200): render last 40 synchronously for instant bottom paint,
    // then hydrate older messages backwards in rAF batches with scrollHeight delta anchoring!
    const tailStart = Math.max(0, msgs.length - SYNC_TAIL_COUNT);
    const tailFrag = document.createDocumentFragment();
    for (let i = tailStart; i < msgs.length; i += 1) {
      const node = buildMessageNode(msgs[i], i, false);
      msgNodeMap.set(i, node);
      tailFrag.appendChild(node);
    }
    streamEl.replaceChildren(tailFrag);
    streamEl.scrollTop = streamEl.scrollHeight;

    let cursor = tailStart; // next older upper bound (exclusive)
    hydrateBanner.classList.add('is-visible');

    const hydrateNextBatch = () => {
      if (myEpoch !== renderEpoch) return;
      if (cursor <= 0) {
        hydrateBanner.classList.remove('is-visible');
        hydrateBanner.textContent = '';
        hydrationRafId = 0;
        return;
      }

      const batchStart = Math.max(0, cursor - CHUNK_BATCH_SIZE);
      const batchFrag = document.createDocumentFragment();
      for (let i = batchStart; i < cursor; i += 1) {
        const node = buildMessageNode(msgs[i], i, false);
        msgNodeMap.set(i, node);
        batchFrag.appendChild(node);
      }

      const prevScrollHeight = streamEl.scrollHeight;
      const prevScrollTop = streamEl.scrollTop;
      streamEl.insertBefore(batchFrag, streamEl.firstChild);
      const heightDelta = streamEl.scrollHeight - prevScrollHeight;
      streamEl.scrollTop = prevScrollTop + heightDelta;

      cursor = batchStart;
      const loadedCount = msgs.length - cursor;
      hydrateBanner.textContent = t('Hydrating full chat history: ${loaded} / ${total} messages (Ctrl+F ready)', {
        loaded: loadedCount,
        total: msgs.length,
      });

      if (cursor > 0) {
        hydrationRafId = requestAnimationFrame(hydrateNextBatch);
      } else {
        hydrateBanner.classList.remove('is-visible');
        hydrateBanner.textContent = '';
        hydrationRafId = 0;
      }
    };

    hydrationRafId = requestAnimationFrame(hydrateNextBatch);
  }

  /**
   * Builds a single .vw-msg DOM element using pure DOM APIs.
   */
  function buildMessageNode(msg, index, isStreaming) {
    const isUser = Boolean(msg.is_user);
    const isSystem = Boolean(msg.is_system);

    const classes = ['vw-msg', 'mes'];
    if (isUser) classes.push('is-user');
    if (isSystem) classes.push('is-system');
    if (isStreaming) classes.push('is-streaming');

    const article = el('article', {
      className: classes.join(' '),
      mesid: String(index),
      dataset: { idx: String(index), mesid: String(index) },
    });

    // Avatar column
    const avatarWrap = el('div', { className: 'vw-msg-avatar' });
    if (isUser) {
      const uname = msg.name || getUserName();
      avatarWrap.textContent = uname.slice(0, 2).toUpperCase();
    } else if (isSystem) {
      avatarWrap.textContent = 'SYS';
    } else if (store.activeCharacterAvatar) {
      const img = el('img', {
        loading: 'lazy',
        alt: '',
        src: api.getCharacterThumbUrl(store.activeCharacterAvatar),
      });
      img.addEventListener('error', () => {
        avatarWrap.replaceChildren(document.createTextNode((msg.name || 'AI').slice(0, 2).toUpperCase()));
      });
      avatarWrap.appendChild(img);
    } else {
      avatarWrap.textContent = 'AI';
    }

    // Header row
    const authorName = msg.name || (isUser ? getUserName() : store.activeCharacter?.name || t('Assistant'));
    const actionsRow = el(
      'div',
      { className: 'vw-msg-actions' },
      el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs vw-btn-ghost',
        title: t('Copy raw message'),
        textContent: t('Copy'),
        onClick: async () => {
          try {
            await navigator.clipboard.writeText(String(msg.mes || ''));
            showToast(t('Message copied'), 'success');
          } catch {
            showToast(t('Copy failed'), 'error');
          }
        },
      }),
      el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs vw-btn-ghost',
        title: t('Edit message'),
        textContent: t('Edit'),
        onClick: () => enterInlineEdit(article, index),
      }),
      !isUser
        ? el('button', {
            type: 'button',
            className: 'vw-btn vw-btn-xs vw-btn-ghost',
            title: t('Regenerate swipe'),
            textContent: '↻',
            onClick: () => handleRegenerateAt(index),
          })
        : null,
      el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs vw-btn-ghost',
        title: t('Delete message'),
        textContent: '×',
        onClick: () => handleDeleteMessage(index),
      }),
    );

    const head = el(
      'div',
      { className: 'vw-msg-head' },
      el(
        'div',
        { className: 'vw-msg-author-row' },
        el('span', { className: 'vw-msg-author', textContent: authorName }),
        el('span', { className: 'vw-msg-idx', textContent: `#${index + 1}` }),
        msg.send_date ? el('span', { className: 'vw-msg-time', textContent: formatTimestamp(msg.send_date) }) : null,
      ),
      actionsRow,
    );

    // Body container
    const bodyEl = el('div', { className: 'vw-msg-body vw-md' });
    populateMessageBody(bodyEl, msg, isStreaming, index);

    // Footer (swipes + telemetry)
    const footer = buildMessageFooter(msg, index, isStreaming);

    const mainCol = el('div', { className: 'vw-msg-main' }, head, bodyEl, footer);
    article.appendChild(avatarWrap);
    article.appendChild(mainCol);
    if (!isStreaming) queueMicrotask(() => {
      if (article.isConnected) notifyST(isUser ? E.USER_MESSAGE_RENDERED : E.CHARACTER_MESSAGE_RENDERED, index);
    });
    return article;
  }

  function populateMessageBody(bodyEl, msg, isStreaming, index) {
    const frag = document.createDocumentFragment();
    const rawMes = formatExtensionMessage(String(msg.mes ?? ''), index, Boolean(msg.is_user));
    const explicitReasoning = String(msg.extra?.reasoning ?? '').trim();
    const inlineThink = extractInlineThink(rawMes);

    const combinedReasoning = explicitReasoning || inlineThink.reasoning;
    const displayBody = explicitReasoning ? rawMes : inlineThink.body;

    if (combinedReasoning) {
      frag.appendChild(
        renderReasoningDetails(combinedReasoning, {
          streaming: isStreaming && (inlineThink.thinkingOpen || !displayBody),
        }),
      );
    }

    const toolBlock = buildToolEventsBlock(msg.extra?.tool_events);
    if (toolBlock) {
      frag.appendChild(toolBlock);
    }

    const actionsBlock = buildActionCardsBlock(msg.extra?.actions);
    if (actionsBlock) {
      frag.appendChild(actionsBlock);
    }

    if (displayBody) {
      frag.appendChild(renderMarkdown(displayBody));
    } else if (isStreaming && !combinedReasoning && !toolBlock && !actionsBlock) {
      const p = el('p');
      p.appendChild(el('span', { className: 'vw-field-hint', textContent: t('Generating...') }));
      frag.appendChild(p);
    }

    if (isStreaming) {
      frag.appendChild(el('span', { className: 'vw-stream-cursor', 'aria-hidden': 'true' }));
    }

    bodyEl.replaceChildren(frag);
  }

  function buildMessageFooter(msg, index, isStreaming) {
    const swipes = Array.isArray(msg.swipes) ? msg.swipes : null;
    const swipeId = Number.isInteger(msg.swipe_id) ? msg.swipe_id : 0;
    const isLastAssistant = !msg.is_user && index === store.messages.length - 1;
    const showSwipes = !isStreaming && ((swipes && swipes.length > 1) || isLastAssistant);

    const metaParts = [];
    if (msg.extra?.model) metaParts.push(String(msg.extra.model));
    if (msg.extra?.token_count) metaParts.push(t('${count} tok', { count: msg.extra.token_count }));
    if (msg.extra?.duration_ms) metaParts.push(`${msg.extra.duration_ms}ms`);

    if (!showSwipes && metaParts.length === 0) {
      return null;
    }

    const footer = el('div', { className: 'vw-msg-footer' });

    if (showSwipes) {
      const total = swipes && swipes.length > 0 ? swipes.length : 1;
      const cur = Math.min(Math.max(0, swipeId), total - 1);

      const prevBtn = el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs',
        textContent: '‹',
        disabled: cur <= 0,
        title: t('Previous swipe'),
        onClick: () => handleSwipe(index, -1),
      });

      const countEl = el('span', {
        className: 'vw-swipe-count',
        textContent: `${cur + 1} / ${total}`,
      });

      const nextBtn = el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs',
        textContent: cur >= total - 1 && isLastAssistant ? '+' : '›',
        disabled: cur >= total - 1 && !isLastAssistant,
        title: cur >= total - 1 && isLastAssistant ? t('Generate new swipe') : t('Next swipe'),
        onClick: () => handleSwipe(index, 1),
      });

      footer.appendChild(el('div', { className: 'vw-swipe-bar' }, prevBtn, countEl, nextBtn));
    } else {
      footer.appendChild(el('span'));
    }

    if (metaParts.length > 0) {
      footer.appendChild(el('span', { textContent: metaParts.join(' · ') }));
    }
    return footer;
  }

  /**
   * Re-renders ONLY one message node in-place without disturbing the rest of the stream.
   */
  function rerenderSingleMessage(index, isStreaming = false) {
    const oldNode = msgNodeMap.get(index);
    const msg = store.messages[index];
    if (!oldNode || !msg) return;
    const fresh = buildMessageNode(msg, index, isStreaming);
    oldNode.replaceWith(fresh);
    msgNodeMap.set(index, fresh);
  }

  // ============================================================
  // Inline Edit, Swipe, Delete, Persist
  // ============================================================
  function enterInlineEdit(article, index) {
    const msg = store.messages[index];
    if (!msg || pendingTurn.has(msg)) return;
    const bodyEl = article.querySelector('.vw-msg-body');
    if (!bodyEl) return;

    const textarea = el('textarea', {
      className: 'vw-textarea',
      rows: Math.min(14, Math.max(4, String(msg.mes || '').split('\n').length + 1)),
      value: String(msg.mes || ''),
    });

    const saveBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-primary',
      textContent: t('Save Edit'),
      onClick: async () => {
        if (store.messages[index] !== msg || pendingTurn.has(msg)) return;
        const updated = textarea.value;
        msg.mes = updated;
        if (Array.isArray(msg.swipes) && Number.isInteger(msg.swipe_id) && msg.swipes[msg.swipe_id] !== undefined) {
          msg.swipes[msg.swipe_id] = updated;
        }
        rerenderSingleMessage(index, false);
        const { activeCharacterAvatar: originAvatar, activeChatFile: originFile,
          messages: originMessages, chatHeader: originHeader } = store;
        await notifyST(E.MESSAGE_EDITED, index);
        await persistFullChat(originAvatar, originFile, originMessages, originHeader);
        showToast(t('Message updated'), 'success');
      },
    });

    const cancelBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm',
      textContent: t('Cancel'),
      onClick: () => rerenderSingleMessage(index, false),
    });

    const editWrap = el(
      'div',
      { className: 'vw-msg-edit-box' },
      textarea,
      el('div', { className: 'vw-row' }, saveBtn, cancelBtn),
    );

    bodyEl.replaceChildren(editWrap);
    textarea.focus();
  }

  async function handleSwipe(index, delta) {
    const msg = store.messages[index];
    if (!msg || store.streaming) return;

    if (!Array.isArray(msg.swipes) || msg.swipes.length === 0) {
      msg.swipes = [String(msg.mes || '')];
      msg.swipe_id = 0;
    }

    const nextIdx = (Number.isInteger(msg.swipe_id) ? msg.swipe_id : 0) + delta;
    if (nextIdx < 0) return;

    // Generate a fresh swipe if advancing past the last swipe of the final assistant message
    if (nextIdx >= msg.swipes.length) {
      if (index === store.messages.length - 1 && !msg.is_user) {
        await handleRegenerateAt(index);
      }
      return;
    }

    msg.swipe_id = nextIdx;
    msg.mes = String(msg.swipes[nextIdx] ?? '');
    if (Array.isArray(msg.swipe_info) && msg.swipe_info[nextIdx]?.extra?.reasoning !== undefined) {
      msg.extra = { ...(msg.extra || {}), reasoning: msg.swipe_info[nextIdx].extra.reasoning };
    }
    rerenderSingleMessage(index, false);
    const { activeCharacterAvatar: originAvatar, activeChatFile: originFile,
      messages: originMessages, chatHeader: originHeader } = store;
    await notifyST(E.MESSAGE_SWIPED, index);
    await persistFullChat(originAvatar, originFile, originMessages, originHeader);
  }

  async function handleDeleteMessage(index, confirm = true) {
    if (store.streaming) return;
    if (!store.messages[index]) return;
    const ok = !confirm || await showConfirm({
      title: t('Delete Message'),
      message: t('Delete message #${num}?', { num: index + 1 }),
      confirmText: t('Delete'),
      danger: true,
    });
    if (!ok || store.streaming) return;

    store.messages.splice(index, 1);
    const { activeCharacterAvatar: originAvatar, activeChatFile: originFile,
      messages: originMessages, chatHeader: originHeader } = store;
    await notifyST(E.MESSAGE_DELETED, index);
    updateStageHeader();
    renderFullChatStream();
    await persistFullChat(originAvatar, originFile, originMessages, originHeader);
    showToast(t('Message deleted'), 'info');
  }

  function captureChat() {
    const history = store.messages;
    const originAvatar = store.activeCharacterAvatar;
    const originChatFile = store.activeChatFile;
    const sameChat = () => originAvatar === store.activeCharacterAvatar &&
      originChatFile === store.activeChatFile;
    return { history, sameChat };
  }

  // Keep the last committed version of reused swipes and omit new turn objects.
  const pendingTurn = new WeakMap();
  let chatWrites = Promise.resolve();
  const invalidatedHistories = new WeakSet();

  function updateIntegrity(data) {
    store.chatSize = Number(data.file_size ?? data.size);
    store.chatTailHash = String(data.tail_hash ?? data.tailHash ?? '');
  }

  async function saveHistory(sameChat, completed = [], avatar = store.activeCharacterAvatar,
      file = store.activeChatFile, header = store.chatHeader, history = store.messages) {
    const messages = history.map(msg =>
      pendingTurn.has(msg) && !completed.includes(msg) ? pendingTurn.get(msg) : msg,
    ).filter(Boolean);
    const result = await api.saveChat(avatar, file, header, messages);
    if (sameChat()) updateIntegrity(result);
  }

  function persistFullChat(targetAvatar = store.activeCharacterAvatar, targetChatFile = store.activeChatFile,
      targetMessages = store.messages, header = store.chatHeader, completed = []) {
    if (!targetAvatar || !targetChatFile) return;
    const sameChat = () => targetAvatar === store.activeCharacterAvatar && targetChatFile === store.activeChatFile;
    chatWrites = chatWrites.then(() => {
      if (invalidatedHistories.has(targetMessages)) return;
      return saveHistory(sameChat, completed, targetAvatar, targetChatFile, header, targetMessages);
    }).catch(err => showToast(err.message || t('Failed to save chat'), 'error'));
    return chatWrites;
  }

  function matchesMessage(a, b) {
    return Boolean(a.is_user) === Boolean(b.is_user) && a.mes === b.mes && a.send_date === b.send_date;
  }

  function appendTurnToChat(avatar, file, integrity, turn) {
    const sameChat = () => avatar === store.activeCharacterAvatar && file === store.activeChatFile;
    chatWrites = chatWrites.then(async () => {
      if (!file && sameChat()) return saveHistory(sameChat, turn);
      const { chatSize, chatTailHash } = sameChat() ? store : integrity;
      try {
        const result = await api.appendChat(avatar, file, chatSize, chatTailHash, turn);
        if (sameChat()) updateIntegrity(result);
      } catch (err) {
        if (err.status === 404 && sameChat()) return saveHistory(sameChat, turn);
        // Invalidate queued full saves before resolving an uncertain commit.
        if (sameChat()) {
          invalidatedHistories.add(store.messages);
          store.messages = store.messages.slice();
        }
        const remote = await api.getChat(avatar, file);
        const messages = remote.messages || [];
        const missing = turn.filter(msg => !messages.some(saved => matchesMessage(saved, msg)));
        if (sameChat()) {
          updateIntegrity(remote);
          store.chatHeader = remote.header || {};
          store.messages = [...messages, ...missing];
          updateStageHeader();
          renderFullChatStream();
        }
        if (missing.length) {
          const result = await api.appendChat(avatar, file, Number(remote.file_size ?? remote.size),
            String(remote.tail_hash ?? remote.tailHash ?? ''), missing);
          if (sameChat()) updateIntegrity(result);
        }
      }
    }).catch(err => showToast(err.message || t('Failed to save chat'), 'error'));
    return chatWrites;
  }

  // ============================================================
  // Streaming Generation (rAF-Coalesced, Single-Node Patching)
  // ============================================================
  let ownsStream = false;
  function stopGeneration() {
    // Keep streaming set until the aborted turn has removed its placeholder.
    store.abortController?.abort();
  }

  async function handleSendOrStop() {
    if (store.streaming) {
      stopGeneration();
      return;
    }
    // The character list renders before its chat arrives. Avoid creating a competing first chat.
    if (pendingSelection) {
      const selection = pendingSelection;
      await selection;
      if (!root.isConnected || pendingSelection || store.streaming) return;
    }
    const text = composerInput.value.trim();
    if (!text) return;
    composerInput.value = '';
    autoSizeComposer();
    const command = text.match(/^\/([^\s|]+)/)?.[1].toLowerCase();
    if (command && Object.hasOwn(SlashCommandParser.commands, command)) {
      try {
        const result = await executeSlashCommandsWithOptions(text, {
          handleExecutionErrors: true, handleParserErrors: true,
        });
        const last = text.split(/\|\s*(?=\/)/).at(-1).trim().split(/\s/)[0].toLowerCase();
        if (result.isError) showToast(result.errorMessage, 'error');
        else if (!result.isAborted && result.pipe?.trim() &&
            !/^\/(echo|send|sendas|sys|trigger|stop|inject|flushinject|(set|del)(global)?var)$/.test(last)) {
          showToast(result.pipe, 'info');
        }
      } catch (error) {
        showToast(error.message, 'error');
      }
      return;
    }
    await appendUserMessage(text, true);
  }

  function isNearBottom() {
    return streamEl.scrollHeight - streamEl.scrollTop - streamEl.clientHeight < 140;
  }

  async function appendUserMessage(text, generateReply = false) {
    if (pendingSelection) await pendingSelection;
    if (pendingSelection || store.streaming) return;
    if (!store.activeCharacterAvatar) {
      showToast(t('Select a character first'), 'warn');
      return;
    }
    if (!store.activeChatFile) {
      await handleCreateChat(true);
      if (!store.activeChatFile) return;
    }

    // Clear empty state placeholder if this is the first message
    if (store.messages.length === 0) {
      streamEl.replaceChildren();
    }

    const userMsg = {
      name: getUserName(),
      is_user: true,
      is_system: false,
      send_date: new Date().toISOString(),
      mes: text,
      extra: {},
    };

    const userIdx = store.messages.length;
    store.messages.push(userMsg);
    const userNode = buildMessageNode(userMsg, userIdx, false);
    msgNodeMap.set(userIdx, userNode);
    streamEl.appendChild(userNode);

    if (generateReply) return generate('normal', {}, userMsg);
    const { sameChat } = captureChat();
    await notifyST(E.MESSAGE_SENT, userIdx);
    if (sameChat() && store.messages[userIdx] === userMsg && !store.streaming) await persistFullChat();
    return text;
  }

  function handleRegenerateLast() {
    if (store.messages.length) return generate('regenerate');
  }

  function handleRegenerateAt(index) {
    return generate('regenerate', {}, null, index);
  }

  async function generate(type = 'normal', options = {}, userMsg = null, index = store.messages.length - 1) {
    if (store.streaming || !store.activeCharacterAvatar) return;
    const { history, sameChat } = captureChat();
    const ac = new AbortController();
    const { activeCharacterAvatar: avatar, activeChatFile: file, chatSize, chatTailHash } = store;
    let appendStarted = false;
    const appendTurn = turn => {
      appendStarted = true;
      return appendTurnToChat(avatar, file, { chatSize, chatTailHash }, turn);
    };
    let assistant;
    if (userMsg) pendingTurn.set(userMsg, null);
    ownsStream = true;
    store.abortController = ac;
    store.generationEpoch++;
    store.streaming = true;
    emitState('streaming');
    updateStageHeader();
    try {
      if (userMsg) {
        await notifyST(E.MESSAGE_SENT, index);
        if (!sameChat()) {
          ac.abort();
          return;
        }
      }
      await notifyST(E.GENERATION_STARTED, type, options, false);
      if (!sameChat()) return;
      if (userMsg) restorePending(userMsg);
      const isRegenerate = type === 'regenerate' || type === 'swipe';
      if (isRegenerate && (!history[index] || history[index].is_user)) {
        index = history.findLastIndex(message => !message.is_user && !message.is_system);
        if (index < 0) return;
      }
      const baseHistory = isRegenerate ? history.slice(0, index) : history;
      const intercept = await interceptHistory(baseHistory, type || 'normal');
      if (intercept?.aborted) ac.abort();
      const prompts = ac.signal.aborted ? null : await serializeExtensionPrompts(type);
      if (!sameChat()) return;
      if (ac.signal.aborted) {
        if (userMsg && !isRegenerate) await appendTurn([userMsg]);
        return;
      }
      const detached = type === 'quiet' || type === 'impersonate';
      const existing = history[index];
      const reuse = (isRegenerate || type === 'continue') && existing && !existing.is_user;
      const appendSwipe = isRegenerate;
      const now = new Date().toISOString();
      const msg = reuse ? existing : {
        name: store.activeCharacter?.name || 'Assistant', is_user: false, is_system: false,
        send_date: now, mes: '', swipes: [''], swipe_id: 0,
        swipe_info: [{ send_date: now, extra: {} }], extra: { reasoning: '' },
      };
      msg.extra ??= {};
      const previous = reuse ? { ...msg, swipes: msg.swipes?.slice(), swipe_info: msg.swipe_info?.slice() } : null;
      if (!detached) {
        assistant = msg;
        pendingTurn.set(msg, previous);
      }
      if (reuse && Array.isArray(msg.swipes) && msg.swipes.length && !Number.isInteger(msg.swipe_id)) msg.swipe_id = 0;
      if (appendSwipe) {
        if (!msg.swipes?.length) msg.swipes = [msg.mes || ''];
        msg.swipe_info ??= msg.swipes.map(() => ({ send_date: msg.send_date, extra: msg.extra }));
        msg.swipe_id = msg.swipes.push('') - 1;
        msg.swipe_info.push({ send_date: now, extra: {} });
        msg.mes = '';
        msg.extra = { ...msg.extra, reasoning: '' };
      }
      if (reuse) rerenderSingleMessage(index, true);
      else if (!detached) {
        index = store.messages.push(msg) - 1;
        if (!index) streamEl.replaceChildren();
        const node = buildMessageNode(msg, index, true);
        msgNodeMap.set(index, node);
        streamEl.appendChild(node);
        streamEl.scrollTop = streamEl.scrollHeight;
      }
      updateStageHeader();
      const promptText = userMsg?.mes ?? options.quietPrompt ?? options.prompt ??
        (type === 'impersonate' ? 'Write the next message as ' + getUserName() + '.' :
          type === 'continue' ? 'Continue the previous reply without repeating it.' : '');
      return await runStreamIntoMessage({ sameChat, appendTurn, promptText, assistantIdx: index, appendSwipe, msg, previous, ac,
        chatOverride: intercept.chatOverride ?? (isRegenerate ? baseHistory : undefined),
        ephemeralServer: Boolean(reuse || detached), userMsgForFallback: userMsg, prompts, detached, type, options });
    } finally {
      // A switch can happen during any awaited extension hook, even before streaming.
      if (userMsg && !appendStarted && !sameChat()) await appendTurn([userMsg]);
      pendingTurn.delete(userMsg);
      pendingTurn.delete(assistant);
      if (store.abortController === ac) {
        store.streaming = false;
        store.abortController = null;
        emitState('streaming');
        updateStageHeader();
      }
      ownsStream = false;
      if (ac.signal.aborted) await notifyST(E.GENERATION_STOPPED);
      else await notifyST(E.GENERATION_ENDED, sameChat() ? store.messages.length : history.length);
    }
  }

  // A same-chat reload may replace pending objects with copies or omit them.
  function restorePending(msg, before = store.messages.length) {
    const messages = store.messages;
    const index = messages.indexOf(msg);
    if (index >= 0) return index;
    const saved = pendingTurn.get(msg) || msg;
    const copy = messages.findLastIndex(m => matchesMessage(m, saved));
    if (copy >= 0) messages[copy] = msg;
    else messages.splice(before, 0, msg);
    renderFullChatStream();
    return copy >= 0 ? copy : before;
  }

  async function runStreamIntoMessage({ sameChat, appendTurn, promptText, assistantIdx, appendSwipe, msg, previous, ac,
    chatOverride, ephemeralServer, userMsgForFallback, prompts, detached, type, options }) {
    const conn = resolveConnectionConfig();
    const prefix = type === 'continue' ? msg.mes : '';
    let accContent = prefix;
    let accReasoning = '';
    let accToolEvents = [];
    let accActions = [];
    let pendingRaf = 0;
    let streamError = null;

    const flushStreamingNode = () => {
      pendingRaf = 0;
      if (!sameChat()) return;
      const node = msgNodeMap.get(assistantIdx);
      if (!node) return;
      const bodyEl = node.querySelector('.vw-msg-body');
      if (!bodyEl) return;

      const shouldFollow = isNearBottom();
      msg.mes = accContent;
      msg.extra = {
        ...(msg.extra || {}),
        reasoning: accReasoning,
        tool_events: accToolEvents.length > 0 ? accToolEvents : undefined,
        actions: accActions.length > 0 ? accActions : undefined,
      };
      if (Array.isArray(msg.swipes) && Number.isInteger(msg.swipe_id)) {
        msg.swipes[msg.swipe_id] = accContent;
      }

      populateMessageBody(bodyEl, msg, true, assistantIdx);
      if (shouldFollow) {
        streamEl.scrollTop = streamEl.scrollHeight;
      }
    };

    const scheduleFlush = () => {
      if (!detached && !pendingRaf) {
        pendingRaf = requestAnimationFrame(flushStreamingNode);
      }
    };

    const payload = {
      character: store.activeCharacterAvatar,
      chat_file: store.activeChatFile,
      prompt: promptText,
      extension_prompts: prompts,
      chat_override: chatOverride,
      chat_override_includes_prompt: chatOverride && Boolean(userMsgForFallback),
      skip_world_info: Boolean(options.skipWIAN),
      max_tokens: options.responseLength,
      preset: getActivePresetName(),
      worlds: getGlobalActiveWorlds(),
      provider: conn.provider,
      model: conn.model,
      base_url: conn.baseUrl,
      sandbox: conn.sandbox,
      work_dir: conn.workDir || undefined,
      reasoning_effort: conn.reasoningEffort || undefined,
      stream: true,
      user_name: getUserName(),
      persona: getUserPersona(),
      ephemeral: ephemeralServer,
      ui_context: {
        active_view: store.view,
        active_character: store.activeCharacterAvatar || '',
        active_chat_file: store.activeChatFile || '',
        theme: document.documentElement.dataset.theme || 'light',
        language: document.documentElement.lang || 'en',
      },
    };

    try {
      const preview = await api.previewPrompt(payload, ac.signal);
      ac.signal.throwIfAborted();
      const entries = (Array.isArray(preview?.matched_worlds) ? preview.matched_worlds : []).map(({ entry, book_name, matched_key }) => ({
        ...entry, world: book_name, key: entry?.key || (matched_key ? [matched_key] : []),
        content: entry?.content || '', comment: entry?.comment || '', uid: entry?.uid,
      }));
      if (entries.length) await notifyST(E.WORLD_INFO_ACTIVATED, entries);
      const compiledChat = (preview?.messages || []).map(({ role, content, name }) =>
        ({ role, content, ...(name ? { name } : {}) }));
      const worldText = pos => entries.filter(e => Number(e.position ?? 0) === pos).map(e => e.content).join('\n');
      const promptEvent = {
        chat: compiledChat, dryRun: false, worldInfoBefore: worldText(0), worldInfoAfter: worldText(1),
      };
      await notifyST(E.CHAT_COMPLETION_PROMPT_READY, promptEvent);
      const generateData = {
        ...api.completionConnection(conn),
        messages: Array.isArray(promptEvent.chat) ? promptEvent.chat : compiledChat,
        type: type || 'normal', max_tokens: options.responseLength || preview?.max_tokens || undefined,
        voidwaifu_character: payload.character || '', voidwaifu_chat_file: payload.chat_file || '',
        voidwaifu_preset: payload.preset || '', voidwaifu_ui_context: payload.ui_context,
        voidwaifu_enable_actions: !detached && conn.sandbox !== 'read-only',
      };
      for (const key of ['temperature', 'top_p', 'frequency_penalty', 'presence_penalty']) {
        for (const settings of [store.activePresetData, store.settings?.oai_settings]) {
          const aliases = { temperature: 'temp_openai', frequency_penalty: 'freq_pen_openai', presence_penalty: 'pres_pen_openai' };
          const value = settings?.[key] ?? settings?.[key + '_openai'] ?? settings?.[aliases[key]];
          if (Number.isFinite(value)) {
            generateData[key] = value;
            break;
          }
        }
      }
      await notifyST(E.CHAT_COMPLETION_SETTINGS_READY, generateData, { customProviderId: '' });
      ac.signal.throwIfAborted();
      const registered = getRegisteredOpenAITools();
      const enabled = new Set(registered.map(t => t.function.name));
      if (registered.length) {
        const injected = generateData.tools ?? [];
        const names = new Set(injected.map(t => t.function?.name));
        generateData.tools = [...injected, ...registered.filter(t => !names.has(t.function.name))];
        generateData.tool_choice ??= 'auto';
      }
      for (let round = 0; ; round++) {
        ac.signal.throwIfAborted();
        const stream = { calls: new Map(), content: '' };
        const updateContent = text => {
          if (!text || prefix + text === accContent) return;
          accContent = prefix + text;
          notifyST(E.STREAM_TOKEN_RECEIVED, accContent);
        };
        await api.streamOpenAIChatCompletion(generateData, parsed => {
          if (ac.signal.aborted) return;
          const choice = parsed.choices?.[0];
          const delta = choice?.delta ?? choice?.message ?? {};
          const meta = parsed.voidwaifu || {};
          updateContent(decodeCarrierStreamDelta(stream, choice));
          accReasoning += delta.reasoning_content || delta.reasoning || '';
          if (parsed.model) msg.extra.model = parsed.model;
          if (parsed.usage) msg.extra.token_count = parsed.usage.completion_tokens;
          if (meta.duration_ms != null) msg.extra.duration_ms = meta.duration_ms;
          if (meta.routed_via) msg.extra.routed_via = meta.routed_via;
          if (typeof meta.final_content === 'string') accContent = prefix + (stream.content = meta.final_content);
          if (Array.isArray(meta.actions)) accActions = meta.actions;
          if (Array.isArray(meta.tool_events)) accToolEvents = meta.tool_events;
          if (meta.tool_event) accToolEvents.push(meta.tool_event);
          if (meta.action_started) accActions = upsertActionRecord(accActions, meta.action_started, false);
          if (meta.action_completed) accActions = upsertActionRecord(accActions, meta.action_completed, true);
          scheduleFlush();
        }, ac.signal);
        if (accContent === prefix) updateContent(extractCarrierToolText(stream.calls, true));
        const calls = functionCalls(stream).filter(call => enabled.has(call.function.name));
        if (!calls.length) break;
        accContent = prefix;
        if (round >= 4) throw new Error('Tool call limit reached');
        const messages = [...generateData.messages,
          { role: 'assistant', content: stream.content || null, tool_calls: calls }];
        for (const call of calls) {
          ac.signal.throwIfAborted();
          const { name, arguments: args } = call.function;
          const content = await invokeRegisteredToolCall(name, args);
          messages.push({ role: 'tool', tool_call_id: call.id, name, content });
        }
        generateData.messages = messages;
      }
    } catch (err) {
      if (err.name === 'AbortError') {
        showToast(t('Generation stopped'), 'info');
      } else {
        streamError = err.message || t('Generation failed');
      }
    } finally {
      if (pendingRaf) {
        cancelAnimationFrame(pendingRaf);
        pendingRaf = 0;
      }
    }

    if (streamError) showToast(streamError, 'error', 5200);
    if (detached) {
      if (type === 'impersonate' && !ac.signal.aborted && !streamError) {
        composerInput.value = accContent;
        autoSizeComposer();
      }
      return accContent;
    }
    function reconcile() {
      assistantIdx = restorePending(msg, previous ? assistantIdx : store.messages.length);
      if (userMsgForFallback) {
        restorePending(userMsgForFallback, assistantIdx);
        assistantIdx = store.messages.indexOf(msg);
      }
    }
    if (sameChat()) reconcile();
    async function discardReply() {
      if (!sameChat()) return;
      if (previous) Object.assign(msg, previous);
      else store.messages.splice(assistantIdx, 1);
      renderFullChatStream();
      if (userMsgForFallback) await appendTurn([userMsgForFallback]);
    }
    if ((ac.signal.aborted || streamError) && accContent === prefix) return discardReply();

    msg.mes = accContent;
    msg.extra = {
      ...(msg.extra || {}),
      reasoning: accReasoning,
      tool_events: accToolEvents.length > 0 ? accToolEvents : undefined,
      actions: accActions.length > 0 ? accActions : undefined,
    };
    const origin = sameChat() && [store.activeCharacterAvatar, store.activeChatFile, store.messages, store.chatHeader];
    if (origin && !ac.signal.aborted && !streamError) {
      await notifyST(E.MESSAGE_RECEIVED, assistantIdx);
      if (appendSwipe) await notifyST(E.MESSAGE_SWIPED, assistantIdx);
    }
    if (sameChat()) reconcile();
    if (!String(msg.mes || '').trim()) return discardReply();
    if (Array.isArray(msg.swipes) && Number.isInteger(msg.swipe_id)) {
      msg.swipes[msg.swipe_id] = msg.mes;
    }
    if (Array.isArray(msg.swipe_info) && Number.isInteger(msg.swipe_id)) {
      msg.swipe_info[msg.swipe_id] = {
        ...msg.swipe_info[msg.swipe_id],
        send_date: msg.swipe_info[msg.swipe_id]?.send_date ?? msg.send_date,
        extra: { ...(msg.extra || {}) },
      };
    }

    if (!sameChat()) {
      if (origin && appendSwipe) await persistFullChat(...origin, [msg]);
      if (!ac.signal.aborted && !streamError && !ephemeralServer) {
        await appendTurn(userMsgForFallback ? [userMsgForFallback, msg] : [msg]);
      }
      return;
    }
    rerenderSingleMessage(assistantIdx, false);

    // Persist the decoded reply after extensions have finished processing it.
    if (appendSwipe || ephemeralServer) {
      await persistFullChat(...origin, [msg]);
    } else {
      await appendTurn(userMsgForFallback ? [userMsgForFallback, msg] : [msg]);
    }
    return msg.mes;
  }

  // ============================================================
  // Prompt Inspector Modal & Chat Search Modal
  // ============================================================
  async function openPromptInspector() {
    if (!store.activeCharacterAvatar) {
      showToast(t('Select a character first'), 'warn');
      return;
    }
    try {
      const prompt = composerInput.value.trim();
      const history = prompt ? [...store.messages, { name: getUserName(), is_user: true, mes: prompt, extra: {} }] : store.messages;
      const intercept = await interceptHistory(history, 'normal');
      if (intercept.aborted) return;
      const res = await api.previewPrompt({
        chat_override: intercept.chatOverride,
        chat_override_includes_prompt: intercept.chatOverride && Boolean(prompt),
        extension_prompts: await serializeExtensionPrompts('normal'),
        character: store.activeCharacterAvatar,
        chat_file: store.activeChatFile,
        prompt,
        preset: getActivePresetName(),
        worlds: getGlobalActiveWorlds(),
        user_name: getUserName(),
        persona: getUserPersona(),
      });

      const body = el('div', { className: 'vw-field' });
      const stats = el(
        'div',
        { className: 'vw-row-wrap' },
        el('span', { className: 'vw-pill vw-pill-cyan', textContent: t('Est. Tokens: ${count}', { count: res?.estimated_tokens ?? 0 }) }),
        el('span', { className: 'vw-pill vw-pill-violet', textContent: t('Context: ${count}', { count: res?.max_context ?? 0 }) }),
        el('span', { className: 'vw-pill vw-pill-magenta', textContent: t('History Included: ${count}', { count: res?.history_included ?? 0 }) }),
        el('span', { className: 'vw-pill vw-pill-warn', textContent: t('Dropped: ${count}', { count: res?.dropped_history ?? 0 }) }),
      );
      body.appendChild(stats);

      const matchedWorlds = Array.isArray(res?.matched_worlds) ? res.matched_worlds : [];
      if (matchedWorlds.length > 0) {
        const wiWrap = el('div', { className: 'vw-row-wrap' });
        for (const hit of matchedWorlds) {
          wiWrap.appendChild(
            el('span', {
              className: 'vw-pill vw-pill-green',
              textContent: t('WI: ${name}', { name: hit.comment || hit.matched_key || `#${hit.uid}` }),
            }),
          );
        }
        body.appendChild(wiWrap);
      }

      const compiled = Array.isArray(res?.messages) ? res.messages : [];
      for (let i = 0; i < compiled.length; i += 1) {
        const m = compiled[i];
        body.appendChild(
          el(
            'div',
            { className: 'vw-inspector-msg' },
            el(
              'div',
              { className: 'vw-row' },
              el('span', { className: 'vw-pill vw-pill-violet', textContent: String(m.role || 'system').toUpperCase() }),
              m.name ? el('span', { className: 'vw-field-hint', textContent: m.name }) : null,
              el('span', {
                className: 'vw-field-hint',
                textContent: t('#${index} (${chars} chars)', { index: i + 1, chars: String(m.content || '').length }),
              }),
            ),
            el('pre', { className: 'vw-inspector-pre', textContent: String(m.content || '') }),
          ),
        );
      }

      const closeBtn = el('button', { type: 'button', className: 'vw-btn vw-btn-primary', textContent: t('Close') });
      const modal = openModal({
        title: t('Prompt Inspector'),
        body,
        footer: [closeBtn],
        large: true,
      });
      closeBtn.addEventListener('click', modal.close);
    } catch (err) {
      showToast(err.message || t('Prompt preview failed'), 'error');
    }
  }

  function openChatSearchModal() {
    const queryInput = el('input', {
      type: 'search',
      className: 'vw-input',
      placeholder: t('Search across saved .jsonl chats...'),
    });
    const scopeCheck = el('input', { type: 'checkbox', checked: Boolean(store.activeCharacterAvatar) });
    const resultsBox = el('div', { className: 'vw-field' });

    const runSearch = async () => {
      const q = queryInput.value.trim();
      if (!q) return;
      resultsBox.replaceChildren(el('div', { className: 'vw-field-hint', textContent: t('Searching...') }));
      try {
        const res = await api.searchChats(q, scopeCheck.checked ? store.activeCharacterAvatar || '' : '');
        const hits = unwrapArray(res, 'results', 'matches', 'hits');
        if (hits.length === 0) {
          resultsBox.replaceChildren(el('div', { className: 'vw-field-hint', textContent: t('No matching messages found.') }));
          return;
        }
        const frag = document.createDocumentFragment();
        for (const hit of hits.slice(0, 60)) {
          const hitEl = el(
            'div',
            {
              className: 'vw-search-hit',
              onClick: async () => {
                modal.close();
                const targetChar = hit.character || store.activeCharacterAvatar;
                const targetFile = hit.file_name || hit.file;
                if (targetChar && targetChar !== store.activeCharacterAvatar) {
                  await selectCharacter(targetChar);
                }
                if (targetChar && targetFile) {
                  await loadChat(targetChar, targetFile);
                }
              },
            },
            el(
              'div',
              { className: 'vw-row-wrap' },
              el('span', { className: 'vw-pill vw-pill-cyan', textContent: hit.character || store.activeCharacterAvatar || '' }),
              el('span', { className: 'vw-field-hint', textContent: hit.file_name || hit.file || '' }),
              hit.sender ? el('span', { className: 'vw-pill', textContent: hit.sender }) : null,
              (hit.message_index !== undefined || hit.line !== undefined)
                ? el('span', { className: 'vw-field-hint', textContent: t('msg #${num}', { num: (hit.message_index ?? hit.line) + 1 }) })
                : null,
            ),
            el('div', { textContent: String(hit.snippet || hit.text || hit.mes || '').slice(0, 220) }),
          );
          frag.appendChild(hitEl);
        }
        resultsBox.replaceChildren(frag);
      } catch (err) {
        resultsBox.replaceChildren(el('div', { className: 'vw-field-hint', textContent: err.message || t('Search failed') }));
      }
    };

    const form = el(
      'form',
      { className: 'vw-field' },
      el(
        'div',
        { className: 'vw-row' },
        queryInput,
        el('button', { type: 'submit', className: 'vw-btn vw-btn-primary', textContent: t('Search') }),
      ),
      el('label', { className: 'vw-toggle' }, scopeCheck, t('Limit to active character')),
      resultsBox,
    );
    form.addEventListener('submit', (ev) => {
      ev.preventDefault();
      runSearch();
    });

    const closeBtn = el('button', { type: 'button', className: 'vw-btn', textContent: t('Close') });
    const modal = openModal({
      title: t('Full-Text Chat Search'),
      body: form,
      footer: [closeBtn],
      large: true,
    });
    closeBtn.addEventListener('click', modal.close);
    requestAnimationFrame(() => queryInput.focus());
  }

  // ============================================================
  // Reactive Subscriptions
  // ============================================================
  function swipe(delta, index = store.messages.findLastIndex(msg => !msg.is_user && !msg.is_system)) {
    if (store.messages[index] && !store.messages[index].is_user) return handleSwipe(Number(index), delta);
  }

  const unsubs = [
    registerChatHooks({
      sendMessage: text => appendUserMessage(text), generate, stopGeneration, renderMessages: renderFullChatStream,
      updateMessage(index, message) {
        if (pendingTurn.has(store.messages[index])) return;
        if (message) store.messages[index] = message;
        rerenderSingleMessage(Number(index));
        return notifyST(E.MESSAGE_EDITED, Number(index));
      },
      deleteMessage: index => handleDeleteMessage(Number(index), false),
      clearChat: () => handleCreateChat(true),
      openChat: file => loadChat(store.activeCharacterAvatar, file),
      reloadChat: () => loadChat(store.activeCharacterAvatar, store.activeChatFile),
      selectCharacter, swipeLeft: index => swipe(-1, index), swipeRight: index => swipe(1, index),
    }),
    onState('st-ready', () => {
      if (store.activeChatFile && !store.streaming) {
        renderFullChatStream();
        announceChat();
      }
    }),
    onState('streaming', () => {
      updateStageHeader();
      if (!store.streaming && !ownsStream) renderFullChatStream();
    }),
    onState('drawer', () => {
      sidebar.classList.toggle('is-open', store.mobileDrawerOpen);
      backdrop.classList.toggle('is-open', store.mobileDrawerOpen);
    }),
    onState('characters', () => {
      renderCharacterList();
      if (!store.activeCharacterAvatar && store.characters.length > 0) {
        const saved = store.settings?.active_character;
        const pick = store.characters.find((c) => c.avatar === saved) || store.characters[0];
        selectCharacter(pick.avatar);
      }
    }),
    onState('settings', updateStageHeader),
    onState('presets', updateStageHeader),
    onState('worlds', updateStageHeader),
  ];

  if (store.activeChatFile && runtimeReady) queueMicrotask(announceChat);

  // Initial sync if characters already loaded
  renderCharacterList();
  renderChatList();
  updateStageHeader();
  if (store.activeCharacterAvatar && store.messages.length > 0) {
    renderFullChatStream();
  } else if (!store.activeCharacterAvatar && store.characters.length > 0) {
    const saved = store.settings?.active_character;
    const pick = store.characters.find((c) => c.avatar === saved) || store.characters[0];
    selectCharacter(pick.avatar);
  } else {
    renderFullChatStream();
  }

  return {
    root,
    focusCharacterFilter: () => {
      store.mobileDrawerOpen = true;
      emitState('drawer');
      charFilterInput.focus();
      charFilterInput.select();
    },
    refresh: () => {
      renderCharacterList();
      renderChatList();
      updateStageHeader();
    },
    destroy: () => {
      document.removeEventListener('pointerdown', dismiss);
      document.removeEventListener('keydown', dismiss);
      parkExtensionsMenu();
      cancelPendingHydration();
      for (const fn of unsubs) fn();
    },
  };
}
