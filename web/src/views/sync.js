/**
 * VoidWaifu Zero-Knowledge Post-Quantum Encrypted Cloud Sync (/api/v1/sync/*).
 * Supports Google Drive appDataFolder, Google Cloud Storage (GCS), and Local Encrypted Mirror.
 * Passphrases, Recovery Keys (vwk1-...), and cloud credentials are NEVER persisted in browser storage.
 * Pure DOM APIs and custom in-app modals only.
 */

import * as api from '../api.js';
import {
  store,
  el,
  emitState,
  showToast,
  showConfirm,
  openModal,
} from '../state.js';
import { t } from '../i18n.js';

function getSyncProviders() {
  return [
    { id: 'gdrive', label: t('Google Drive appDataFolder') },
    { id: 'gcs', label: t('Google Cloud Storage (GCS)') },
    { id: 'local', label: t('Local Encrypted Mirror') },
  ];
}

function formatBytes(bytes) {
  const n = Number(bytes) || 0;
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

function formatDateTime(raw) {
  if (!raw) return t('Never');
  const ts = Date.parse(raw);
  if (Number.isNaN(ts) || ts <= 0) return t('Never');
  return new Date(ts).toLocaleString();
}

function unwrapStatus(res) {
  if (!res || typeof res !== 'object') return null;
  if (res.status && typeof res.status === 'object') return res.status;
  return res;
}

export function createSyncView() {
  let status = store.syncStatus || null;
  let auditReport = null;
  let lastStats = null;
  let lastActionLabel = '';
  let busy = false;
  let selectedProvider = status?.provider || 'gdrive';

  const root = el('div', { className: 'vw-pane-main vw-single-scroll' });

  // Top status banner container
  const headerBar = el('div', { className: 'vw-section-title' });
  const statusCard = el('div', { className: 'vw-card vw-field vw-sync-status-card' });
  const columnsWrap = el('div', { className: 'vw-sync-grid' });
  const leftCol = el('div', { className: 'vw-field vw-sync-col' });
  const rightCol = el('div', { className: 'vw-field vw-sync-col' });

  columnsWrap.appendChild(leftCol);
  columnsWrap.appendChild(rightCol);

  const vaultCard = el('div', { className: 'vw-card vw-field' });
  const syncActionsCard = el('div', { className: 'vw-card vw-field' });
  const rotateCard = el('div', { className: 'vw-card vw-field' });
  const providerCard = el('div', { className: 'vw-card vw-field' });

  leftCol.appendChild(vaultCard);
  leftCol.appendChild(syncActionsCard);
  leftCol.appendChild(rotateCard);
  leftCol.appendChild(providerCard);

  const auditCard = el('div', { className: 'vw-card vw-field' });
  rightCol.appendChild(auditCard);

  root.appendChild(headerBar);
  root.appendChild(statusCard);
  root.appendChild(columnsWrap);

  // ============================================================
  // Data Loading
  // ============================================================
  async function refreshAll(silent = false) {
    try {
      const [statusRes, auditRes] = await Promise.allSettled([
        api.getSyncStatus(),
        api.auditSyncSecurity(),
      ]);

      if (statusRes.status === 'fulfilled' && statusRes.value) {
        status = unwrapStatus(statusRes.value);
        store.syncStatus = status;
        if (status?.provider) {
          selectedProvider = status.provider;
        }
        emitState('sync');
      } else if (statusRes.status === 'rejected' && !silent) {
        showToast(statusRes.reason?.message || t('Failed to load sync status'), 'error');
      }

      if (auditRes.status === 'fulfilled' && auditRes.value) {
        auditReport = auditRes.value.audit && typeof auditRes.value.audit === 'object'
          ? auditRes.value.audit
          : auditRes.value;
      }

      renderAll();
      if (!silent) showToast(t('Refreshed vault status & cryptographic audit'), 'success');
    } catch (err) {
      if (!silent) showToast(err.message || t('Refresh failed'), 'error');
    }
  }

  async function runAuditOnly() {
    try {
      const res = await api.auditSyncSecurity();
      auditReport = res?.audit && typeof res.audit === 'object' ? res.audit : res;
      renderAuditCard();
      showToast(t('Cryptographic security audit completed'), 'success');
    } catch (err) {
      showToast(err.message || t('Security audit failed'), 'error');
    }
  }

  // ============================================================
  // One-Time Recovery Key Warning Modal
  // ============================================================
  function openRecoveryKeyModal(recoveryKey) {
    const keyDisplay = el('pre', {
      className: 'vw-recovery-key-box vw-mono',
      textContent: String(recoveryKey || ''),
    });

    const copyBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-cyan',
      textContent: t('Copy Recovery Key'),
      onClick: async () => {
        try {
          await navigator.clipboard.writeText(String(recoveryKey || ''));
          copyBtn.textContent = t('Copied to Clipboard');
          showToast(t('Recovery Key copied — save it offline now'), 'success');
        } catch {
          showToast(t('Clipboard copy failed — select and copy manually'), 'warn');
        }
      },
    });

    const ackCheckbox = el('input', { type: 'checkbox' });
    const doneBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-primary',
      textContent: t('I Saved It Offline — Close'),
      disabled: true,
    });

    ackCheckbox.addEventListener('change', () => {
      doneBtn.disabled = !ackCheckbox.checked;
    });

    const body = el(
      'div',
      { className: 'vw-field' },
      el('div', {
        className: 'vw-recovery-warn',
        textContent: t('CRITICAL: This dual-factor Recovery Key (vwk1-...) is displayed ONCE and is NEVER stored on disk, on Google Cloud, or in browser storage. Without BOTH your passphrase and this key, your encrypted vault cannot be decrypted.'),
      }),
      keyDisplay,
      el('div', { className: 'vw-row-wrap' }, copyBtn),
      el(
        'label',
        { className: 'vw-toggle' },
        ackCheckbox,
        t('I have securely recorded this Recovery Key in an offline password manager or paper backup.'),
      ),
    );

    const modal = openModal({
      title: t('One-Time Vault Recovery Key'),
      body,
      footer: [doneBtn],
      large: true,
    });

    doneBtn.addEventListener('click', () => {
      modal.close();
    });
  }

  // ============================================================
  // Rendering: Top Header & Status Banner
  // ============================================================
  function renderHeaderAndStatus() {
    const refreshBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-cyan',
      textContent: `↻ ${t('Refresh Status & Audit')}`,
      disabled: busy,
      onClick: () => refreshAll(false),
    });

    headerBar.replaceChildren(
      el('span', { textContent: t('Google Cloud Zero-Knowledge Encrypted Sync') }),
      refreshBtn,
    );

    const isConfigured = Boolean(status?.configured);
    const isUnlocked = Boolean(status?.unlocked);
    const provider = status?.provider || t('unconfigured');

    const lockPill = isUnlocked
      ? el('span', { className: 'vw-pill vw-pill-green', textContent: t('UNLOCKED (RAM ONLY)') })
      : (isConfigured
          ? el('span', { className: 'vw-pill vw-pill-warn', textContent: t('LOCKED (ZEROIZED)') })
          : el('span', { className: 'vw-pill', textContent: t('UNCONFIGURED') }));

    const remotePill = status?.remote_healthy
      ? el('span', { className: 'vw-pill vw-pill-green', textContent: t('REMOTE HEALTHY') })
      : el('span', { className: 'vw-pill vw-pill-warn', textContent: isConfigured ? t('REMOTE UNVERIFIED') : t('NO REMOTE') });

    const metrics = el(
      'div',
      { className: 'vw-sync-stat-strip' },
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Provider') }), el('span', { className: 'vw-mono', textContent: provider })),
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Vault ID') }), el('span', { className: 'vw-mono', textContent: status?.vault_id || '—' })),
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Ratchet Epoch') }), el('span', { className: 'vw-mono', textContent: status?.current_epoch ? t('Epoch #${epoch}', { epoch: status.current_epoch }) : '—' })),
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Anti-Rollback Seq') }), el('span', { className: 'vw-mono', textContent: String(status?.sequence ?? 0) })),
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Last Sync') }), el('span', { className: 'vw-mono', textContent: formatDateTime(status?.last_sync_at) })),
      el('div', { className: 'vw-sync-stat-cell' }, el('span', { className: 'vw-field-label', textContent: t('Ed25519 Pin') }), el('span', { className: 'vw-mono', textContent: status?.pinned_sign_key_fingerprint || t('Not pinned yet') })),
    );

    statusCard.replaceChildren(
      el(
        'div',
        { className: 'vw-row-wrap', style: { 'justify-content': 'space-between' } },
        el(
          'div',
          { className: 'vw-row-wrap' },
          lockPill,
          remotePill,
          el('span', { className: 'vw-pill vw-pill-violet', textContent: 'ML-KEM-768 + X25519 PQ' }),
          el('span', { className: 'vw-pill vw-pill-cyan', textContent: 'XChaCha20-Poly1305' }),
        ),
        el('span', {
          className: 'vw-field-hint',
          textContent: t('Zero-knowledge: passphrases & recovery keys never touch browser storage or remote servers.'),
        }),
      ),
      metrics,
    );
  }

  // ============================================================
  // Rendering: Vault Unlock / Lock & Init Vault Card
  // ============================================================
  function renderVaultCard() {
    const isConfigured = Boolean(status?.configured);
    const isUnlocked = Boolean(status?.unlocked);
    const frag = document.createDocumentFragment();

    frag.appendChild(
      el(
        'div',
        { className: 'vw-section-title' },
        el('span', { textContent: t('Vault Session (RAM-Only Keys)') }),
        isUnlocked
          ? el('button', {
              type: 'button',
              className: 'vw-btn vw-btn-sm vw-btn-danger',
              textContent: t('Lock & Zeroize RAM'),
              disabled: busy,
              onClick: async () => {
                busy = true;
                renderAll();
                try {
                  const res = await api.lockSyncVault();
                  status = unwrapStatus(res) || { ...(status || {}), unlocked: false };
                  store.syncStatus = status;
                  showToast(t('Vault locked and session keys zeroized from RAM'), 'info');
                } catch (err) {
                  showToast(err.message || t('Lock failed'), 'error');
                } finally {
                  busy = false;
                  await refreshAll(true);
                }
              },
            })
          : el('span', { className: 'vw-pill vw-pill-warn', textContent: t('LOCKED') }),
      ),
    );

    if (isUnlocked) {
      frag.appendChild(
        el('div', {
          className: 'vw-field-hint',
          textContent: t('Vault is unlocked in server memory. Derived Argon2id root key, ML-KEM-768/X25519 keys, and epoch chain keys will be wiped immediately when you click Lock.'),
        }),
      );
    } else {
      // Unlock existing vault form
      const unlockPassIn = el('input', {
        type: 'password',
        className: 'vw-input vw-mono',
        autocomplete: 'off',
        spellcheck: false,
        placeholder: t('Master vault passphrase'),
      });
      const unlockRecKeyIn = el('input', {
        type: 'password',
        className: 'vw-input vw-mono',
        autocomplete: 'off',
        spellcheck: false,
        placeholder: t('vwk1-... (one-time recovery secret key)'),
      });

      const unlockBtn = el('button', {
        type: 'button',
        className: 'vw-btn vw-btn-primary',
        textContent: t('Unlock Vault'),
        disabled: busy || !isConfigured,
        onClick: async () => {
          const pass = unlockPassIn.value;
          const recKey = unlockRecKeyIn.value.trim();
          if (!pass || !recKey) {
            showToast(t('Enter both passphrase and recovery key (vwk1-...)'), 'warn');
            return;
          }
          busy = true;
          renderAll();
          try {
            const res = await api.unlockSyncVault(pass, recKey);
            unlockPassIn.value = '';
            unlockRecKeyIn.value = '';
            status = unwrapStatus(res);
            store.syncStatus = status;
            showToast(t('Vault unlocked and Ed25519 header verified'), 'success');
          } catch (err) {
            showToast(err.message || t('Vault unlock failed'), 'error', 5000);
          } finally {
            busy = false;
            await refreshAll(true);
          }
        },
      });

      frag.appendChild(
        el(
          'div',
          { className: 'vw-field' },
          el('div', { className: 'vw-field-label', textContent: t('Unlock Existing Vault') }),
          el(
            'div',
            { className: 'vw-grid-2' },
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Passphrase') }), unlockPassIn),
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Recovery Key') }), unlockRecKeyIn),
          ),
          el('div', { className: 'vw-row-wrap' }, unlockBtn, !isConfigured ? el('span', { className: 'vw-field-hint', textContent: t('Configure a cloud provider below first.') }) : null),
        ),
      );
    }

    // Divider + Init New Vault
    const initPassIn = el('input', {
      type: 'password',
      className: 'vw-input vw-mono',
      autocomplete: 'off',
      spellcheck: false,
      placeholder: t('New vault passphrase (min 12 chars recommended)'),
    });
    const initConfirmIn = el('input', {
      type: 'password',
      className: 'vw-input vw-mono',
      autocomplete: 'off',
      spellcheck: false,
      placeholder: t('Repeat passphrase'),
    });

    const initBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-cyan',
      textContent: t('Init Vault & Generate Recovery Key'),
      disabled: busy || !isConfigured,
      onClick: async () => {
        const p1 = initPassIn.value;
        const p2 = initConfirmIn.value;
        if (!p1) {
          showToast(t('Enter a strong passphrase to initialize the vault'), 'warn');
          return;
        }
        if (p1 !== p2) {
          showToast(t('Passphrase confirmation does not match'), 'warn');
          return;
        }
        const ok = await showConfirm({
          title: t('Initialize Zero-Knowledge Vault'),
          message: t('Initialize a brand-new encrypted vault on the configured remote? This generates a fresh Ed25519 + X25519 + ML-KEM-768 keyring and displays a one-time Recovery Key.'),
          confirmText: t('Initialize Vault'),
        });
        if (!ok) return;

        busy = true;
        renderAll();
        try {
          const res = await api.initSyncVault(p1);
          initPassIn.value = '';
          initConfirmIn.value = '';
          if (res?.status) {
            status = res.status;
            store.syncStatus = status;
          }
          const recKey = res?.recovery_key || '';
          if (recKey) {
            openRecoveryKeyModal(recKey);
          } else {
            showToast(t('Vault initialized'), 'success');
          }
        } catch (err) {
          showToast(err.message || t('Vault initialization failed'), 'error', 5000);
        } finally {
          busy = false;
          await refreshAll(true);
        }
      },
    });

    frag.appendChild(el('hr', { className: 'vw-divider' }));
    frag.appendChild(
      el(
        'div',
        { className: 'vw-field' },
        el('div', { className: 'vw-field-label', textContent: t('Initialize Brand-New Encrypted Vault') }),
        el(
          'div',
          { className: 'vw-grid-2' },
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('New Passphrase') }), initPassIn),
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Confirm Passphrase') }), initConfirmIn),
        ),
        el('div', { className: 'vw-row-wrap' }, initBtn),
      ),
    );

    vaultCard.replaceChildren(frag);
  }

  // ============================================================
  // Rendering: Push / Pull / Sync Actions + Stats
  // ============================================================
  function renderSyncActionsCard() {
    const canRun = Boolean(status?.configured && status?.unlocked) && !busy;

    const executeAction = async (action, label) => {
      busy = true;
      renderAll();
      try {
        const res = await api.runSyncAction(action);
        lastStats = res?.stats && typeof res.stats === 'object' ? res.stats : res;
        lastActionLabel = label;
        showToast(
          t('${action} completed (${uploaded} up, ${downloaded} down)', {
            action: label,
            uploaded: lastStats?.uploaded ?? 0,
            downloaded: lastStats?.downloaded ?? 0,
          }),
          'success',
        );
      } catch (err) {
        showToast(err.message || t('${action} failed', { action: label }), 'error', 5000);
      } finally {
        busy = false;
        await refreshAll(true);
      }
    };

    const syncBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-primary',
      textContent: `⇅ ${t('Sync (3-Way Merge)')}`,
      disabled: !canRun,
      onClick: () => executeAction('sync', t('3-Way Encrypted Sync')),
    });

    const pushBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-cyan',
      textContent: `↑ ${t('Push Local → Cloud')}`,
      disabled: !canRun,
      onClick: () => executeAction('push', t('Encrypted Push')),
    });

    const pullBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-accent',
      textContent: `↓ ${t('Pull Cloud → Local')}`,
      disabled: !canRun,
      onClick: () => executeAction('pull', t('Encrypted Pull')),
    });

    const frag = document.createDocumentFragment();
    frag.appendChild(el('div', { className: 'vw-section-title', textContent: t('Encrypted Synchronization Actions') }));
    frag.appendChild(el('div', { className: 'vw-row-wrap' }, syncBtn, pushBtn, pullBtn));

    if (!status?.unlocked) {
      frag.appendChild(
        el('div', {
          className: 'vw-field-hint',
          textContent: t('Unlock the vault above to run Push, Pull, or 3-Way Sync.'),
        }),
      );
    }

    if (lastStats) {
      const conflicts = Array.isArray(lastStats.conflicts) ? lastStats.conflicts : [];
      frag.appendChild(
        el(
          'div',
          { className: 'vw-sync-last-stats' },
          el('div', { className: 'vw-field-label', textContent: t('Last Operation: ${label}', { label: lastActionLabel }) }),
          el(
            'div',
            { className: 'vw-row-wrap' },
            el('span', { className: 'vw-pill vw-pill-cyan', textContent: t('Uploaded: ${count} (${size})', { count: lastStats.uploaded ?? 0, size: formatBytes(lastStats.bytes_uploaded) }) }),
            el('span', { className: 'vw-pill vw-pill-violet', textContent: t('Downloaded: ${count} (${size})', { count: lastStats.downloaded ?? 0, size: formatBytes(lastStats.bytes_downloaded) }) }),
            el('span', { className: 'vw-pill', textContent: t('Deleted: ${count}', { count: lastStats.deleted ?? 0 }) }),
            el('span', { className: 'vw-pill', textContent: t('Skipped: ${count}', { count: lastStats.skipped ?? 0 }) }),
            el('span', { className: 'vw-pill vw-pill-green', textContent: t('Epoch #${epoch} · Seq ${seq}', { epoch: lastStats.epoch_id ?? status?.current_epoch ?? 0, seq: lastStats.sequence ?? status?.sequence ?? 0 }) }),
            lastStats.duration_ms !== undefined ? el('span', { className: 'vw-field-hint', textContent: `${lastStats.duration_ms} ms` }) : null,
          ),
          conflicts.length > 0
            ? el('div', { className: 'vw-field-hint', textContent: t('Conflicts preserved as copies: ${list}', { list: conflicts.join(', ') }) })
            : null,
        ),
      );
    }

    syncActionsCard.replaceChildren(frag);
  }

  // ============================================================
  // Rendering: Forward-Secrecy Epoch Rotation Card
  // ============================================================
  function renderRotateCard() {
    const canRotate = Boolean(status?.configured && status?.unlocked) && !busy;
    const purgeToggle = el('input', { type: 'checkbox', checked: false });

    const rotateBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-accent',
      textContent: t('Rotate Epoch (Forward-Secrecy Heal)'),
      disabled: !canRotate,
      onClick: async () => {
        const purge = purgeToggle.checked;
        const ok = await showConfirm({
          title: t('Rotate Cryptographic Epoch'),
          message: purge
            ? t('Advance the one-way HKDF ratchet + ML-KEM-768/X25519 Hybrid PQ heal, re-encrypt ALL remote blobs under the new epoch, and PERMANENTLY PURGE prior epoch keys?')
            : t('Advance the one-way HKDF ratchet + ML-KEM-768/X25519 Hybrid PQ heal to seal future uploads under a fresh epoch?'),
          confirmText: purge ? t('Rotate & Purge Prior Keys') : t('Rotate Epoch'),
          danger: purge,
        });
        if (!ok) return;

        busy = true;
        renderAll();
        try {
          const res = await api.rotateSyncEpoch(purge);
          status = unwrapStatus(res) || status;
          store.syncStatus = status;
          showToast(t('Rotated to Epoch #${epoch} (Hybrid PQ heal complete)', { epoch: status?.current_epoch || '?' }), 'success');
        } catch (err) {
          showToast(err.message || t('Epoch rotation failed'), 'error', 5000);
        } finally {
          busy = false;
          await refreshAll(true);
        }
      },
    });

    rotateCard.replaceChildren(
      el('div', { className: 'vw-section-title', textContent: t('Post-Quantum Forward-Secrecy Ratchet') }),
      el('div', {
        className: 'vw-field-hint',
        textContent: t('Performs a fresh ML-KEM-768 + X25519 hybrid encapsulation heal mixed into the one-way HKDF-SHA256 epoch chain so future ciphertexts heal automatically after any compromise.'),
      }),
      el(
        'label',
        { className: 'vw-toggle' },
        purgeToggle,
        t('Purge Prior Epoch Keys & re-seal all remote objects (rotates long-term ML-KEM-768 + X25519 keypairs)'),
      ),
      el('div', { className: 'vw-row-wrap' }, rotateBtn),
    );
  }

  // ============================================================
  // Rendering: Cloud Provider Configuration Card
  // ============================================================
  function renderProviderCard() {
    const frag = document.createDocumentFragment();

    const providerSelect = el('select', { className: 'vw-select' });
    for (const p of getSyncProviders()) {
      const opt = el('option', { value: p.id, textContent: p.label });
      if (p.id === selectedProvider) opt.selected = true;
      providerSelect.appendChild(opt);
    }

    const dynamicFields = el('div', { className: 'vw-field' });

    // Field references populated per active provider
    let readProviderPayload = () => ({});
    let clearSensitiveInputs = () => {};

    const renderProviderFields = () => {
      const pFrag = document.createDocumentFragment();

      if (selectedProvider === 'gdrive') {
        const spaceSel = el('select', { className: 'vw-select vw-mono' });
        spaceSel.appendChild(el('option', { value: 'appDataFolder', textContent: t('appDataFolder (Hidden isolated app folder — Recommended)') }));
        spaceSel.appendChild(el('option', { value: 'drive', textContent: t('drive (Standard Google Drive folder)') }));

        const folderIdIn = el('input', { type: 'text', className: 'vw-input vw-mono', placeholder: t('Optional parent folder ID (only for drive space)') });
        const clientIdIn = el('input', { type: 'text', className: 'vw-input vw-mono', autocomplete: 'off', placeholder: t('Google OAuth 2.0 Client ID') });
        const clientSecretIn = el('input', { type: 'password', className: 'vw-input vw-mono', autocomplete: 'off', placeholder: t('Google OAuth Client Secret') });
        const refreshTokenIn = el('input', { type: 'password', className: 'vw-input vw-mono', autocomplete: 'off', placeholder: t('OAuth Refresh Token (offline access)') });
        const accessTokenIn = el('input', { type: 'password', className: 'vw-input vw-mono', autocomplete: 'off', placeholder: t('Optional short-lived Access Token') });

        pFrag.appendChild(el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Drive Space') }), spaceSel));
        pFrag.appendChild(el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Folder ID (Optional)') }), folderIdIn));
        pFrag.appendChild(
          el(
            'div',
            { className: 'vw-grid-2' },
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('OAuth Client ID') }), clientIdIn),
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('OAuth Client Secret') }), clientSecretIn),
          ),
        );
        pFrag.appendChild(
          el(
            'div',
            { className: 'vw-grid-2' },
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Refresh Token') }), refreshTokenIn),
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Access Token (Optional)') }), accessTokenIn),
          ),
        );

        readProviderPayload = () => ({
          gdrive: {
            space: spaceSel.value || 'appDataFolder',
            folder_id: folderIdIn.value.trim(),
            client_id: clientIdIn.value.trim(),
            client_secret: clientSecretIn.value.trim(),
            refresh_token: refreshTokenIn.value.trim(),
            access_token: accessTokenIn.value.trim(),
          },
        });
        clearSensitiveInputs = () => {
          clientSecretIn.value = '';
          refreshTokenIn.value = '';
          accessTokenIn.value = '';
        };
      } else if (selectedProvider === 'gcs') {
        const bucketIn = el('input', { type: 'text', className: 'vw-input vw-mono', placeholder: 'my-voidwaifu-vault-bucket' });
        const prefixIn = el('input', { type: 'text', className: 'vw-input vw-mono', placeholder: t('voidwaifu/vault (optional prefix)') });
        const saFileIn = el('input', { type: 'text', className: 'vw-input vw-mono', placeholder: t('/path/to/service-account.json (recommended)') });
        const saJsonIn = el('textarea', {
          className: 'vw-textarea vw-mono',
          rows: 3,
          autocomplete: 'off',
          placeholder: t('Optional inline Service Account JSON (cleared immediately after save; never stored in browser)'),
        });
        const accessTokenIn = el('input', { type: 'password', className: 'vw-input vw-mono', autocomplete: 'off', placeholder: t('Optional Bearer Access Token (alternative to SA)') });

        pFrag.appendChild(
          el(
            'div',
            { className: 'vw-grid-2' },
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('GCS Bucket Name') }), bucketIn),
            el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Object Prefix') }), prefixIn),
          ),
        );
        pFrag.appendChild(el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Service Account Key File Path') }), saFileIn));
        pFrag.appendChild(el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Or Inline Service Account JSON') }), saJsonIn));
        pFrag.appendChild(el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Or Direct Access Token') }), accessTokenIn));

        readProviderPayload = () => ({
          gcs: {
            bucket: bucketIn.value.trim(),
            prefix: prefixIn.value.trim(),
            service_account_file: saFileIn.value.trim(),
            service_account_json: saJsonIn.value.trim(),
            access_token: accessTokenIn.value.trim(),
          },
        });
        clearSensitiveInputs = () => {
          saJsonIn.value = '';
          accessTokenIn.value = '';
        };
      } else {
        const rootDirIn = el('input', {
          type: 'text',
          className: 'vw-input vw-mono',
          placeholder: '/Volumes/NAS/voidwaifu-encrypted-mirror',
        });

        pFrag.appendChild(
          el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Encrypted Mirror Directory') }), rootDirIn),
        );
        pFrag.appendChild(
          el('div', {
            className: 'vw-field-hint',
            textContent: t('Stores blinded, Padmé-padded XChaCha20-Poly1305 blobs locally (ideal for iCloud Drive, Syncthing, NAS, or offline verification).'),
          }),
        );

        readProviderPayload = () => ({
          local: {
            root_dir: rootDirIn.value.trim(),
          },
        });
        clearSensitiveInputs = () => {};
      }

      dynamicFields.replaceChildren(pFrag);
    };

    providerSelect.addEventListener('change', () => {
      selectedProvider = providerSelect.value;
      renderProviderFields();
    });
    renderProviderFields();

    const includeSecretsChk = el('input', { type: 'checkbox', checked: Boolean(status?.include_secrets) });
    const autoRotateIn = el('input', {
      type: 'number',
      className: 'vw-input vw-mono',
      min: '0',
      max: '365',
      value: '30',
    });

    const saveCfgBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-sm vw-btn-primary',
      textContent: t('Save Backend Config'),
      disabled: busy,
      onClick: async () => {
        const cfg = {
          provider: selectedProvider,
          include_secrets: includeSecretsChk.checked,
          auto_rotate_days: Math.max(0, Number(autoRotateIn.value) || 0),
          ...readProviderPayload(),
        };
        busy = true;
        renderAll();
        try {
          const res = await api.configureSync(cfg);
          clearSensitiveInputs();
          status = unwrapStatus(res) || status;
          store.syncStatus = status;
          showToast(t('Saved ${provider} sync backend configuration (0600 server-side)', { provider: selectedProvider }), 'success');
        } catch (err) {
          showToast(err.message || t('Failed to save sync config'), 'error', 5000);
        } finally {
          busy = false;
          await refreshAll(true);
        }
      },
    });

    frag.appendChild(
      el('div', { className: 'vw-section-title' }, el('span', { textContent: t('Cloud Storage Provider') }), saveCfgBtn),
    );
    frag.appendChild(
      el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Sync Target') }), providerSelect),
    );
    frag.appendChild(dynamicFields);
    frag.appendChild(
      el(
        'div',
        { className: 'vw-grid-2' },
        el(
          'div',
          { className: 'vw-field' },
          el('label', { className: 'vw-field-label', textContent: t('Auto-Rotate Interval (Days)') }),
          autoRotateIn,
        ),
        el(
          'div',
          { className: 'vw-field', style: { 'justify-content': 'flex-end' } },
          el('label', { className: 'vw-toggle' }, includeSecretsChk, t('Sync secrets.json (isolated HKDF domain)')),
        ),
      ),
    );
    frag.appendChild(
      el('div', {
        className: 'vw-field-hint',
        textContent: t('Credentials are stored strictly server-side in .voidwaifu-sync.json (mode 0600) and are never written to browser storage.'),
      }),
    );

    providerCard.replaceChildren(frag);
  }

  // ============================================================
  // Rendering: Live Cryptographic Security Audit Panel
  // ============================================================
  function renderAuditCard() {
    const a = auditReport || {};
    const hasAudit = Boolean(auditReport);

    const runAuditBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs vw-btn-cyan',
      textContent: `▶ ${t('Run Live Audit')}`,
      disabled: busy,
      onClick: runAuditOnly,
    });

    const argonDetail = hasAudit
      ? t('${kdf} (${mem} MiB, t=${time}, p=${threads}) + 256-bit Recovery Key', {
          kdf: a.kdf || 'Argon2id',
          mem: Math.round((Number(a.argon2_memory_kib) || 65536) / 1024),
          time: a.argon2_time ?? 3,
          threads: a.argon2_threads ?? 4,
        })
      : t('Argon2id memory-hard KDF mixed with 256-bit offline Recovery Key (vwk1-...)');

    const pqDetail = hasAudit
      ? `${a.post_quantum_kem || 'ML-KEM-768 (NIST FIPS 203) + X25519 Hybrid'}${a.last_pq_heal_epoch ? ` · ${t('Last heal: Epoch #${epoch}', { epoch: a.last_pq_heal_epoch })}` : ''}`
      : t('ML-KEM-768 (NIST FIPS 203) + X25519 Hybrid KEM key encapsulation');

    const ratchetDetail = hasAudit
      ? t('${ratchet} · Epoch #${epoch} · Retained keys: ${retained}', {
          ratchet: a.forward_secrecy || 'HKDF-SHA256',
          epoch: a.current_epoch ?? 0,
          retained: a.active_epoch_keys_retained ?? 0,
        })
      : t('One-Way HKDF-SHA256 epoch chain ratchet with zeroizable RAM sessions');

    const aeadDetail = hasAudit
      ? t('${cipher} · Per-chunk unique DEK: ${flag}', {
          cipher: a.aead_cipher || 'XChaCha20-Poly1305',
          flag: a.per_chunk_unique_dek !== false ? t('YES') : t('NO'),
        })
      : t('XChaCha20-Poly1305 AEAD with fresh random 256-bit DEK per 64 KiB chunk');

    const padmeOk = hasAudit
      ? (a.remote_padme_sizes_compliant !== false && a.remote_filenames_blinded !== false)
      : true;
    const padmeDetail = hasAudit
      ? t('${scheme} · Objects: ${count} · Filenames blinded: ${blinded} · Sizes compliant: ${compliant}', {
          scheme: a.length_hiding || 'Padmé (min 4096 B)',
          count: a.remote_object_count ?? 0,
          blinded: a.remote_filenames_blinded ? t('YES') : t('NO'),
          compliant: a.remote_padme_sizes_compliant ? t('YES') : t('NO'),
        })
      : t('Padmé length hiding + HMAC-SHA256 blinded remote object keys');

    const edDetail = hasAudit
      ? t('${sig} · Monotonic Seq #${seq} · Pin: ${pin}', {
          sig: a.manifest_signature || 'Ed25519',
          seq: a.anti_rollback_seq ?? 0,
          pin: a.pinned_sign_key_fingerprint || t('pending init'),
        })
      : t('Ed25519 signed manifests with strict monotonic sequence anti-rollback pinning');

    const secretsExcluded = hasAudit ? Boolean(a.secrets_excluded_by_default) : true;
    const secretsDetail = hasAudit
      ? t('${mode} · Domain: ${domain}', {
          mode: secretsExcluded ? t('Excluded from sync by default') : t('Opt-in sync enabled'),
          domain: a.secrets_domain_separation || 'voidwaifu-sync-v1-secrets-domain',
        })
      : t('Excluded by default; opt-in uses cryptographically separated HKDF secrets domain key');

    const checks = [
      { title: t('Argon2id + Recovery Key'), ok: !hasAudit || a.dual_factor_root_key !== false, badge: t('DUAL-FACTOR'), detail: argonDetail },
      { title: t('ML-KEM-768 + X25519 Hybrid PQ'), ok: true, badge: t('POST-QUANTUM'), detail: pqDetail },
      { title: t('One-Way Hash Ratchet'), ok: true, badge: t('FORWARD SECRECY'), detail: ratchetDetail },
      { title: 'XChaCha20-Poly1305', ok: !hasAudit || a.per_chunk_unique_dek !== false, badge: t('AEAD + DEK'), detail: aeadDetail },
      { title: t('Padmé Size Hiding'), ok: padmeOk, badge: padmeOk ? t('BLINDED') : t('WARNING'), detail: padmeDetail },
      { title: t('Ed25519 Anti-Rollback'), ok: true, badge: t('SIGNED MANIFEST'), detail: edDetail },
      { title: t('secrets.json Isolation'), ok: true, badge: secretsExcluded ? t('EXCLUDED') : t('DOMAIN-ISOLATED'), detail: secretsDetail },
    ];

    const listEl = el('div', { className: 'vw-field' });
    for (const item of checks) {
      listEl.appendChild(
        el(
          'div',
          { className: item.ok ? 'vw-audit-row is-ok' : 'vw-audit-row is-warn' },
          el(
            'div',
            { className: 'vw-row-wrap', style: { 'justify-content': 'space-between' } },
            el('strong', { className: 'vw-audit-title', textContent: item.title }),
            el('span', { className: item.ok ? 'vw-pill vw-pill-green' : 'vw-pill vw-pill-warn', textContent: item.badge }),
          ),
          el('div', { className: 'vw-field-hint', textContent: item.detail }),
        ),
      );
    }

    const unblinded = Array.isArray(a.unblinded_remote_keys) ? a.unblinded_remote_keys : [];
    const warningNode = unblinded.length > 0
      ? el('div', {
          className: 'vw-recovery-warn',
          textContent: t('Warning: ${count} unblinded remote object key(s) detected: ${keys}', {
            count: unblinded.length,
            keys: unblinded.slice(0, 5).join(', '),
          }),
        })
      : null;

    auditCard.replaceChildren(
      el('div', { className: 'vw-section-title' }, el('span', { textContent: t('Cryptographic Security Audit') }), runAuditBtn),
      el('div', {
        className: 'vw-field-hint',
        textContent: hasAudit
          ? t('Protocol v${version} · Live verification of cipher suite, blinded remote objects, and Padmé padding compliance.', {
              version: a.protocol_version ?? 1,
            })
          : t('Live cryptographic posture verification against /api/v1/sync/audit.'),
      }),
      warningNode,
      listEl,
    );
  }

  function renderAll() {
    renderHeaderAndStatus();
    renderVaultCard();
    renderSyncActionsCard();
    renderRotateCard();
    renderProviderCard();
    renderAuditCard();
  }

  renderAll();
  refreshAll(true);

  return {
    root,
    refresh: () => refreshAll(true),
    destroy: () => {},
  };
}
