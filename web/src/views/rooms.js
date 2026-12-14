/**
 * VoidWaifu Multi-Agent Arena (/api/v1/rooms/*).
 * Zero-truncation multi-agent chat stream with live SSE turn streaming, distinct agent color badges,
 * CLI driver pills (codex, claude, grok, agy, llm), collapsible reasoning blocks, @mention chips,
 * single-agent "Ask Next" triggers, and SillyTavern-compatible room/agent roster configuration.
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
  openModal,
  getUserName,
} from '../state.js';
import { renderMarkdown, renderReasoningDetails, extractInlineThink } from '../markdown.js';
import { buildToolEventsBlock, buildActionCardsBlock, upsertActionRecord } from '../tool_cards.js';
import { normalizeEngineStatus } from './presets.js';
import { t } from '../i18n.js';

const DEFAULT_AGENT_COLORS = [
  '#00F0FF',
  '#FF2A85',
  '#A855F7',
  '#22C55E',
  '#F59E0B',
  '#38BDF8',
  '#FB7185',
  '#34D399',
];

function getOrchestrationModes() {
  return [
    { value: 'round_robin', label: t('Round Robin'), shortLabel: t('Round Robin') },
    { value: 'natural', label: t('Natural (@mention + talkativeness)'), shortLabel: t('Natural') },
    { value: 'autonomous', label: t('Autonomous (Multi-round debate)'), shortLabel: t('Autonomous') },
    { value: 'manual', label: t('Manual (Ask Next / @mention only)'), shortLabel: t('Manual') },
  ];
}

function getShortModeLabel(mode) {
  const found = getOrchestrationModes().find((m) => m.value === mode);
  return found ? found.shortLabel : String(mode || '').replace('_', ' ');
}

function getAgentDrivers() {
  return [
    { value: 'codex', label: t('codex (Codex CLI)'), engine: 'codex' },
    { value: 'claude', label: t('claude (Claude Code CLI)'), engine: 'claude' },
    { value: 'grok', label: t('grok (Grok CLI)'), engine: 'grok' },
    { value: 'agy', label: t('agy (Antigravity CLI)'), engine: 'agy' },
    { value: 'llm', label: t('llm (Preset-routed CLI engine)'), engine: null },
  ];
}

function getLlmProviderChoices() {
  return [
    { value: '', label: t('(Default active provider)') },
    { value: 'openai', label: t('openai (via codex CLI)') },
    { value: 'anthropic', label: t('anthropic (via claude CLI)') },
    { value: 'grok-cli', label: t('grok-cli (via grok CLI)') },
    { value: 'agy-cli', label: t('agy-cli (via agy CLI)') },
    { value: 'openrouter', label: t('openrouter (via codex CLI)') },
    { value: 'deepseek', label: t('deepseek (via codex CLI)') },
    { value: 'ollama', label: t('ollama (via codex CLI)') },
    { value: 'custom', label: t('custom (via codex CLI)') },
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

function sanitizeColor(hex, fallback = '#00F0FF') {
  const s = String(hex || '').trim();
  return /^#[0-9a-fA-F]{6}$/.test(s) ? s.toUpperCase() : fallback;
}

function driverPillClass(driver) {
  switch (String(driver || '').toLowerCase()) {
    case 'codex':
      return 'vw-pill vw-pill-cyan';
    case 'claude':
      return 'vw-pill vw-pill-violet';
    case 'grok':
      return 'vw-pill vw-pill-magenta';
    case 'agy':
      return 'vw-pill vw-pill-green';
    default:
      return 'vw-pill';
  }
}

function formatTimestamp(raw) {
  if (!raw) return '';
  const parsed = Date.parse(raw);
  if (!Number.isNaN(parsed)) {
    return new Date(parsed).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }
  return String(raw).slice(0, 16);
}

function normalizeRoom(raw) {
  const src = raw && typeof raw === 'object' ? raw : {};
  const rawAgents = Array.isArray(src.voidwaifu_agents)
    ? src.voidwaifu_agents
    : (Array.isArray(src.agents) ? src.agents : []);
  const agents = rawAgents.map((a, idx) => ({
    id: String(a.id || `agent_${idx + 1}`),
    name: String(a.name || `Agent ${idx + 1}`),
    driver: String(a.driver || 'codex').toLowerCase(),
    character: String(a.character || ''),
    system_prompt: String(a.system_prompt || ''),
    provider: String(a.provider || ''),
    model: String(a.model || ''),
    base_url: String(a.base_url || ''),
    preset: String(a.preset || ''),
    worlds: Array.isArray(a.worlds) ? [...a.worlds] : [],
    color: sanitizeColor(a.color, DEFAULT_AGENT_COLORS[idx % DEFAULT_AGENT_COLORS.length]),
    talkativeness: typeof a.talkativeness === 'number' ? a.talkativeness : 0.5,
    enabled: a.enabled !== false,
  }));

  return {
    id: String(src.id || ''),
    name: String(src.name || 'New Multi-Agent Room'),
    description: String(src.description || ''),
    mode: String(src.mode || 'round_robin'),
    members: Array.isArray(src.members) ? [...src.members] : [],
    voidwaifu_agents: agents,
    worlds: Array.isArray(src.worlds) ? [...src.worlds] : [],
    chat_id: String(src.chat_id || ''),
    max_auto_rounds: Number(src.max_auto_rounds) || 4,
    allow_self_reply: Boolean(src.allow_self_reply),
    work_dir: String(src.work_dir || ''),
    sandbox: String(src.sandbox || ''),
    created_at: String(src.created_at || ''),
    updated_at: String(src.updated_at || ''),
  };
}

function createBlankRoom() {
  return normalizeRoom({
    id: '',
    name: 'Council Arena',
    description: 'Collaborative multi-agent discussion across heterogeneous CLI engines.',
    mode: 'round_robin',
    max_auto_rounds: 4,
    allow_self_reply: false,
    worlds: [],
    voidwaifu_agents: [
      {
        id: `agent_${Date.now()}_1`,
        name: 'Architect',
        driver: 'claude',
        color: DEFAULT_AGENT_COLORS[0],
        system_prompt: 'You are a sharp systems architect. Propose clear designs and challenge weak assumptions.',
        talkativeness: 0.7,
        enabled: true,
      },
      {
        id: `agent_${Date.now()}_2`,
        name: 'Builder',
        driver: 'codex',
        color: DEFAULT_AGENT_COLORS[1],
        system_prompt: 'You are a pragmatic engineer focused on fast implementation, edge cases, and verification.',
        talkativeness: 0.7,
        enabled: true,
      },
    ],
  });
}

function getInitials(name) {
  const parts = String(name || 'A').trim().split(/\s+/).filter(Boolean);
  if (parts.length === 0) return 'A';
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase();
  return (parts[0][0] + parts[1][0]).toUpperCase();
}

export function createRoomsView() {
  let rooms = Array.isArray(store.rooms) ? store.rooms.map(normalizeRoom) : [];
  let activeRoom = null;
  let draftRoom = null;
  let isNewRoom = false;
  let configOpen = false;
  let roomMessages = [];
  let runAbortController = null;
  let running = false;
  let runStatusText = '';
  let roundsOverride = 0; // 0 = use room default
  let modeOverride = '';  // '' = use room default

  const root = el('div', { className: 'vw-chat-layout vw-arena-layout' });
  const backdrop = el('div', {
    className: 'vw-sidebar-backdrop',
    onClick: () => {
      store.mobileDrawerOpen = false;
      emitState('drawer');
    },
  });

  // ============================================================
  // Left Sidebar: Rooms List
  // ============================================================
  const sidebar = el('aside', { className: 'vw-pane-left vw-sidebar vw-arena-sidebar', 'aria-label': t('Multi-agent rooms') });
  const roomListEl = el('div', { className: 'vw-scroll-list' });

  const newRoomBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-primary vw-btn-sm',
    textContent: `+ ${t('New Room')}`,
    onClick: () => startNewRoomDraft(),
  });

  const refreshRoomsBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-xs',
    textContent: '↻',
    title: t('Refresh rooms list'),
    onClick: () => reloadRooms(activeRoom?.id || null),
  });

  sidebar.appendChild(
    el(
      'div',
      { className: 'vw-section-title' },
      el('span', { textContent: t('Multi-Agent Rooms') }),
      el('div', { className: 'vw-row' }, refreshRoomsBtn, newRoomBtn),
    ),
  );
  sidebar.appendChild(
    el('div', {
      className: 'vw-field-hint',
      textContent: t('Mix SillyTavern Characters with codex, claude, grok, and agy CLI drivers.'),
    }),
  );
  sidebar.appendChild(roomListEl);

  // ============================================================
  // Center Stage: Live Multi-Agent Transcript & Composer
  // ============================================================
  const stage = el('section', { className: 'vw-chat-stage', 'aria-label': t('Multi-agent arena stage') });

  const headerTitle = el('span', { textContent: t('Multi-Agent Arena') });
  const headerMsgPill = el('span', { className: 'vw-pill vw-pill-cyan', textContent: t('${count} msgs', { count: 0 }) });
  const headerStatusPill = el('span', { className: 'vw-pill vw-pill-violet', hidden: true });
  const headerSubtitle = el('div', { className: 'vw-chat-header-file', textContent: t('Select or create a room to begin') });

  const runModeSelect = el('select', {
    className: 'vw-select vw-arena-mini-select',
    'aria-label': t('Orchestration mode override'),
    title: t('Mode for next run'),
  });
  runModeSelect.appendChild(el('option', { value: '', textContent: t('Room Mode') }));
  for (const m of getOrchestrationModes()) {
    runModeSelect.appendChild(el('option', { value: m.value, textContent: m.shortLabel }));
  }
  runModeSelect.addEventListener('change', () => {
    modeOverride = runModeSelect.value;
  });

  const roundsInput = el('input', {
    type: 'number',
    className: 'vw-input vw-mono vw-arena-rounds-input',
    min: '1',
    max: '20',
    placeholder: t('Auto'),
    title: t('Rounds count (1–20, blank = mode default)'),
    'aria-label': t('Rounds count'),
  });
  roundsInput.addEventListener('input', () => {
    const val = Number(roundsInput.value);
    roundsOverride = Number.isInteger(val) && val >= 1 && val <= 20 ? val : 0;
  });

  const configToggleBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-sm vw-btn-cyan',
    textContent: t('Configure Room'),
    onClick: () => {
      configOpen = !configOpen;
      updateConfigPaneVisibility();
    },
  });

  const clearBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-sm',
    textContent: t('Clear Chat'),
    onClick: () => handleClearRoomMessages(),
  });

  const headerStopBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-sm vw-btn-danger',
    textContent: `■ ${t('Stop')}`,
    hidden: true,
    onClick: () => stopRoomRun(),
  });

  let headerMetaOpen = false;
  const headerMetaToggleBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-xs vw-header-meta-toggle',
    textContent: '⚙',
    title: t('Configure Room'),
    'aria-label': t('Configure Room'),
    'aria-expanded': 'false',
    onClick: () => {
      headerMetaOpen = !headerMetaOpen;
      stageHeader.classList.toggle('is-meta-open', headerMetaOpen);
      headerMetaToggleBtn.classList.toggle('is-active', headerMetaOpen);
      headerMetaToggleBtn.setAttribute('aria-expanded', headerMetaOpen ? 'true' : 'false');
    },
  });

  const stageHeader = el(
    'div',
    { className: 'vw-chat-header' },
    el(
      'div',
      { className: 'vw-chat-header-titles' },
      el('div', { className: 'vw-chat-header-char' }, headerTitle, headerMsgPill, headerStatusPill),
      headerSubtitle,
    ),
    el('div', { className: 'vw-chat-header-quick' }, headerStopBtn, headerMetaToggleBtn),
    el(
      'div',
      { className: 'vw-chat-header-meta' },
      runModeSelect,
      el('label', { className: 'vw-arena-rounds-wrap' }, el('span', { className: 'vw-field-hint', textContent: t('Rounds') }), roundsInput),
      configToggleBtn,
      clearBtn,
    ),
  );

  // Ask Next / Participant Strip
  const askNextStrip = el('div', { className: 'vw-arena-roster-bar' });

  // Zero-Truncation Message Stream
  const streamEl = el('div', { id: 'room-stream', className: 'vw-room-stream', role: 'log', 'aria-live': 'off' });

  // Composer + @mention bar
  const mentionBar = el('div', { className: 'vw-arena-mention-bar' });
  const composerInput = el('textarea', {
    className: 'vw-composer-input',
    rows: 1,
    placeholder: t('Message the room or @mention a specific agent...'),
    'aria-label': t('Room message composer'),
  });

  const sendBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-primary',
    textContent: t('Run Room'),
    onClick: () => {
      if (running) {
        stopRoomRun();
      } else {
        handleRunRoom({ prompt: composerInput.value.trim() });
      }
    },
  });

  const autoStepBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-sm vw-btn-accent',
    textContent: `▶ ${t('Next Round')}`,
    title: t('Let agents continue the conversation without adding a user message'),
    onClick: () => handleRunRoom({ prompt: '' }),
  });

  const mobileNextRoundBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-xs vw-btn-accent vw-composer-mobile-action',
    textContent: '▶',
    title: t('Next Round'),
    'aria-label': t('Next Round'),
    onClick: () => handleRunRoom({ prompt: '' }),
  });

  const enterCheckbox = el('input', { type: 'checkbox', checked: store.enterToSend });
  enterCheckbox.addEventListener('change', () => {
    store.enterToSend = enterCheckbox.checked;
  });

  const composerWrap = el(
    'div',
    { className: 'vw-composer-wrap' },
    el(
      'div',
      { className: 'vw-composer-inner' },
      mentionBar,
      el('div', { className: 'vw-composer-box' }, composerInput, mobileNextRoundBtn, sendBtn),
      el(
        'div',
        { className: 'vw-composer-bar' },
        el(
          'div',
          { className: 'vw-row-wrap' },
          el('label', { className: 'vw-toggle' }, enterCheckbox, t('Enter runs (Shift+Enter newline)')),
          autoStepBtn,
        ),
        el('span', { className: 'vw-mono', textContent: t('Zero-truncation stream • Click any agent badge above to Ask Next') }),
      ),
    ),
  );

  stage.appendChild(stageHeader);
  stage.appendChild(askNextStrip);
  stage.appendChild(streamEl);
  stage.appendChild(composerWrap);

  // ============================================================
  // Right Pane: Room & Agent Roster Configurator
  // ============================================================
  const configPane = el('aside', { className: 'vw-pane-right vw-arena-config-pane', hidden: true });

  root.appendChild(backdrop);
  root.appendChild(sidebar);
  root.appendChild(stage);
  root.appendChild(configPane);

  // ============================================================
  // Composer Helpers
  // ============================================================
  function autoSizeComposer() {
    const compact = window.innerWidth <= 860;
    const minH = compact ? 32 : 40;
    const maxH = compact ? 100 : 180;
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
        if (!running) handleRunRoom({ prompt: composerInput.value.trim() });
      }
    } else if ((ev.metaKey || ev.ctrlKey) && !ev.isComposing) {
      ev.preventDefault();
      if (!running) handleRunRoom({ prompt: composerInput.value.trim() });
    }
  });

  function insertMention(agentName) {
    const token = `@${agentName} `;
    const start = composerInput.selectionStart ?? composerInput.value.length;
    const end = composerInput.selectionEnd ?? composerInput.value.length;
    const before = composerInput.value.slice(0, start);
    const after = composerInput.value.slice(end);
    const prefix = before && !/\s$/.test(before) ? ' ' : '';
    composerInput.value = `${before}${prefix}${token}${after}`;
    const cursorPos = before.length + prefix.length + token.length;
    composerInput.focus();
    composerInput.setSelectionRange(cursorPos, cursorPos);
    autoSizeComposer();
  }

  function isNearBottom() {
    return streamEl.scrollHeight - streamEl.scrollTop - streamEl.clientHeight < 140;
  }

  // ============================================================
  // Data Loading & CRUD
  // ============================================================
  async function reloadRooms(selectId = null) {
    try {
      const res = await api.listRooms();
      const raw = unwrapArray(res, 'rooms', 'items');
      rooms = raw.map(normalizeRoom);
      store.rooms = rooms;
      emitState('rooms');

      const targetId = selectId || store.activeRoomId || (rooms[0]?.id ?? null);
      if (targetId && rooms.some((r) => r.id === targetId)) {
        await selectRoom(targetId);
      } else {
        renderRoomList();
        if (!isNewRoom) {
          activeRoom = null;
          draftRoom = null;
          roomMessages = [];
          renderStageHeader();
          renderRosterAndMentionBars();
          renderTranscript();
          renderConfigPane();
        }
      }
    } catch (err) {
      showToast(err.message || t('Failed to load rooms'), 'error');
      renderRoomList();
    }
  }

  async function selectRoom(id) {
    if (!id) return;
    stopRoomRun();
    isNewRoom = false;
    store.activeRoomId = id;
    if (store.mobileDrawerOpen) {
      store.mobileDrawerOpen = false;
      emitState('drawer');
    }

    const preview = rooms.find((r) => r.id === id) || null;
    if (preview) {
      activeRoom = preview;
      draftRoom = structuredClone(preview);
      renderRoomList();
      renderStageHeader();
      renderRosterAndMentionBars();
      renderConfigPane();
    }

    try {
      const [fullRes, msgsRes] = await Promise.all([
        api.getRoom(id).catch(() => preview),
        api.getRoomMessages(id).catch(() => ({ messages: [] })),
      ]);
      if (store.activeRoomId !== id) return;
      const roomObj = fullRes?.room ? normalizeRoom(fullRes.room) : normalizeRoom(fullRes || preview);
      activeRoom = roomObj;
      draftRoom = structuredClone(roomObj);
      roomMessages = unwrapArray(msgsRes, 'messages', 'items');
      renderRoomList();
      renderStageHeader();
      renderRosterAndMentionBars();
      renderTranscript();
      renderConfigPane();
    } catch (err) {
      showToast(err.message || t('Failed to load room'), 'error');
    }
  }

  function startNewRoomDraft() {
    stopRoomRun();
    isNewRoom = true;
    activeRoom = null;
    draftRoom = createBlankRoom();
    roomMessages = [];
    configOpen = true;
    if (store.mobileDrawerOpen) {
      store.mobileDrawerOpen = false;
      emitState('drawer');
    }
    renderRoomList();
    renderStageHeader();
    renderRosterAndMentionBars();
    renderTranscript();
    updateConfigPaneVisibility();
    renderConfigPane();
  }

  async function handleSaveRoom() {
    if (!draftRoom) return;
    const cleanName = draftRoom.name.trim();
    if (!cleanName) {
      showToast(t('Room name is required'), 'warn');
      return;
    }

    const agents = draftRoom.voidwaifu_agents.map((a, idx) => ({
      id: (a.id || `agent_${idx + 1}`).trim(),
      name: (a.name || `Agent ${idx + 1}`).trim(),
      driver: String(a.driver || 'codex').toLowerCase(),
      character: String(a.character || '').trim(),
      system_prompt: String(a.system_prompt || ''),
      provider: String(a.provider || '').trim(),
      model: String(a.model || '').trim(),
      base_url: String(a.base_url || '').trim(),
      preset: String(a.preset || '').trim(),
      worlds: Array.isArray(a.worlds) ? a.worlds : [],
      color: sanitizeColor(a.color, DEFAULT_AGENT_COLORS[idx % DEFAULT_AGENT_COLORS.length]),
      talkativeness: Math.max(0, Math.min(1, Number(a.talkativeness) || 0.5)),
      enabled: Boolean(a.enabled),
    }));

    if (agents.length === 0) {
      showToast(t('Add at least one agent participant to the room'), 'warn');
      return;
    }

    const members = Array.from(new Set(agents.map((a) => a.character).filter(Boolean)));

    const payload = {
      id: isNewRoom ? '' : draftRoom.id,
      name: cleanName,
      description: draftRoom.description.trim(),
      mode: draftRoom.mode || 'round_robin',
      members,
      voidwaifu_agents: agents,
      worlds: Array.isArray(draftRoom.worlds) ? draftRoom.worlds : [],
      chat_id: isNewRoom ? '' : draftRoom.chat_id,
      max_auto_rounds: Math.max(1, Math.min(20, Number(draftRoom.max_auto_rounds) || 4)),
      allow_self_reply: Boolean(draftRoom.allow_self_reply),
      work_dir: String(draftRoom.work_dir || '').trim(),
      sandbox: String(draftRoom.sandbox || '').trim(),
    };

    try {
      const savedRes = await api.saveRoom(payload);
      const saved = savedRes?.room ? normalizeRoom(savedRes.room) : normalizeRoom(savedRes);
      isNewRoom = false;
      showToast(t('Saved room "${name}"', { name: saved.name }), 'success');
      await reloadRooms(saved.id);
    } catch (err) {
      showToast(err.message || t('Failed to save room'), 'error');
    }
  }

  function handleDeleteRoom(room) {
    if (!room || !room.id) return;
    const deleteChatChk = el('input', { type: 'checkbox', checked: false });
    const body = el(
      'div',
      { className: 'vw-field' },
      el('div', { textContent: t('Permanently delete multi-agent room "${name}"?', { name: room.name }) }),
      el('label', { className: 'vw-toggle' }, deleteChatChk, t('Also delete saved group chat transcript (.jsonl)')),
    );

    const cancelBtn = el('button', { type: 'button', className: 'vw-btn', textContent: t('Cancel') });
    const delBtn = el('button', { type: 'button', className: 'vw-btn vw-btn-danger', textContent: t('Delete Room') });
    const modal = openModal({
      title: t('Delete Multi-Agent Room'),
      body,
      footer: [cancelBtn, delBtn],
    });

    cancelBtn.addEventListener('click', modal.close);
    delBtn.addEventListener('click', async () => {
      delBtn.disabled = true;
      try {
        await api.deleteRoom(room.id, deleteChatChk.checked);
        modal.close();
        showToast(t('Deleted room "${name}"', { name: room.name }), 'info');
        if (store.activeRoomId === room.id) {
          store.activeRoomId = null;
          activeRoom = null;
          draftRoom = null;
          roomMessages = [];
        }
        await reloadRooms(null);
      } catch (err) {
        delBtn.disabled = false;
        showToast(err.message || t('Failed to delete room'), 'error');
      }
    });
  }

  async function handleClearRoomMessages() {
    if (!activeRoom || !activeRoom.id) return;
    if (running) {
      showToast(t('Stop the active run before clearing messages'), 'warn');
      return;
    }
    const ok = await showConfirm({
      title: t('Clear Room Transcript'),
      message: t('Clear all messages in "${name}"? Agents and room settings will remain intact.', { name: activeRoom.name }),
      confirmText: t('Clear Transcript'),
      danger: true,
    });
    if (!ok) return;
    try {
      await api.clearRoomMessages(activeRoom.id);
      roomMessages = [];
      renderStageHeader();
      renderTranscript();
      showToast(t('Room transcript cleared'), 'info');
    } catch (err) {
      showToast(err.message || t('Failed to clear room messages'), 'error');
    }
  }

  // ============================================================
  // Multi-Agent SSE Streaming Execution
  // ============================================================
  function stopRoomRun() {
    if (runAbortController) {
      runAbortController.abort();
      runAbortController = null;
    }
    if (running) {
      running = false;
      store.roomStreaming = false;
      runStatusText = '';
      emitState('streaming');
      renderStageHeader();
      renderRosterAndMentionBars();
    }
  }

  function findAgentMeta(agentId, agentName) {
    const list = activeRoom?.voidwaifu_agents || [];
    if (agentId) {
      const byId = list.find((a) => a.id === agentId);
      if (byId) return byId;
    }
    if (agentName) {
      const lower = String(agentName).toLowerCase();
      const byName = list.find((a) => a.name.toLowerCase() === lower);
      if (byName) return byName;
    }
    return null;
  }

  async function handleRunRoom({ prompt = '', targetAgentId = '', forceRounds = 0 } = {}) {
    if (!activeRoom || !activeRoom.id) {
      showToast(t('Save or select a room first'), 'warn');
      return;
    }
    if (running) return;

    const enabled = activeRoom.voidwaifu_agents.filter((a) => a.enabled);
    if (enabled.length === 0) {
      showToast(t('Enable at least one agent in this room'), 'warn');
      return;
    }

    const effectiveMode = modeOverride || activeRoom.mode || 'round_robin';
    if (!targetAgentId && effectiveMode === 'manual' && !prompt.includes('@')) {
      showToast(t('Manual mode: click an agent pill to Ask Next, or use @AgentName in your message'), 'warn');
      return;
    }

    const cleanPrompt = String(prompt || '').trim();
    if (cleanPrompt) {
      composerInput.value = '';
      autoSizeComposer();

      if (roomMessages.length === 0) {
        streamEl.replaceChildren();
      }
      const userMsg = {
        name: getUserName(),
        is_user: true,
        is_system: false,
        send_date: new Date().toISOString(),
        mes: cleanPrompt,
        extra: { room_id: activeRoom.id },
      };
      const userIdx = roomMessages.length;
      roomMessages.push(userMsg);
      streamEl.appendChild(buildRoomMessageNode(userMsg, userIdx, false));
      streamEl.scrollTop = streamEl.scrollHeight;
    }

    const ac = new AbortController();
    runAbortController = ac;
    running = true;
    store.roomStreaming = true;
    runStatusText = targetAgentId ? t('Starting targeted turn...') : t('Orchestrating...');
    emitState('streaming');
    renderStageHeader();
    renderRosterAndMentionBars();

    const payload = {
      prompt: cleanPrompt,
      user_name: getUserName(),
      mode: modeOverride || undefined,
      target_agent_id: targetAgentId || undefined,
      rounds: forceRounds > 0 ? forceRounds : (roundsOverride > 0 ? roundsOverride : undefined),
      work_dir: activeRoom.work_dir || store.settings?.work_dir || store.settings?.oai_settings?.work_dir || undefined,
      sandbox: activeRoom.sandbox || store.settings?.sandbox || store.settings?.oai_settings?.codex_sandbox || 'danger-full-access',
      ui_context: {
        active_view: store.view,
        active_room_id: activeRoom.id,
        theme: document.documentElement.dataset.theme || 'light',
        language: document.documentElement.lang || 'en',
      },
    };

    let activeTurn = null; // { idx, msg, node, bodyEl, accContent, accReasoning, accToolEvents, accActions, rafId }
    let streamErr = null;

    const flushActiveTurn = (isStreamingNow = true) => {
      if (!activeTurn) return;
      activeTurn.rafId = 0;
      const shouldFollow = isNearBottom();
      activeTurn.msg.mes = activeTurn.accContent;
      activeTurn.msg.extra = {
        ...(activeTurn.msg.extra || {}),
        reasoning: activeTurn.accReasoning,
        tool_events: activeTurn.accToolEvents.length > 0 ? activeTurn.accToolEvents : undefined,
        actions: activeTurn.accActions.length > 0 ? activeTurn.accActions : undefined,
      };
      populateRoomMessageBody(activeTurn.bodyEl, activeTurn.msg, isStreamingNow);
      if (shouldFollow) {
        streamEl.scrollTop = streamEl.scrollHeight;
      }
    };

    const scheduleActiveTurnFlush = () => {
      if (activeTurn && !activeTurn.rafId) {
        activeTurn.rafId = requestAnimationFrame(() => flushActiveTurn(true));
      }
    };

    const finalizeActiveTurn = (summary = null) => {
      if (!activeTurn) return;
      if (activeTurn.rafId) {
        cancelAnimationFrame(activeTurn.rafId);
        activeTurn.rafId = 0;
      }
      if (summary) {
        if (typeof summary.content === 'string' && summary.content.length > 0) {
          activeTurn.accContent = summary.content;
        }
        if (typeof summary.reasoning === 'string' && summary.reasoning.length >= activeTurn.accReasoning.length) {
          activeTurn.accReasoning = summary.reasoning;
        }
        if (Array.isArray(summary.tool_events) && summary.tool_events.length > 0) {
          activeTurn.accToolEvents = summary.tool_events;
        }
        if (Array.isArray(summary.actions) && summary.actions.length > 0) {
          activeTurn.accActions = summary.actions;
        }
        if (summary.model) activeTurn.msg.extra.model = summary.model;
        if (summary.duration_ms) activeTurn.msg.extra.duration_ms = summary.duration_ms;
        if (summary.usage?.completion_tokens) {
          activeTurn.msg.extra.token_count = summary.usage.completion_tokens;
        }
      }
      activeTurn.msg.mes = activeTurn.accContent;
      activeTurn.msg.extra = {
        ...(activeTurn.msg.extra || {}),
        reasoning: activeTurn.accReasoning,
        tool_events: activeTurn.accToolEvents.length > 0 ? activeTurn.accToolEvents : undefined,
        actions: activeTurn.accActions.length > 0 ? activeTurn.accActions : undefined,
      };

      const freshNode = buildRoomMessageNode(activeTurn.msg, activeTurn.idx, false);
      activeTurn.node.replaceWith(freshNode);
      activeTurn = null;
    };

    try {
      await api.runRoomStream(
        activeRoom.id,
        payload,
        (ev) => {
          const type = ev?.type || '';
          const data = ev?.data && typeof ev.data === 'object' ? ev.data : {};

          if (type === 'room.started') {
            const totalRounds = data.rounds || 1;
            const modeLabel = getShortModeLabel(data.mode || effectiveMode);
            runStatusText = t('Running · ${rounds} rounds (${mode})', { rounds: totalRounds, mode: modeLabel });
            renderStageHeader();
          } else if (type === 'agent.turn.started') {
            if (activeTurn) finalizeActiveTurn(null);
            if (roomMessages.length === 0) {
              streamEl.replaceChildren();
            }

            const agentMeta = findAgentMeta(ev.agent_id, ev.agent_name);
            const agentMsg = {
              name: ev.agent_name || agentMeta?.name || t('Agent'),
              is_user: false,
              is_system: false,
              send_date: ev.timestamp || new Date().toISOString(),
              mes: '',
              agent_id: ev.agent_id || agentMeta?.id || '',
              driver: ev.driver || agentMeta?.driver || 'codex',
              extra: {
                agent_id: ev.agent_id || agentMeta?.id || '',
                driver: ev.driver || agentMeta?.driver || 'codex',
                model: data.model || agentMeta?.model || '',
                color: sanitizeColor(data.color || agentMeta?.color, '#00F0FF'),
                character_avatar: data.character || agentMeta?.character || '',
                round: ev.round || 1,
                reasoning: '',
              },
            };

            const msgIdx = roomMessages.length;
            roomMessages.push(agentMsg);
            const node = buildRoomMessageNode(agentMsg, msgIdx, true);
            const bodyEl = node.querySelector('.vw-msg-body');
            streamEl.appendChild(node);
            streamEl.scrollTop = streamEl.scrollHeight;

            activeTurn = {
              idx: msgIdx,
              msg: agentMsg,
              node,
              bodyEl,
              accContent: '',
              accReasoning: '',
              accToolEvents: [],
              accActions: [],
              rafId: 0,
            };

            runStatusText = t('Round ${round} · ${name} (${driver})', {
              round: ev.round || 1,
              name: agentMsg.name,
              driver: agentMsg.driver,
            });
            renderStageHeader();
          } else if (type === 'agent.delta') {
            if (!activeTurn) return;
            if (typeof data.content === 'string') activeTurn.accContent += data.content;
            if (typeof data.reasoning === 'string') activeTurn.accReasoning += data.reasoning;
            if (data.tool_event) activeTurn.accToolEvents.push(data.tool_event);
            scheduleActiveTurnFlush();
          } else if (type === 'agent.action.started') {
            if (!activeTurn) return;
            activeTurn.accActions = upsertActionRecord(activeTurn.accActions, data, false);
            scheduleActiveTurnFlush();
          } else if (type === 'agent.action.completed') {
            if (!activeTurn) return;
            activeTurn.accActions = upsertActionRecord(activeTurn.accActions, data, true);
            scheduleActiveTurnFlush();
          } else if (type === 'agent.turn.completed') {
            finalizeActiveTurn(data);
            renderStageHeader();
          } else if (type === 'room.saved') {
            // Persisted atomically on server
          } else if (type === 'room.completed') {
            finalizeActiveTurn(null);
            const turnsCount = Array.isArray(data.turns) ? data.turns.length : 0;
            if (turnsCount > 0) {
              showToast(t('Completed ${count} agent turns', { count: turnsCount }), 'success');
            }
          } else if (type === 'error') {
            streamErr = data.error || data.message || ev.error || t('Multi-agent execution error');
          }
        },
        ac.signal,
      );
    } catch (err) {
      if (err.name === 'AbortError') {
        showToast(t('Room orchestration stopped'), 'info');
      } else {
        streamErr = err.message || t('Multi-agent run failed');
      }
    } finally {
      finalizeActiveTurn(null);
      runAbortController = null;
      running = false;
      store.roomStreaming = false;
      runStatusText = '';
      emitState('streaming');
      renderStageHeader();
      renderRosterAndMentionBars();
      if (streamErr) {
        showToast(streamErr, 'error', 5200);
      }
    }
  }

  // ============================================================
  // Rendering: Sidebar, Header, Ask-Next & Mentions, Stream
  // ============================================================
  function renderRoomList() {
    const frag = document.createDocumentFragment();
    if (rooms.length === 0) {
      frag.appendChild(
        el(
          'div',
          { className: 'vw-empty' },
          el('div', { className: 'vw-empty-title', textContent: t('No Arena Rooms Yet') }),
          el('div', { textContent: t('Click "+ New Room" to assemble a multi-agent squad.') }),
        ),
      );
      roomListEl.replaceChildren(frag);
      return;
    }

    for (const room of rooms) {
      const isSelected = !isNewRoom && activeRoom && room.id === activeRoom.id;
      const dots = el('div', { className: 'vw-arena-dots' });
      for (const ag of room.voidwaifu_agents.slice(0, 6)) {
        const dot = el('span', {
          className: 'vw-agent-color-dot',
          title: `${ag.name} (${ag.driver})`,
        });
        dot.style.setProperty('--agent-color', sanitizeColor(ag.color));
        dots.appendChild(dot);
      }

      const item = el(
        'div',
        {
          className: isSelected ? 'vw-wi-book-item is-active vw-arena-room-card' : 'vw-wi-book-item vw-arena-room-card',
          onClick: () => selectRoom(room.id),
        },
        el(
          'div',
          { className: 'vw-arena-room-info' },
          el('div', { className: 'vw-char-name', textContent: room.name }),
          el(
            'div',
            { className: 'vw-row-wrap' },
            el('span', { className: 'vw-pill', textContent: getShortModeLabel(room.mode) }),
            el('span', { className: 'vw-field-hint', textContent: t('${count} agents', { count: room.voidwaifu_agents.length }) }),
            dots,
          ),
        ),
        el('button', {
          type: 'button',
          className: 'vw-btn vw-btn-xs vw-btn-ghost',
          title: t('Delete room'),
          textContent: '×',
          onClick: (ev) => {
            ev.stopPropagation();
            handleDeleteRoom(room);
          },
        }),
      );
      frag.appendChild(item);
    }

    roomListEl.replaceChildren(frag);
  }

  function renderStageHeader() {
    if (isNewRoom && draftRoom) {
      headerTitle.textContent = t('Draft: ${name}', { name: draftRoom.name || t('New Room') });
      headerSubtitle.textContent = t('Configure participants on the right and click Save Room.');
      headerMsgPill.textContent = t('draft');
    } else if (activeRoom) {
      headerTitle.textContent = activeRoom.name;
      headerSubtitle.textContent = activeRoom.description || t('Mode: ${mode} · Chat ID: ${id}', {
        mode: getShortModeLabel(activeRoom.mode),
        id: activeRoom.chat_id || activeRoom.id,
      });
      headerMsgPill.textContent = t('${count} msgs', { count: roomMessages.length });
    } else {
      headerTitle.textContent = t('Multi-Agent Arena');
      headerSubtitle.textContent = t('Select or create a multi-agent room to begin.');
      headerMsgPill.textContent = t('${count} msgs', { count: 0 });
    }

    headerStatusPill.hidden = !running || !runStatusText;
    headerStatusPill.textContent = runStatusText;

    headerStopBtn.hidden = !running;
    clearBtn.disabled = running || !activeRoom;
    sendBtn.textContent = running ? `■ ${t('Stop')}` : t('Run Room');
    sendBtn.className = running ? 'vw-btn vw-btn-danger' : 'vw-btn vw-btn-primary';
    sendBtn.disabled = !activeRoom && !running;
    autoStepBtn.disabled = running || !activeRoom;
    configToggleBtn.textContent = configOpen ? t('Hide Config') : t('Configure Room');
  }

  function renderRosterAndMentionBars() {
    const rFrag = document.createDocumentFragment();
    const mFrag = document.createDocumentFragment();

    const room = activeRoom;
    if (!room || room.voidwaifu_agents.length === 0) {
      askNextStrip.hidden = true;
      mentionBar.hidden = true;
      askNextStrip.replaceChildren();
      mentionBar.replaceChildren();
      return;
    }

    askNextStrip.hidden = false;
    mentionBar.hidden = false;

    rFrag.appendChild(el('span', { className: 'vw-field-label', textContent: t('Ask Next:') }));
    mFrag.appendChild(el('span', { className: 'vw-field-hint', textContent: t('Insert @mention:') }));

    for (const ag of room.voidwaifu_agents) {
      const color = sanitizeColor(ag.color);
      const dot = el('span', { className: 'vw-agent-color-dot' });
      dot.style.setProperty('--agent-color', color);

      const askBtn = el(
        'button',
        {
          type: 'button',
          className: ag.enabled ? 'vw-arena-ask-pill' : 'vw-arena-ask-pill is-disabled',
          disabled: running || !ag.enabled,
          title: ag.enabled
            ? t('Trigger 1 immediate turn from ${name} (${driver})', { name: ag.name, driver: ag.driver })
            : t('${name} is disabled', { name: ag.name }),
          onClick: () => handleRunRoom({ prompt: composerInput.value.trim(), targetAgentId: ag.id, forceRounds: 1 }),
        },
        dot,
        el('span', { className: 'vw-arena-ask-name', textContent: ag.name }),
        el('span', { className: driverPillClass(ag.driver), textContent: ag.driver }),
      );
      askBtn.style.setProperty('--agent-color', color);
      rFrag.appendChild(askBtn);

      if (ag.enabled) {
        const mentionBtn = el('button', {
          type: 'button',
          className: 'vw-btn vw-btn-xs vw-mono',
          textContent: `@${ag.name}`,
          onClick: () => insertMention(ag.name),
        });
        mFrag.appendChild(mentionBtn);
      }
    }

    askNextStrip.replaceChildren(rFrag);
    mentionBar.replaceChildren(mFrag);
  }

  function populateRoomMessageBody(bodyEl, msg, isStreamingNow) {
    const frag = document.createDocumentFragment();
    let reasoningText = String(msg.extra?.reasoning || '');
    let displayText = String(msg.mes || '');

    const inline = extractInlineThink(displayText);
    if (inline.reasoning) {
      reasoningText = reasoningText ? `${reasoningText}\n${inline.reasoning}` : inline.reasoning;
      displayText = inline.body;
    }

    if (reasoningText) {
      frag.appendChild(
        renderReasoningDetails(reasoningText, {
          streaming: isStreamingNow && inline.thinkingOpen,
          open: false,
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

    if (displayText) {
      frag.appendChild(renderMarkdown(displayText));
    } else if (isStreamingNow && !toolBlock && !actionsBlock) {
      frag.appendChild(el('span', { className: 'vw-field-hint', textContent: t('Thinking...') }));
    }

    if (isStreamingNow) {
      frag.appendChild(el('span', { className: 'vw-stream-cursor' }));
    }

    bodyEl.replaceChildren(frag);
  }

  function buildRoomMessageNode(msg, index, isStreamingNow) {
    const isUser = Boolean(msg.is_user);
    const isSystem = Boolean(msg.is_system);
    const agentId = msg.agent_id || msg.extra?.agent_id || '';
    const agentMeta = !isUser && !isSystem ? findAgentMeta(agentId, msg.name) : null;
    const driver = msg.driver || msg.extra?.driver || agentMeta?.driver || '';
    const color = !isUser && !isSystem
      ? sanitizeColor(msg.extra?.color || agentMeta?.color, '#00F0FF')
      : '';
    const charAvatar = msg.extra?.character_avatar || agentMeta?.character || '';

    const classes = ['vw-msg'];
    if (isUser) classes.push('is-user');
    else if (isSystem) classes.push('is-system');
    else classes.push('vw-arena-agent-msg');
    if (isStreamingNow) classes.push('is-streaming');

    const node = el('article', { className: classes.join(' '), dataset: { index: String(index) } });
    if (color) {
      node.style.setProperty('--agent-color', color);
    }

    // Avatar / Monogram
    const avatarWrap = el('div', { className: 'vw-msg-avatar' });
    if (!isUser && !isSystem && charAvatar) {
      const img = el('img', {
        src: api.getCharacterThumbUrl(charAvatar),
        alt: msg.name || t('Agent'),
        loading: 'lazy',
      });
      img.addEventListener('error', () => {
        avatarWrap.replaceChildren(document.createTextNode(getInitials(msg.name)));
      });
      avatarWrap.appendChild(img);
    } else {
      avatarWrap.textContent = isUser ? getInitials(msg.name || getUserName()) : getInitials(msg.name || 'AG');
      if (color) {
        avatarWrap.classList.add('vw-arena-avatar-colored');
        avatarWrap.style.setProperty('--agent-color', color);
      }
    }

    // Header row: color dot, name, driver pill, model pill, round, timestamp
    const authorRow = el('div', { className: 'vw-msg-author-row vw-row-wrap' });
    if (color) {
      const dot = el('span', { className: 'vw-agent-color-dot' });
      dot.style.setProperty('--agent-color', color);
      authorRow.appendChild(dot);
    }
    authorRow.appendChild(el('span', { className: 'vw-msg-author', textContent: msg.name || (isUser ? getUserName() : t('Agent')) }));
    if (driver) {
      authorRow.appendChild(el('span', { className: driverPillClass(driver), textContent: driver }));
    }
    if (msg.extra?.model) {
      authorRow.appendChild(el('span', { className: 'vw-pill', textContent: String(msg.extra.model) }));
    }
    if (msg.extra?.round) {
      authorRow.appendChild(el('span', { className: 'vw-msg-idx', textContent: `R${msg.extra.round}` }));
    }
    authorRow.appendChild(el('span', { className: 'vw-msg-idx', textContent: `#${index + 1}` }));
    if (msg.send_date) {
      authorRow.appendChild(el('span', { className: 'vw-msg-time', textContent: formatTimestamp(msg.send_date) }));
    }

    const actions = el(
      'div',
      { className: 'vw-msg-actions' },
      el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs vw-btn-ghost',
        title: t('Copy message text'),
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
      !isUser && !isSystem && agentMeta
        ? el('button', {
            type: 'button',
            className: 'vw-btn vw-btn-xs vw-btn-ghost vw-mono',
            title: t('Mention @${name}', { name: agentMeta.name }),
            textContent: '@',
            onClick: () => insertMention(agentMeta.name),
          })
        : null,
    );

    const bodyEl = el('div', { className: 'vw-msg-body vw-md' });
    populateRoomMessageBody(bodyEl, msg, isStreamingNow);

    const metaParts = [];
    if (msg.extra?.token_count) metaParts.push(t('${count} tok', { count: msg.extra.token_count }));
    if (msg.extra?.duration_ms) metaParts.push(`${(Number(msg.extra.duration_ms) / 1000).toFixed(2)}s`);

    const mainCol = el(
      'div',
      { className: 'vw-msg-main' },
      el('div', { className: 'vw-msg-head' }, authorRow, actions),
      bodyEl,
      metaParts.length > 0
        ? el('div', { className: 'vw-msg-footer' }, el('span', { textContent: metaParts.join(' · ') }))
        : null,
    );

    node.appendChild(avatarWrap);
    node.appendChild(mainCol);
    return node;
  }

  function renderTranscript() {
    if (!activeRoom) {
      streamEl.replaceChildren(
        el(
          'div',
          { className: 'vw-empty' },
          el('div', { className: 'vw-empty-title', textContent: isNewRoom ? t('Drafting New Multi-Agent Room') : t('Multi-Agent Arena Ready') }),
          el('div', {
            textContent: isNewRoom
              ? t('Add agents mixing SillyTavern Characters and local CLI drivers (codex, claude, grok, agy) in the right panel, then click Save Room.')
              : t('Select an existing room on the left or create a new multi-agent arena to watch agents debate and collaborate live.'),
          }),
        ),
      );
      return;
    }

    if (roomMessages.length === 0) {
      streamEl.replaceChildren(
        el(
          'div',
          { className: 'vw-empty' },
          el('div', { className: 'vw-empty-title', textContent: t('${name} is quiet', { name: activeRoom.name }) }),
          el('div', { textContent: t('Send a prompt below, click ▶ Next Round, or click an agent pill above to trigger a single turn.') }),
        ),
      );
      return;
    }

    const frag = document.createDocumentFragment();
    for (let i = 0; i < roomMessages.length; i += 1) {
      frag.appendChild(buildRoomMessageNode(roomMessages[i], i, false));
    }
    streamEl.replaceChildren(frag);
    streamEl.scrollTop = streamEl.scrollHeight;
  }

  // ============================================================
  // Right Pane: Room & Participant Roster Configurator
  // ============================================================
  function updateConfigPaneVisibility() {
    configPane.hidden = !configOpen;
    renderStageHeader();
  }

  function renderConfigPane() {
    const closeCfgBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs vw-arena-config-close',
      textContent: '×',
      title: t('Close'),
      'aria-label': t('Close'),
      onClick: () => {
        configOpen = false;
        updateConfigPaneVisibility();
      },
    });

    if (!draftRoom) {
      configPane.replaceChildren(
        el(
          'div',
          { className: 'vw-section-title' },
          el('span', { textContent: t('Room Configuration') }),
          closeCfgBtn,
        ),
        el(
          'div',
          { className: 'vw-empty' },
          el('div', { className: 'vw-empty-title', textContent: t('Room Configuration') }),
          el('div', { textContent: t('Select a room or create a new one to configure its agents and orchestration rules.') }),
        ),
      );
      return;
    }

    const detected = store.engines?.detected || { codex: false, claude: false, grok: false, agy: false };
    const agentDrivers = getAgentDrivers();
    const llmChoices = getLlmProviderChoices();
    const frag = document.createDocumentFragment();

    const saveBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-primary',
      textContent: isNewRoom ? t('Create Room') : t('Save Room'),
      onClick: handleSaveRoom,
    });

    const delBtn = !isNewRoom && draftRoom.id
      ? el('button', {
          type: 'button',
          className: 'vw-btn vw-btn-sm vw-btn-danger',
          textContent: t('Delete'),
          onClick: () => handleDeleteRoom(draftRoom),
        })
      : null;

    frag.appendChild(
      el(
        'div',
        { className: 'vw-section-title' },
        el('span', { textContent: isNewRoom ? t('Create Room') : t('Room Settings') }),
        el('div', { className: 'vw-row' }, delBtn, saveBtn, closeCfgBtn),
      ),
    );

    const nameIn = el('input', {
      type: 'text',
      className: 'vw-input',
      value: draftRoom.name,
      placeholder: t('e.g. Red Team vs Blue Team'),
    });
    nameIn.addEventListener('input', () => {
      draftRoom.name = nameIn.value;
      if (isNewRoom) renderStageHeader();
    });

    const descIn = el('textarea', {
      className: 'vw-textarea',
      rows: 2,
      value: draftRoom.description,
      placeholder: t('Shared topic, briefing, or debate premise...'),
    });
    descIn.addEventListener('input', () => {
      draftRoom.description = descIn.value;
    });

    const modeSel = el('select', { className: 'vw-select' });
    for (const m of getOrchestrationModes()) {
      const opt = el('option', { value: m.value, textContent: m.label });
      if (m.value === draftRoom.mode) opt.selected = true;
      modeSel.appendChild(opt);
    }
    modeSel.addEventListener('change', () => {
      draftRoom.mode = modeSel.value;
    });

    const maxRoundsIn = el('input', {
      type: 'number',
      className: 'vw-input vw-mono',
      min: '1',
      max: '20',
      value: String(draftRoom.max_auto_rounds || 4),
    });
    maxRoundsIn.addEventListener('input', () => {
      const n = Number(maxRoundsIn.value);
      if (!Number.isNaN(n)) draftRoom.max_auto_rounds = Math.max(1, Math.min(20, Math.round(n)));
    });

    const allowSelfChk = el('input', { type: 'checkbox', checked: Boolean(draftRoom.allow_self_reply) });
    allowSelfChk.addEventListener('change', () => {
      draftRoom.allow_self_reply = allowSelfChk.checked;
    });

    const roomSandboxSel = el('select', { className: 'vw-select vw-mono' });
    const currentRoomSandbox = draftRoom.sandbox || '';
    for (const optDef of [
      { value: '', label: t('Default (Full Access)') },
      { value: 'danger-full-access', label: t('Full Access') },
      { value: 'workspace-write', label: t('Workspace Write') },
      { value: 'read-only', label: t('Read Only') },
    ]) {
      const opt = el('option', { value: optDef.value, textContent: optDef.label });
      if (optDef.value === currentRoomSandbox) opt.selected = true;
      roomSandboxSel.appendChild(opt);
    }
    roomSandboxSel.addEventListener('change', () => {
      draftRoom.sandbox = roomSandboxSel.value;
    });

    const roomWorkDirIn = el('input', {
      type: 'text',
      className: 'vw-input vw-mono',
      value: draftRoom.work_dir || '',
      placeholder: store.settings?.work_dir || store.health?.cwd || '/path/to/workspace',
    });
    roomWorkDirIn.addEventListener('input', () => {
      draftRoom.work_dir = roomWorkDirIn.value;
    });

    // Shared World Info Lorebooks checkboxes
    const worldsWrap = el('div', { className: 'vw-row-wrap' });
    if (store.worlds.length === 0) {
      worldsWrap.appendChild(el('span', { className: 'vw-field-hint', textContent: t('No World Info books available.') }));
    } else {
      for (const wName of store.worlds) {
        const wChk = el('input', { type: 'checkbox', checked: draftRoom.worlds.includes(wName) });
        wChk.addEventListener('change', () => {
          const set = new Set(draftRoom.worlds);
          if (wChk.checked) set.add(wName);
          else set.delete(wName);
          draftRoom.worlds = Array.from(set);
        });
        worldsWrap.appendChild(el('label', { className: 'vw-toggle' }, wChk, wName));
      }
    }

    frag.appendChild(
      el(
        'div',
        { className: 'vw-card vw-field' },
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Room Name') }), nameIn),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Topic / Scenario') }), descIn),
        el(
          'div',
          { className: 'vw-grid-2' },
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Mode') }), modeSel),
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Max Auto Rounds') }), maxRoundsIn),
        ),
        el('label', { className: 'vw-toggle' }, allowSelfChk, t('Allow consecutive self-replies')),
        el(
          'div',
          { className: 'vw-grid-2' },
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Local Command Permission') }), roomSandboxSel),
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Working Directory') }), roomWorkDirIn),
        ),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Shared World Info Books') }), worldsWrap),
      ),
    );

    // Agents Roster Builder
    const addAgentBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs vw-btn-cyan',
      textContent: `+ ${t('Add Agent')}`,
      onClick: () => {
        const idx = draftRoom.voidwaifu_agents.length;
        draftRoom.voidwaifu_agents.push({
          id: `agent_${Date.now()}_${idx + 1}`,
          name: `Agent ${idx + 1}`,
          driver: agentDrivers[idx % 4].value,
          character: '',
          system_prompt: '',
          provider: '',
          model: '',
          base_url: '',
          preset: '',
          worlds: [],
          color: DEFAULT_AGENT_COLORS[idx % DEFAULT_AGENT_COLORS.length],
          talkativeness: 0.6,
          enabled: true,
        });
        renderConfigPane();
      },
    });

    frag.appendChild(
      el(
        'div',
        { className: 'vw-section-title' },
        el('span', { textContent: t('Participants (${count})', { count: draftRoom.voidwaifu_agents.length }) }),
        addAgentBtn,
      ),
    );

    draftRoom.voidwaifu_agents.forEach((ag, idx) => {
      const card = el('div', { className: 'vw-card vw-field vw-arena-agent-editor' });
      card.style.setProperty('--agent-color', sanitizeColor(ag.color));

      const enabledChk = el('input', { type: 'checkbox', checked: ag.enabled !== false });
      enabledChk.addEventListener('change', () => {
        ag.enabled = enabledChk.checked;
      });

      const colorIn = el('input', {
        type: 'color',
        className: 'vw-color-input',
        value: sanitizeColor(ag.color),
        title: t('Agent accent color'),
        'aria-label': t('Agent accent color'),
      });
      colorIn.addEventListener('input', () => {
        ag.color = sanitizeColor(colorIn.value);
        card.style.setProperty('--agent-color', ag.color);
      });

      const agNameIn = el('input', {
        type: 'text',
        className: 'vw-input',
        value: ag.name,
        placeholder: t('Agent name'),
      });
      agNameIn.addEventListener('input', () => {
        ag.name = agNameIn.value;
      });

      const driverSel = el('select', { className: 'vw-select vw-mono' });
      for (const d of agentDrivers) {
        let suffix = '';
        if (d.engine && store.engines?.loaded) {
          suffix = detected[d.engine] ? ' ✓' : ` (${t('missing')})`;
        }
        const opt = el('option', { value: d.value, textContent: `${d.label}${suffix}` });
        if (d.value === ag.driver) opt.selected = true;
        driverSel.appendChild(opt);
      }

      const providerWrap = el('div', { className: 'vw-field', hidden: ag.driver !== 'llm' });
      const providerSel = el('select', { className: 'vw-select vw-mono' });
      for (const p of llmChoices) {
        const opt = el('option', { value: p.value, textContent: p.label });
        if (p.value === ag.provider) opt.selected = true;
        providerSel.appendChild(opt);
      }
      providerSel.addEventListener('change', () => {
        ag.provider = providerSel.value;
      });
      providerWrap.appendChild(el('label', { className: 'vw-field-label', textContent: t('LLM Route Provider') }));
      providerWrap.appendChild(providerSel);

      driverSel.addEventListener('change', () => {
        ag.driver = driverSel.value;
        providerWrap.hidden = ag.driver !== 'llm';
      });

      const charSel = el('select', { className: 'vw-select' });
      charSel.appendChild(el('option', { value: '', textContent: t('(None — Pure Agent Persona)') }));
      for (const ch of store.characters) {
        const opt = el('option', { value: ch.avatar, textContent: ch.name || ch.avatar });
        if (ch.avatar === ag.character) opt.selected = true;
        charSel.appendChild(opt);
      }
      charSel.addEventListener('change', () => {
        ag.character = charSel.value;
        if (ag.character) {
          const match = store.characters.find((c) => c.avatar === ag.character);
          if (match && match.name && (/^Agent\s+\d+$/i.test(ag.name) || !ag.name.trim())) {
            ag.name = match.name;
            agNameIn.value = match.name;
          }
        }
      });

      const modelIn = el('input', {
        type: 'text',
        className: 'vw-input vw-mono',
        value: ag.model,
        placeholder: t('Optional model override'),
      });
      modelIn.addEventListener('input', () => {
        ag.model = modelIn.value;
      });

      const presetSel = el('select', { className: 'vw-select' });
      presetSel.appendChild(el('option', { value: '', textContent: t('(Default Preset)') }));
      for (const pName of store.presets) {
        const opt = el('option', { value: pName, textContent: pName });
        if (pName === ag.preset) opt.selected = true;
        presetSel.appendChild(opt);
      }
      presetSel.addEventListener('change', () => {
        ag.preset = presetSel.value;
      });

      const talkIn = el('input', {
        type: 'number',
        className: 'vw-input vw-mono',
        step: '0.1',
        min: '0',
        max: '1',
        value: String(ag.talkativeness ?? 0.5),
      });
      talkIn.addEventListener('input', () => {
        const val = Number(talkIn.value);
        if (!Number.isNaN(val)) ag.talkativeness = Math.max(0, Math.min(1, val));
      });

      const sysPromptIn = el('textarea', {
        className: 'vw-textarea',
        rows: 3,
        value: ag.system_prompt,
        placeholder: t('Role instructions, persona voice, or debate stance...'),
      });
      sysPromptIn.addEventListener('input', () => {
        ag.system_prompt = sysPromptIn.value;
      });

      const moveUpBtn = el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs',
        textContent: '↑',
        disabled: idx === 0,
        onClick: () => {
          const tmp = draftRoom.voidwaifu_agents[idx - 1];
          draftRoom.voidwaifu_agents[idx - 1] = draftRoom.voidwaifu_agents[idx];
          draftRoom.voidwaifu_agents[idx] = tmp;
          renderConfigPane();
        },
      });
      const moveDownBtn = el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs',
        textContent: '↓',
        disabled: idx === draftRoom.voidwaifu_agents.length - 1,
        onClick: () => {
          const tmp = draftRoom.voidwaifu_agents[idx + 1];
          draftRoom.voidwaifu_agents[idx + 1] = draftRoom.voidwaifu_agents[idx];
          draftRoom.voidwaifu_agents[idx] = tmp;
          renderConfigPane();
        },
      });
      const removeBtn = el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-xs vw-btn-danger',
        textContent: '×',
        title: t('Remove participant'),
        onClick: () => {
          draftRoom.voidwaifu_agents.splice(idx, 1);
          renderConfigPane();
        },
      });

      card.appendChild(
        el(
          'div',
          { className: 'vw-row-wrap', style: { 'justify-content': 'space-between' } },
          el('div', { className: 'vw-row' }, enabledChk, colorIn, el('span', { className: 'vw-pill', textContent: `#${idx + 1}` })),
          el('div', { className: 'vw-row' }, moveUpBtn, moveDownBtn, removeBtn),
        ),
      );
      card.appendChild(
        el(
          'div',
          { className: 'vw-grid-2' },
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Display Name') }), agNameIn),
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('CLI Driver') }), driverSel),
        ),
      );
      card.appendChild(providerWrap);
      card.appendChild(
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('SillyTavern Character Card') }), charSel),
      );
      card.appendChild(
        el(
          'div',
          { className: 'vw-grid-2' },
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Model Override') }), modelIn),
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Talkativeness') }), talkIn),
        ),
      );
      card.appendChild(
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('OpenAI Preset') }), presetSel),
      );
      card.appendChild(
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('System Prompt / Role') }), sysPromptIn),
      );

      frag.appendChild(card);
    });

    configPane.replaceChildren(frag);
  }

  // ============================================================
  // Lifecycle & Subscriptions
  // ============================================================
  const unsubs = [
    onState('drawer', () => {
      sidebar.classList.toggle('is-open', store.mobileDrawerOpen);
      backdrop.classList.toggle('is-open', store.mobileDrawerOpen);
    }),
    onState('characters', () => {
      if (configOpen) renderConfigPane();
    }),
    onState('presets', () => {
      if (configOpen) renderConfigPane();
    }),
    onState('worlds', () => {
      if (configOpen) renderConfigPane();
    }),
    onState('engines', () => {
      if (configOpen) renderConfigPane();
    }),
  ];

  if (!store.engines?.loaded) {
    api.getEngineStatus()
      .then((res) => {
        store.engines = normalizeEngineStatus(res);
        emitState('engines');
      })
      .catch(() => {});
  }

  renderRoomList();
  renderStageHeader();
  renderRosterAndMentionBars();
  renderTranscript();
  reloadRooms(store.activeRoomId);

  return {
    root,
    refresh: () => reloadRooms(activeRoom?.id || null),
    destroy: () => {
      stopRoomRun();
      for (const fn of unsubs) fn();
    },
  };
}
