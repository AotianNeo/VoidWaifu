/**
 * Shared pure-DOM renderer for live CLI tool execution cards (shell commands,
 * file edits, MCP calls, web searches) and VoidWaifu API action cards inside
 * normal Character Chat and Multi-Agent Room message bubbles.
 * Pure DOM APIs only; zero raw HTML injection and zero browser storage.
 */

import { el } from './state.js';
import { t } from './i18n.js';

const MAX_JSON_PREVIEW_CHARS = 12000;

function formatJsonPreview(value) {
  if (value === undefined || value === null) return '';
  let text = '';
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (!trimmed) return '';
    try {
      text = JSON.stringify(JSON.parse(trimmed), null, 2);
    } catch {
      text = value;
    }
  } else {
    try {
      text = JSON.stringify(value, null, 2);
    } catch {
      text = String(value);
    }
  }
  if (text.length > MAX_JSON_PREVIEW_CHARS) {
    return `${text.slice(0, MAX_JSON_PREVIEW_CHARS)}\n...`;
  }
  return text;
}

/**
 * Parses a CLI tool event string or object into { kind, icon, summary }.
 * Example inputs:
 * - "command: go test ./..."
 * - "file_change: engine.go"
 * - "mcp: github.search"
 */
export function parseToolEvent(raw) {
  if (!raw) return null;
  if (typeof raw === 'object') {
    const kind = String(raw.kind || raw.type || 'tool').trim().toLowerCase();
    const summary = String(raw.summary || raw.command || raw.text || raw.name || '').trim();
    if (!summary) return null;
    return { kind, icon: toolIconForKind(kind), summary };
  }
  const text = String(raw).trim();
  if (!text) return null;
  const colonIdx = text.indexOf(':');
  if (colonIdx > 0 && colonIdx < 40) {
    const rawKind = text.slice(0, colonIdx).trim().toLowerCase();
    const summary = text.slice(colonIdx + 1).trim();
    if (summary) {
      let kind = rawKind.replace(/\s*\[[^\]]+\]\s*/g, '').trim();
      if (kind === 'command_execution') kind = 'command';
      return { kind: kind || 'tool', icon: toolIconForKind(kind || rawKind), summary };
    }
  }
  return { kind: 'tool', icon: '⌘', summary: text };
}

function toolIconForKind(kind) {
  const k = String(kind || '').toLowerCase();
  if (k.includes('cmd') || k.includes('command') || k.includes('shell') || k.includes('bash')) return '⌘';
  if (k.includes('file') || k.includes('edit') || k.includes('patch') || k.includes('write')) return '✎';
  if (k.includes('search') || k.includes('web')) return '⌕';
  if (k.includes('mcp') || k.includes('tool')) return '⚙';
  return '▸';
}

/**
 * Normalizes an incoming action event or saved ActionRecord from .jsonl extra metadata.
 */
export function normalizeActionRecord(raw, isCompleted = true) {
  const obj = raw && typeof raw === 'object' ? raw : {};
  const inner = obj.action && typeof obj.action === 'object' ? obj.action : obj;
  const uiAction = String(inner.ui_action || inner.uiAction || '').trim();
  const kind = inner.kind || (uiAction ? 'ui' : 'api');
  return {
    id: String(inner.id || `act_${Math.random().toString(36).slice(2, 9)}`),
    kind,
    description: String(inner.description || '').trim(),
    method: String(inner.method || (kind === 'ui' ? 'UI' : 'POST')).toUpperCase(),
    path: String(inner.path || '').trim(),
    uiAction,
    params: inner.params,
    requestBody: inner.request_body !== undefined ? inner.request_body : inner.body,
    statusCode: Number(inner.status_code || inner.statusCode || 0),
    response: inner.response,
    resources: Array.isArray(inner.resources) ? inner.resources : [],
    error: String(inner.error || '').trim(),
    durationMs: Number(inner.duration_ms || inner.durationMs || 0),
    status: !isCompleted
      ? 'running'
      : inner.error || Number(inner.status_code || inner.statusCode || 0) >= 400
        ? 'error'
        : 'ok',
  };
}

/**
 * Upserts a streaming action record inside an array by id.
 */
export function upsertActionRecord(list, raw, isCompleted) {
  const arr = Array.isArray(list) ? list : [];
  const rec = normalizeActionRecord(raw, isCompleted);
  const idx = arr.findIndex((item) => item && item.id === rec.id);
  if (idx !== -1) {
    arr[idx] = {
      ...arr[idx],
      ...rec,
      description: rec.description || arr[idx].description,
      requestBody: rec.requestBody !== undefined ? rec.requestBody : arr[idx].requestBody,
      params: rec.params !== undefined ? rec.params : arr[idx].params,
    };
  } else {
    arr.push(rec);
  }
  return arr;
}

/**
 * Builds a compact pure-DOM container of CLI local command / file edit / tool execution badges.
 * Returns null if no tool events exist.
 */
export function buildToolEventsBlock(toolEvents) {
  if (!Array.isArray(toolEvents) || toolEvents.length === 0) return null;
  const wrap = el('div', { className: 'vw-tool-list' });
  let count = 0;
  for (const raw of toolEvents) {
    const parsed = parseToolEvent(raw);
    if (!parsed) continue;
    wrap.appendChild(
      el(
        'div',
        { className: `vw-tool-card is-${parsed.kind.replace(/[^a-z0-9_-]/g, '') || 'tool'}` },
        el('span', { className: 'vw-tool-icon', 'aria-hidden': 'true', textContent: parsed.icon }),
        el('span', { className: 'vw-tool-kind vw-mono', textContent: parsed.kind }),
        el('span', { className: 'vw-tool-summary vw-mono', textContent: parsed.summary }),
      ),
    );
    count += 1;
  }
  return count > 0 ? wrap : null;
}

/**
 * Builds compact expandable VoidWaifu API / UI action cards inside a message bubble.
 * Returns null if no actions exist.
 */
export function buildActionCardsBlock(actions) {
  if (!Array.isArray(actions) || actions.length === 0) return null;
  const wrap = el('div', { className: 'vw-inline-actions-list' });

  for (const raw of actions) {
    const rec = raw && raw.status ? raw : normalizeActionRecord(raw, true);
    const card = el('div', { className: `vw-agent-action-card is-${rec.status}` });

    const badgeClass =
      rec.kind === 'ui'
        ? 'vw-agent-method-badge is-ui'
        : rec.method === 'GET'
          ? 'vw-agent-method-badge is-get'
          : 'vw-agent-method-badge is-post';
    const targetText = rec.kind === 'ui' ? (rec.uiAction || 'ui') : (rec.path || '/api/v1/...');

    const statusText =
      rec.status === 'running'
        ? t('Running')
        : rec.status === 'error'
          ? (rec.statusCode ? `ERR ${rec.statusCode}` : t('Error'))
          : (rec.statusCode ? `${rec.statusCode} OK` : 'OK');

    const head = el(
      'div',
      { className: 'vw-agent-action-head' },
      el(
        'div',
        { className: 'vw-agent-action-left' },
        el('span', { className: badgeClass, textContent: rec.kind === 'ui' ? 'UI' : rec.method }),
        el('span', { className: 'vw-agent-action-path vw-mono', textContent: targetText }),
      ),
      el(
        'div',
        { className: 'vw-agent-action-right' },
        el('span', { className: `vw-agent-status-badge is-${rec.status}`, textContent: statusText }),
        rec.durationMs > 0
          ? el('span', { className: 'vw-agent-duration vw-mono', textContent: `${rec.durationMs}ms` })
          : null,
      ),
    );
    card.appendChild(head);

    if (rec.description) {
      card.appendChild(el('div', { className: 'vw-agent-action-desc', textContent: rec.description }));
    }
    if (rec.error) {
      card.appendChild(el('div', { className: 'vw-agent-action-err', textContent: rec.error }));
    }

    const reqText = formatJsonPreview(rec.kind === 'ui' ? rec.params : rec.requestBody);
    const respText = formatJsonPreview(rec.response);
    if (reqText || respText) {
      const details = el('details', { className: 'vw-agent-action-details' });
      details.appendChild(el('summary', { textContent: t('Inspect Payload') }));
      if (reqText) {
        details.appendChild(
          el(
            'div',
            { className: 'vw-agent-payload-block' },
            el('div', { className: 'vw-agent-payload-label', textContent: t('Request') }),
            el('pre', { className: 'vw-agent-payload-pre vw-mono', textContent: reqText }),
          ),
        );
      }
      if (respText) {
        details.appendChild(
          el(
            'div',
            { className: 'vw-agent-payload-block' },
            el('div', { className: 'vw-agent-payload-label', textContent: t('Response') }),
            el('pre', { className: 'vw-agent-payload-pre vw-mono', textContent: respText }),
          ),
        );
      }
      card.appendChild(details);
    }

    wrap.appendChild(card);
  }

  return wrap;
}
