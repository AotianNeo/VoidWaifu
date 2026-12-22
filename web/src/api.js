/**
 * VoidWaifu API Client (/api/v1/*).
 * Sends X-VoidWaifu-Client: 1 on all requests (CSRF guard).
 * Uses only GET and POST methods (matching SecurityHeaders HTTP allow-list).
 * Never stores secrets in browser storage.
 */

const CLIENT_HEADER = { 'X-VoidWaifu-Client': '1' };

export class ApiError extends Error {
  /**
   * @param {string} message
   * @param {number} status
   * @param {any} [payload]
   */
  constructor(message, status, payload = null) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.payload = payload;
  }
}

/**
 * Core JSON request wrapper.
 * @param {string} path
 * @param {{ method?: 'GET'|'POST', body?: any, signal?: AbortSignal, headers?: Record<string, string> }} [opts]
 * @returns {Promise<any>}
 */
async function request(path, opts = {}) {
  const method = opts.method || 'GET';
  const headers = {
    ...CLIENT_HEADER,
    Accept: 'application/json',
    ...(opts.headers || {}),
  };

  /** @type {RequestInit} */
  const init = {
    method,
    headers,
    credentials: 'same-origin',
    signal: opts.signal,
  };

  if (opts.body !== undefined) {
    if (opts.body instanceof FormData) {
      init.body = opts.body;
    } else {
      headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(opts.body);
    }
  }

  const res = await fetch(path, init);
  const contentType = res.headers.get('Content-Type') || '';
  let data = null;

  if (contentType.includes('application/json')) {
    try {
      data = await res.json();
    } catch {
      data = null;
    }
  } else {
    const text = await res.text();
    data = text ? { message: text } : null;
  }

  if (!res.ok) {
    const msg = (data && (data.error || data.message)) || `Request failed (${res.status})`;
    throw new ApiError(String(msg), res.status, data);
  }
  return data;
}

// ============================================================
// System & Settings
// ============================================================

export function getHealth() {
  return request('/api/v1/health');
}

export function getVersion() {
  return request('/api/v1/version');
}

export function getSettings() {
  return request('/api/v1/settings');
}

export function saveSTSettings(snapshot) {
  return request('/api/settings/save', { method: 'POST', body: snapshot });
}

export function patchSettings(patch) {
  return request('/api/v1/settings', { method: 'POST', body: patch });
}

// ============================================================
// Secrets Vault (Masked — never stored in browser storage)
// ============================================================

export function getSecrets() {
  return request('/api/v1/secrets');
}

export function setSecret(key, value, label = '') {
  return request('/api/v1/secrets/set', {
    method: 'POST',
    body: { key, value, label },
  });
}

export function deleteSecret(key) {
  return request('/api/v1/secrets/delete', {
    method: 'POST',
    body: { key },
  });
}

// ============================================================
// Characters (V2 / V3 PNG & JSON Cards)
// ============================================================

export function listCharacters() {
  return request('/api/v1/characters');
}

export function getCharacter(avatar) {
  return request(`/api/v1/characters/${encodeURIComponent(avatar)}`);
}

export function getCharacterThumbUrl(avatar) {
  return `/api/v1/characters/${encodeURIComponent(avatar)}/thumb`;
}

export function getCharacterAvatarUrl(avatar) {
  return `/api/v1/characters/${encodeURIComponent(avatar)}/avatar`;
}

export function getCharacterExportUrl(avatar) {
  return `/api/v1/characters/${encodeURIComponent(avatar)}/export`;
}

export function saveCharacter(card) {
  return request('/api/v1/characters/save', {
    method: 'POST',
    body: card,
  });
}

export function importCharacter(file) {
  const form = new FormData();
  form.append('file', file);
  return request('/api/v1/characters/import', {
    method: 'POST',
    body: form,
  });
}

export function deleteCharacter(avatar, deleteChats = false) {
  return request('/api/v1/characters/delete', {
    method: 'POST',
    body: { avatar, delete_chats: Boolean(deleteChats) },
  });
}

// ============================================================
// Chats (SillyTavern .jsonl Compatible + O(1) Append)
// ============================================================

export function listChats(character) {
  return request(`/api/v1/chats?character=${encodeURIComponent(character)}`);
}

export function getChat(character, file) {
  const params = new URLSearchParams({ character, file });
  return request(`/api/v1/chats/get?${params.toString()}`);
}

export function createChat(character, userName) {
  return request('/api/v1/chats/create', {
    method: 'POST',
    body: { character, user_name: userName },
  });
}

export function saveChatMetadata(character, file_name, chat_metadata) {
  return request('/api/v1/chats/metadata', {
    method: 'POST', body: { character, file_name, chat_metadata },
  });
}

export function saveChat(character, fileName, header, messages) {
  return request('/api/v1/chats/save', {
    method: 'POST',
    body: {
      character,
      file_name: fileName,
      header: header || {},
      messages: messages || [],
    },
  });
}

export function appendChat(character, fileName, expectedSize, expectedTailHash, messages) {
  return request('/api/v1/chats/append', {
    method: 'POST',
    body: {
      character,
      file_name: fileName,
      expected_size: expectedSize,
      expected_tail_hash: expectedTailHash,
      messages,
    },
  });
}

export function deleteChat(character, fileName) {
  return request('/api/v1/chats/delete', {
    method: 'POST',
    body: { character, file_name: fileName },
  });
}

export function renameChat(character, oldName, newName) {
  return request('/api/v1/chats/rename', {
    method: 'POST',
    body: { character, old_name: oldName, new_name: newName },
  });
}

export function searchChats(q, character = '') {
  const params = new URLSearchParams({ q });
  if (character) params.set('character', character);
  return request(`/api/v1/chats/search?${params.toString()}`);
}

// ============================================================
// World Info Lorebooks & Live Scanner
// ============================================================

export function listWorlds() {
  return request('/api/v1/worlds');
}

export function getWorld(name) {
  return request(`/api/v1/worlds/${encodeURIComponent(name)}`);
}

export function saveWorld(name, book) {
  return request('/api/v1/worlds/save', {
    method: 'POST',
    body: { name, book },
  });
}

export function deleteWorld(name) {
  return request('/api/v1/worlds/delete', {
    method: 'POST',
    body: { name },
  });
}

export function scanWorld(payload) {
  return request('/api/v1/worldinfo/scan', {
    method: 'POST',
    body: payload,
  });
}

// ============================================================
// OpenAI Presets
// ============================================================

export function listPresets() {
  return request('/api/v1/presets');
}

export function getPreset(name) {
  return request(`/api/v1/presets/${encodeURIComponent(name)}`);
}

export function savePreset(name, preset) {
  return request('/api/v1/presets/save', {
    method: 'POST',
    body: { name, preset },
  });
}

export function deletePreset(name) {
  return request('/api/v1/presets/delete', {
    method: 'POST',
    body: { name },
  });
}

// ============================================================
// Models, Prompt Preview & Streaming Generation (SSE)
// ============================================================

export function listModels(payload) {
  return request('/api/v1/models', {
    method: 'POST',
    body: payload || {},
  });
}

export function previewPrompt(payload, signal) {
  return request('/api/v1/prompt/preview', {
    signal,
    method: 'POST',
    body: payload || {},
  });
}

/**
 * Shared Server-Sent Events (SSE) stream reader over POST + ReadableStream + TextDecoder.
 *
 * @param {string} path
 * @param {Record<string, any>} payload
 * @param {(ev: Record<string, any>) => void} onEvent
 * @param {AbortSignal} [signal]
 * @param {string} [errPrefix]
 * @returns {Promise<void>}
 */
async function streamSSE(path, payload, onEvent, signal, errPrefix = 'Streaming request failed') {
  const res = await window.fetch(path, {
    method: 'POST',
    headers: {
      ...CLIENT_HEADER,
      'X-CSRF-Token': 'voidwaifu-compat',
      'Content-Type': 'application/json',
      Accept: 'text/event-stream',
    },
    credentials: 'same-origin',
    body: JSON.stringify(payload || {}),
    signal,
  });

  if (!res.ok) {
    let errMsg = `${errPrefix} (${res.status})`;
    try {
      const errData = await res.json();
      if (errData && (errData.error || errData.message)) {
        errMsg = String(errData.error?.message || errData.error || errData.message);
      }
    } catch {
      // ignore parse failure
    }
    throw new ApiError(errMsg, res.status);
  }

  if (res.headers.get('content-type')?.includes('application/json')) {
    onEvent(await res.json());
    return;
  }
  if (!res.body) {
    throw new ApiError('Empty streaming response body', 500);
  }

  const reader = res.body.getReader();
  const decoder = new TextDecoder('utf-8');
  let buffer = '';
  let currentEventName = '';
  let dataLines = [];

  const dispatchBlock = () => {
    if (dataLines.length === 0) {
      currentEventName = '';
      return;
    }
    const rawData = dataLines.join('\n').trim();
    const evName = currentEventName;
    currentEventName = '';
    dataLines = [];

    if (!rawData || rawData === '[DONE]') return;

    let parsed;
    try {
      parsed = JSON.parse(rawData);
    } catch {
      onEvent({ type: evName || 'message', data: { raw: rawData } });
      return;
    }
    if (parsed && typeof parsed === 'object') {
      if (!parsed.type && evName) parsed.type = evName;
      onEvent(parsed);
    }
  };

  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });

      let newlineIdx = buffer.indexOf('\n');
      while (newlineIdx !== -1) {
        const line = buffer.slice(0, newlineIdx).replace(/\r$/, '');
        buffer = buffer.slice(newlineIdx + 1);

        if (line === '') {
          dispatchBlock();
        } else if (line.startsWith('event:')) {
          currentEventName = line.slice(6).trim();
        } else if (line.startsWith('data:')) {
          dataLines.push(line.slice(5).trimStart());
        }
        newlineIdx = buffer.indexOf('\n');
      }
    }

    buffer += decoder.decode();
    if (buffer.trim()) {
      for (const line of buffer.split(/\r?\n/)) {
        if (line.startsWith('event:')) {
          currentEventName = line.slice(6).trim();
        } else if (line.startsWith('data:')) {
          dataLines.push(line.slice(5).trimStart());
        }
      }
    }
    dispatchBlock();
  } finally {
    try {
      reader.releaseLock();
    } catch {
      // reader already released
    }
  }
}

/**
 * Streams a turn from POST /api/v1/generate via Server-Sent Events (ReadableStream + TextDecoder).
 * Dispatches parsed JSON event objects (engine.started, context.loaded, turn.started, item.delta,
 * item.completed, session.saved, turn.completed, error) to onEvent.
 *
 * @param {Record<string, any>} payload
 * @param {(ev: { type?: string, turn_id?: string, timestamp?: string, data?: any }) => void} onEvent
 * @param {AbortSignal} [signal]
 * @returns {Promise<void>}
 */
export function generateStream(payload, onEvent, signal) {
  return streamSSE('/api/v1/generate', payload, onEvent, signal, 'Generation failed');
}

// ============================================================
// Local CLI Execution Engines (/api/v1/engines)
// ============================================================

export function getEngineStatus() {
  return request('/api/v1/engines');
}

// ============================================================
// Multi-Agent Rooms (/api/v1/rooms/*)
// ============================================================

export function listRooms() {
  return request('/api/v1/rooms');
}

export function getRoom(id) {
  return request(`/api/v1/rooms/${encodeURIComponent(id)}`);
}

export function saveRoom(room) {
  return request('/api/v1/rooms/save', {
    method: 'POST',
    body: room,
  });
}

export function deleteRoom(id, deleteChat = false) {
  return request('/api/v1/rooms/delete', {
    method: 'POST',
    body: { id, delete_chat: Boolean(deleteChat) },
  });
}

export function getRoomMessages(id) {
  return request(`/api/v1/rooms/${encodeURIComponent(id)}/messages`);
}

export function clearRoomMessages(id) {
  return request(`/api/v1/rooms/${encodeURIComponent(id)}/clear`, {
    method: 'POST',
    body: {},
  });
}

/**
 * Streams a multi-agent room orchestration run from POST /api/v1/rooms/{id}/run via SSE.
 * Emits room.started, agent.turn.started, agent.delta, agent.turn.completed,
 * room.saved, room.completed, and error events.
 *
 * @param {string} id
 * @param {Record<string, any>} payload
 * @param {(ev: Record<string, any>) => void} onEvent
 * @param {AbortSignal} [signal]
 * @returns {Promise<void>}
 */
export function runRoomStream(id, payload, onEvent, signal) {
  return streamSSE(
    `/api/v1/rooms/${encodeURIComponent(id)}/run`,
    payload,
    onEvent,
    signal,
    'Multi-agent room run failed',
  );
}

// ============================================================
// Google Cloud Zero-Knowledge Encrypted Sync (/api/v1/sync/*)
// ============================================================

export function getSyncStatus() {
  return request('/api/v1/sync/status');
}

export function configureSync(cfg) {
  return request('/api/v1/sync/configure', {
    method: 'POST',
    body: cfg,
  });
}

export function initSyncVault(passphrase) {
  return request('/api/v1/sync/init', {
    method: 'POST',
    body: { passphrase },
  });
}

export function unlockSyncVault(passphrase, recoveryKey) {
  return request('/api/v1/sync/unlock', {
    method: 'POST',
    body: { passphrase, recovery_key: recoveryKey },
  });
}

export function lockSyncVault() {
  return request('/api/v1/sync/lock', {
    method: 'POST',
    body: {},
  });
}

export function runSyncAction(action) {
  const allowed = new Set(['push', 'pull', 'sync']);
  const normalized = String(action || '').trim().toLowerCase();
  if (!allowed.has(normalized)) {
    return Promise.reject(new ApiError(`Unsupported sync action: ${action}`, 400));
  }
  return request(`/api/v1/sync/${normalized}`, {
    method: 'POST',
    body: {},
  });
}

export function rotateSyncEpoch(purgePrior = false) {
  return request('/api/v1/sync/rotate', {
    method: 'POST',
    body: { purge_prior: Boolean(purgePrior) },
  });
}

export function auditSyncSecurity() {
  return request('/api/v1/sync/audit');
}

// ============================================================
// Vendored PocketAgent Bridge (/api/v1/pocketagent/*)
// ============================================================

export function getPocketAgentStatus() {
  return request('/api/v1/pocketagent/status');
}

export function getPocketAgentConfig() {
  return request('/api/v1/pocketagent/config');
}

export function savePocketAgentConfig(content) {
  return request('/api/v1/pocketagent/config', {
    method: 'POST',
    body: { content },
  });
}

export function initPocketAgentConfig() {
  return request('/api/v1/pocketagent/init', {
    method: 'POST',
    body: {},
  });
}

export function startPocketAgent() {
  return request('/api/v1/pocketagent/start', {
    method: 'POST',
    body: {},
  });
}

export function stopPocketAgent() {
  return request('/api/v1/pocketagent/stop', {
    method: 'POST',
    body: {},
  });
}

export function getPocketAgentLogs(lines = 100) {
  const count = Math.max(1, Math.min(2000, Number(lines) || 100));
  return request(`/api/v1/pocketagent/logs?lines=${encodeURIComponent(String(count))}`);
}

// ============================================================
// AI Control Agent & Live Resource Event Bus (/api/v1/agent/*, /api/v1/events)
// ============================================================

export function getAgentSpec() {
  return request('/api/v1/agent/spec');
}

/**
 * Streams an AI Control Agent execution run from POST /api/v1/agent/run via SSE.
 * Emits agent.started, agent.step, agent.delta, agent.action.started,
 * agent.action.completed, agent.ui_refresh, agent.completed, and error events.
 *
 * @param {Record<string, any>} payload
 * @param {(ev: Record<string, any>) => void} onEvent
 * @param {AbortSignal} [signal]
 * @returns {Promise<void>}
 */
export function runAgentStream(payload, onEvent, signal) {
  return streamSSE('/api/v1/agent/run', payload, onEvent, signal, 'AI Agent run failed');
}

/**
 * Subscribes to the live backend SSE resource & UI action bus (GET /api/v1/events).
 * Handles both unnamed JSON `message` frames and named `resource.changed` / `ui.action` frames.
 *
 * @param {(ev: Record<string, any>) => void} onEvent
 * @returns {() => void} Cleanup function closing the EventSource.
 */
export function subscribeLiveEvents(onEvent) {
  if (typeof EventSource === 'undefined' || typeof onEvent !== 'function') {
    return () => {};
  }

  let closed = false;
  const es = new EventSource('/api/v1/events');

  const handleMessage = (fallbackType) => (msgEvent) => {
    if (closed || !msgEvent || typeof msgEvent.data !== 'string') return;
    const raw = msgEvent.data.trim();
    if (!raw || raw === 'ping' || raw === 'keepalive') return;
    try {
      const parsed = JSON.parse(raw);
      if (parsed && typeof parsed === 'object') {
        if (!parsed.type && fallbackType) {
          parsed.type = fallbackType;
        }
        onEvent(parsed);
      }
    } catch {
      // Ignore non-JSON heartbeat payloads
    }
  };

  es.onmessage = handleMessage('message');
  es.addEventListener('resource.changed', handleMessage('resource.changed'));
  es.addEventListener('ui.action', handleMessage('ui.action'));

  return () => {
    closed = true;
    try {
      es.close();
    } catch {
      // Ignore close errors
    }
  };
}

// ============================================================
// SillyTavern Auto-Scan & Safe Migration (/api/v1/migrate/*)
// ============================================================

export function scanMigration() {
  return request('/api/v1/migrate/scan');
}

export function importSillyTavern(payload) {
  return request('/api/v1/migrate/import', {
    method: 'POST',
    body: payload || {},
  });
}

export function dismissMigration() {
  return request('/api/v1/migrate/dismiss', {
    method: 'POST',
    body: {},
  });
}

// Browser extensions and server plugins

export function listExtensions() {
  return request('/api/v1/extensions');
}

export function installExtension({ url, global = false, branch = '' }) {
  return request('/api/v1/extensions/install', { method: 'POST', body: { url, global, branch } });
}

export function updateExtension({ extensionName, global = false }) {
  return request('/api/v1/extensions/update', { method: 'POST', body: { extensionName, global } });
}

export function getExtensionVersion({ extensionName, global = false }) {
  return request('/api/v1/extensions/version', { method: 'POST', body: { extensionName, global } });
}

export function listExtensionBranches({ extensionName, global = false }) {
  return request('/api/v1/extensions/branches', { method: 'POST', body: { extensionName, global } });
}

export function switchExtensionBranch({ extensionName, branch, global = false }) {
  return request('/api/v1/extensions/switch', { method: 'POST', body: { extensionName, branch, global } });
}

export function moveExtension({ extensionName, source, destination }) {
  return request('/api/v1/extensions/move', { method: 'POST', body: { extensionName, source, destination } });
}

export function deleteExtension({ extensionName, global = false }) {
  return request('/api/v1/extensions/delete', { method: 'POST', body: { extensionName, global } });
}

export function getServerPluginsStatus() {
  return request('/api/v1/server-plugins/status');
}

export function toggleServerPlugins(enabled) {
  return request('/api/v1/server-plugins/toggle', { method: 'POST', body: { enabled: Boolean(enabled) } });
}

export function reloadServerPlugins() {
  return request('/api/v1/server-plugins/reload', { method: 'POST', body: {} });
}


export function completionConnection(conn) {
  const sources = {
    anthropic: 'claude', google: 'makersuite', custom: 'custom', openai: 'openai',
    openrouter: 'openrouter', deepseek: 'deepseek', codex: 'openai',
    'claude-cli': 'claude', 'agy-cli': 'makersuite', 'grok-cli': 'xai',
  };
  return {
    model: conn.model || '', stream: true,
    chat_completion_source: sources[conn.provider] || 'custom',
    custom_url: conn.baseUrl || '',
    voidwaifu_provider: conn.provider, voidwaifu_base_url: conn.baseUrl || '',
    voidwaifu_sandbox: conn.sandbox || '', voidwaifu_work_dir: conn.workDir || undefined,
    voidwaifu_reasoning_effort: conn.reasoningEffort || undefined,
  };
}

export function streamOpenAIChatCompletion(generateData, onChunk, signal) {
  return streamSSE('/api/backends/chat-completions/generate', generateData, parsed => {
    if (parsed.error) throw new ApiError(parsed.error.message || String(parsed.error), 502, parsed);
    onChunk(parsed);
  }, signal, 'Chat completion failed');
}
