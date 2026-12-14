/**
 * VoidWaifu Vendored PocketAgent Gateway Bridge (/api/v1/pocketagent/*).
 * Manages the vendored PocketAgent multi-channel gateway daemon, detects in-place
 * upgrades over ~/.pocketagent, edits live YAML config, and streams process logs.
 * Pure DOM APIs and custom in-app modals only.
 */

import * as api from '../api.js';
import {
  store,
  el,
  emitState,
  showToast,
  showConfirm,
} from '../state.js';
import { t } from '../i18n.js';

function sanitizeDashboardUrl(rawUrl, port) {
  const safePort = Number(port) > 0 && Number(port) < 65536 ? Number(port) : 8787;
  const candidate = String(rawUrl || '').trim() || `http://127.0.0.1:${safePort}`;
  try {
    const parsed = new URL(candidate);
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return parsed.href;
    }
  } catch {
    // fallback below
  }
  return `http://127.0.0.1:${safePort}`;
}

function extractLogsText(res) {
  if (!res) return '';
  if (typeof res === 'string') return res;
  if (Array.isArray(res)) return res.join('\n');
  if (Array.isArray(res.lines)) return res.lines.join('\n');
  if (typeof res.logs === 'string') return res.logs;
  if (Array.isArray(res.logs)) return res.logs.join('\n');
  if (typeof res.content === 'string') return res.content;
  return '';
}

function extractConfigText(res) {
  if (!res) return '';
  if (typeof res === 'string') return res;
  if (typeof res.content === 'string') return res.content;
  if (typeof res.yaml === 'string') return res.yaml;
  if (typeof res.config === 'string') return res.config;
  return '';
}

function isInPlaceUpgradeActive(st) {
  if (!st || typeof st !== 'object') return false;
  if (st.in_place_upgrade || st.inplace_upgrade || st.in_place_detected || st.existing_home_detected) {
    return true;
  }
  const home = String(st.home_dir || st.home || st.data_dir || '');
  const cfgPath = String(st.config_path || '');
  const usesDotHome = home.includes('.pocketagent') || cfgPath.includes('.pocketagent');
  return Boolean(usesDotHome && (st.config_exists || st.home_exists || st.running));
}

export function createPocketAgentView() {
  let status = store.pocketAgentStatus || null;
  let configContent = '';
  let configPath = '';
  let configDirty = false;
  let logsText = '';
  let logLinesLimit = 100;
  let autoRefreshLogs = true;
  let autoScrollLogs = true;
  let busy = false;
  let pollTimerId = 0;

  const root = el('div', { className: 'vw-pane-main vw-single-scroll' });

  const topTitleBar = el('div', { className: 'vw-section-title' });
  const statusCard = el('div', { className: 'vw-card vw-field vw-pa-status-card' });
  const workspaceGrid = el('div', { className: 'vw-pa-grid' });
  const configCard = el('div', { className: 'vw-card vw-field vw-pa-panel' });
  const logsCard = el('div', { className: 'vw-card vw-field vw-pa-panel' });

  workspaceGrid.appendChild(configCard);
  workspaceGrid.appendChild(logsCard);

  root.appendChild(topTitleBar);
  root.appendChild(statusCard);
  root.appendChild(workspaceGrid);

  // Persistent YAML Editor textarea so polling logs never wipes unsaved edits
  const yamlTextarea = el('textarea', {
    className: 'vw-textarea vw-mono vw-pa-yaml-editor',
    rows: 22,
    spellcheck: false,
    placeholder: t('# PocketAgent YAML configuration (~/.pocketagent/config.yaml)\n# Click "Init Config" to scaffold defaults if not yet initialized.'),
  });
  const dirtyBadge = el('span', { className: 'vw-pill vw-pill-warn', textContent: t('UNSAVED'), hidden: true });
  const configMetaEl = el('div', { className: 'vw-field-hint' });

  yamlTextarea.addEventListener('input', () => {
    configContent = yamlTextarea.value;
    configDirty = true;
    dirtyBadge.hidden = false;
  });

  // Persistent Log Viewer pre element
  const logsPre = el('pre', { className: 'vw-pa-log-console vw-mono', textContent: t('Loading PocketAgent logs...') });

  // ============================================================
  // Data Fetching & Operations
  // ============================================================
  async function loadStatus(silent = true) {
    try {
      const res = await api.getPocketAgentStatus();
      status = res && typeof res === 'object' ? (res.status && typeof res.status === 'object' ? res.status : res) : null;
      store.pocketAgentStatus = status;
      emitState('pocketagent');
      renderHeaderAndStatus();
      if (!silent) showToast(t('PocketAgent status refreshed'), 'success');
    } catch (err) {
      if (!silent) showToast(err.message || t('Failed to read PocketAgent status'), 'error');
      renderHeaderAndStatus();
    }
  }

  async function loadConfig(force = false) {
    if (configDirty && !force) return;
    try {
      const res = await api.getPocketAgentConfig();
      configContent = extractConfigText(res);
      configPath = String(res?.path || res?.config_path || status?.config_path || '~/.pocketagent/config.yaml');
      yamlTextarea.value = configContent;
      configDirty = false;
      dirtyBadge.hidden = true;
      configMetaEl.textContent = configPath ? t('Path: ${path}', { path: configPath }) : t('YAML Configuration');
    } catch (err) {
      configMetaEl.textContent = err.message || t('Config not initialized yet — click Init Config.');
    }
  }

  async function loadLogs(silent = true) {
    try {
      const res = await api.getPocketAgentLogs(logLinesLimit);
      logsText = extractLogsText(res);
      logsPre.textContent = logsText || t('(No logs captured yet. Start the PocketAgent gateway to stream logs.)');
      if (autoScrollLogs) {
        logsPre.scrollTop = logsPre.scrollHeight;
      }
      if (!silent) showToast(t('Logs refreshed'), 'info');
    } catch (err) {
      if (!silent) showToast(err.message || t('Failed to fetch logs'), 'error');
      if (!logsText) {
        logsPre.textContent = err.message || t('Unable to load logs.');
      }
    }
  }

  async function handleStart() {
    busy = true;
    renderHeaderAndStatus();
    try {
      await api.startPocketAgent();
      showToast(t('PocketAgent gateway started'), 'success');
      await Promise.all([loadStatus(true), loadLogs(true)]);
    } catch (err) {
      showToast(err.message || t('Failed to start PocketAgent'), 'error', 5000);
    } finally {
      busy = false;
      renderHeaderAndStatus();
    }
  }

  async function handleStop() {
    busy = true;
    renderHeaderAndStatus();
    try {
      await api.stopPocketAgent();
      showToast(t('PocketAgent gateway stopped'), 'info');
      await Promise.all([loadStatus(true), loadLogs(true)]);
    } catch (err) {
      showToast(err.message || t('Failed to stop PocketAgent'), 'error', 5000);
    } finally {
      busy = false;
      renderHeaderAndStatus();
    }
  }

  async function handleInitConfig() {
    if (status?.config_exists || configContent.trim()) {
      const ok = await showConfirm({
        title: t('Initialize PocketAgent Config'),
        message: t('PocketAgent configuration already exists. Run init anyway? Existing files are preserved unless overwritten by backend defaults.'),
        confirmText: t('Run Init'),
      });
      if (!ok) return;
    }
    busy = true;
    renderHeaderAndStatus();
    try {
      await api.initPocketAgentConfig();
      showToast(t('PocketAgent configuration initialized'), 'success');
      await Promise.all([loadStatus(true), loadConfig(true)]);
    } catch (err) {
      showToast(err.message || t('Config initialization failed'), 'error', 5000);
    } finally {
      busy = false;
      renderHeaderAndStatus();
    }
  }

  async function handleSaveConfig() {
    busy = true;
    renderHeaderAndStatus();
    try {
      await api.savePocketAgentConfig(yamlTextarea.value);
      configDirty = false;
      dirtyBadge.hidden = true;
      showToast(t('Saved PocketAgent YAML configuration'), 'success');
      await loadStatus(true);
    } catch (err) {
      showToast(err.message || t('Failed to save PocketAgent config'), 'error', 5000);
    } finally {
      busy = false;
      renderHeaderAndStatus();
    }
  }

  // ============================================================
  // Rendering
  // ============================================================
  function renderHeaderAndStatus() {
    const running = Boolean(status?.running);
    const inPlace = isInPlaceUpgradeActive(status);
    const port = Number(status?.port || status?.dashboard_port || 8787);
    const dashboardHref = sanitizeDashboardUrl(status?.dashboard_url, port);

    const refreshBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-cyan',
      textContent: `↻ ${t('Refresh')}`,
      disabled: busy,
      onClick: () => Promise.all([loadStatus(false), loadLogs(true)]),
    });

    topTitleBar.replaceChildren(
      el('span', { textContent: t('PocketAgent Gateway Bridge (Vendored)') }),
      refreshBtn,
    );

    const runPill = running
      ? el('span', { className: 'vw-pill vw-pill-green' }, el('span', { className: 'vw-status-dot ok' }), t('RUNNING'))
      : el('span', { className: 'vw-pill' }, el('span', { className: 'vw-status-dot' }), t('STOPPED'));

    const inPlacePill = inPlace
      ? el('span', {
          className: 'vw-pill vw-pill-cyan',
          title: t('Active ~/.pocketagent home directory detected for seamless in-place upgrade'),
          textContent: `◈ ${t('In-Place Upgrade Detected')}`,
        })
      : null;

    const pidPill = status?.pid
      ? el('span', { className: 'vw-pill vw-mono', textContent: `PID ${status.pid}` })
      : null;

    const portPill = el('span', { className: 'vw-pill vw-pill-violet vw-mono', textContent: `127.0.0.1:${port}` });

    const startBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-primary',
      textContent: `▶ ${t('Start')}`,
      disabled: busy || running,
      onClick: handleStart,
    });

    const stopBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-danger',
      textContent: `■ ${t('Stop')}`,
      disabled: busy || !running,
      onClick: handleStop,
    });

    const initBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-accent',
      textContent: `⚙ ${t('Init Config')}`,
      disabled: busy,
      onClick: handleInitConfig,
    });

    const dashboardLink = el('a', {
      className: 'vw-btn vw-btn-cyan',
      href: dashboardHref,
      target: '_blank',
      rel: 'noopener noreferrer',
      textContent: `↗ ${t('Open Dashboard (${host})', { host: dashboardHref.replace(/^https?:\/\//, '').replace(/\/$/, '') })}`,
    });

    const homeVal = status?.home_dir || status?.home || '~/.pocketagent';
    const cfgPathVal = status?.config_path || '~/.pocketagent/config.yaml';
    const vendorVal = status?.vendor_dir || status?.entrypoint || 'vendored/pocketagent';
    const metaStrip = el(
      'div',
      { className: 'vw-sync-stat-strip' },
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Home Dir') }), el('span', { className: 'vw-mono', title: homeVal, textContent: homeVal })),
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Config Path') }), el('span', { className: 'vw-mono', title: cfgPathVal, textContent: cfgPathVal })),
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Vendored Engine') }), el('span', { className: 'vw-mono', title: vendorVal, textContent: vendorVal })),
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Config Ready') }), el('span', { className: 'vw-mono', textContent: status?.config_exists ? t('YES') : t('NO') })),
    );

    const errBanner = status?.last_error || status?.error
      ? el('div', { className: 'vw-recovery-warn', textContent: t('Gateway error: ${error}', { error: status.last_error || status.error }) })
      : null;

    const statusChildren = [
      el(
        'div',
        { className: 'vw-row-wrap', style: { 'justify-content': 'space-between' } },
        el('div', { className: 'vw-row-wrap' }, runPill, inPlacePill, portPill, pidPill),
        el('div', { className: 'vw-row-wrap' }, startBtn, stopBtn, initBtn, dashboardLink),
      ),
      metaStrip,
    ];
    if (errBanner) statusChildren.push(errBanner);
    statusCard.replaceChildren(...statusChildren);
  }

  function mountStaticPanels() {
    // Config Editor Card
    const reloadCfgBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs',
      textContent: t('Reload'),
      onClick: () => loadConfig(true),
    });

    const saveCfgBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs vw-btn-primary',
      textContent: t('Save Config'),
      onClick: handleSaveConfig,
    });

    configCard.replaceChildren(
      el(
        'div',
        { className: 'vw-section-title' },
        el('div', { className: 'vw-row' }, el('span', { textContent: t('Live YAML Configuration') }), dirtyBadge),
        el('div', { className: 'vw-row' }, reloadCfgBtn, saveCfgBtn),
      ),
      configMetaEl,
      yamlTextarea,
    );

    // Live Log Viewer Card
    const linesSelect = el('select', { className: 'vw-select vw-mono vw-pa-lines-select', 'aria-label': t('Log line count') });
    for (const n of [100, 250, 500]) {
      const opt = el('option', { value: String(n), textContent: t('${count} lines', { count: n }) });
      if (n === logLinesLimit) opt.selected = true;
      linesSelect.appendChild(opt);
    }
    linesSelect.addEventListener('change', () => {
      logLinesLimit = Number(linesSelect.value) || 100;
      loadLogs(true);
    });

    const autoRefreshChk = el('input', { type: 'checkbox', checked: autoRefreshLogs });
    autoRefreshChk.addEventListener('change', () => {
      autoRefreshLogs = autoRefreshChk.checked;
      syncPollingTimer();
    });

    const autoScrollChk = el('input', { type: 'checkbox', checked: autoScrollLogs });
    autoScrollChk.addEventListener('change', () => {
      autoScrollLogs = autoScrollChk.checked;
    });

    const refreshLogsBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs vw-btn-cyan',
      textContent: `↻ ${t('Logs')}`,
      onClick: () => loadLogs(false),
    });

    const copyLogsBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs',
      textContent: t('Copy'),
      onClick: async () => {
        try {
          await navigator.clipboard.writeText(logsPre.textContent || '');
          showToast(t('Logs copied to clipboard'), 'success');
        } catch {
          showToast(t('Clipboard copy failed'), 'error');
        }
      },
    });

    logsCard.replaceChildren(
      el(
        'div',
        { className: 'vw-section-title' },
        el('span', { textContent: t('Live Gateway Logs') }),
        el('div', { className: 'vw-row-wrap' }, linesSelect, refreshLogsBtn, copyLogsBtn),
      ),
      el(
        'div',
        { className: 'vw-row-wrap' },
        el('label', { className: 'vw-toggle' }, autoRefreshChk, t('Auto-refresh (3s)')),
        el('label', { className: 'vw-toggle' }, autoScrollChk, t('Follow tail')),
      ),
      logsPre,
    );
  }

  function syncPollingTimer() {
    if (pollTimerId) {
      clearInterval(pollTimerId);
      pollTimerId = 0;
    }
    if (autoRefreshLogs) {
      pollTimerId = window.setInterval(() => {
        if (document.visibilityState === 'visible') {
          loadStatus(true);
          loadLogs(true);
        }
      }, 3000);
    }
  }

  mountStaticPanels();
  renderHeaderAndStatus();
  Promise.all([loadStatus(true), loadConfig(true), loadLogs(true)]);
  syncPollingTimer();

  return {
    root,
    refresh: () => Promise.all([loadStatus(true), loadLogs(true)]),
    destroy: () => {
      if (pollTimerId) {
        clearInterval(pollTimerId);
        pollTimerId = 0;
      }
    },
  };
}
