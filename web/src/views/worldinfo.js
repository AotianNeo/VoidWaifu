/**
 * VoidWaifu World Info Lorebook Manager + Live Scan Debugger.
 * Compatible with SillyTavern World Info JSON schema (entries map, keys, keysecondary,
 * selectiveLogic, constant, position, depth, order, disable).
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
  getGlobalActiveWorlds,
} from '../state.js';
import { t } from '../i18n.js';

function getPositionOptions() {
  return [
    { value: 0, label: t('0 · Before Char Defs') },
    { value: 1, label: t('1 · After Char Defs') },
    { value: 2, label: t('2 · Top of Author Note') },
    { value: 3, label: t('3 · Bottom of Author Note') },
    { value: 4, label: t('4 · @ Depth in Chat') },
  ];
}

function getSelectiveLogicOptions() {
  return [
    { value: 0, label: t('AND ANY (match any secondary key)') },
    { value: 1, label: t('NOT ALL (exclude if all secondary match)') },
    { value: 2, label: t('NOT ANY (exclude if any secondary match)') },
    { value: 3, label: t('AND ALL (must match all secondary keys)') },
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

function getEntriesArray(book) {
  if (!book || !book.entries) return [];
  if (Array.isArray(book.entries)) return book.entries;
  return Object.values(book.entries).sort((a, b) => (a.uid ?? 0) - (b.uid ?? 0));
}

function setEntriesFromArray(book, list) {
  const map = {};
  list.forEach((entry, idx) => {
    const uid = Number.isInteger(entry.uid) ? entry.uid : idx;
    entry.uid = uid;
    map[String(uid)] = entry;
  });
  book.entries = map;
}

function parseKeyList(raw) {
  return String(raw || '')
    .split(',')
    .map((k) => k.trim())
    .filter(Boolean);
}

export function createWorldInfoView() {
  let selectedBook = store.activeWorldName || null;
  let bookData = null;
  let entryFilter = '';
  let matchedUids = new Set();
  let lastScanResult = null;

  const root = el('div', { className: 'vw-view-split' });

  // ============================================================
  // Left Pane: Lorebook List & Global Activation Toggles
  // ============================================================
  const leftPane = el('aside', { className: 'vw-pane-left' });
  const booksListEl = el('div', { className: 'vw-scroll-list' });

  const newBookBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-primary vw-btn-sm',
    textContent: `+ ${t('New Book')}`,
    onClick: () => handleCreateBook(),
  });

  leftPane.appendChild(
    el('div', { className: 'vw-section-title' }, el('span', { textContent: t('World Info Books') }), newBookBtn),
  );
  leftPane.appendChild(
    el('div', { className: 'vw-field-hint', textContent: t('Toggle Active to include globally in chat prompts.') }),
  );
  leftPane.appendChild(booksListEl);

  // ============================================================
  // Center Pane: Entries Manager
  // ============================================================
  const mainPane = el('main', { className: 'vw-pane-main' });

  // ============================================================
  // Right Pane: Live Scan Debugger
  // ============================================================
  const rightPane = el('aside', { className: 'vw-pane-right' });

  const scanInput = el('textarea', {
    className: 'vw-textarea',
    rows: 6,
    placeholder: t('Paste sample chat text to test keyword triggering, secondary logic, constant entries, and token budget...'),
  });

  const scanDepthInput = el('input', { type: 'number', className: 'vw-input', min: 1, max: 100, value: '4' });
  const scanBudgetInput = el('input', { type: 'number', className: 'vw-input', min: 64, max: 65536, value: '2048' });
  const scanCaseCheck = el('input', { type: 'checkbox' });
  const scanWholeCheck = el('input', { type: 'checkbox', checked: true });

  const scanResultsEl = el('div', { className: 'vw-field' });

  const runScanBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-cyan',
    textContent: `▶ ${t('Run Live Scan')}`,
    onClick: () => handleRunScan(),
  });

  rightPane.appendChild(
    el('div', { className: 'vw-section-title' }, el('span', { textContent: t('Live Scan Debugger') }), runScanBtn),
  );
  rightPane.appendChild(
    el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Sample Input Text') }), scanInput),
  );
  rightPane.appendChild(
    el(
      'div',
      { className: 'vw-grid-2' },
      el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Scan Depth') }), scanDepthInput),
      el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Token Budget') }), scanBudgetInput),
    ),
  );
  rightPane.appendChild(
    el(
      'div',
      { className: 'vw-row-wrap' },
      el('label', { className: 'vw-toggle' }, scanCaseCheck, t('Case Sensitive')),
      el('label', { className: 'vw-toggle' }, scanWholeCheck, t('Whole Words')),
    ),
  );
  rightPane.appendChild(scanResultsEl);

  root.appendChild(leftPane);
  root.appendChild(mainPane);
  root.appendChild(rightPane);

  // ============================================================
  // Operations
  // ============================================================
  async function reloadWorldsList(selectName = null) {
    try {
      const res = await api.listWorlds();
      const raw = unwrapArray(res, 'worlds', 'books', 'items');
      store.worlds = raw.map((w) => (typeof w === 'string' ? w : (w.name || w.file || ''))).filter(Boolean);
      emitState('worlds');
      if (selectName) {
        await openBook(selectName);
      } else {
        renderBookList();
      }
    } catch (err) {
      showToast(err.message || t('Failed to list World Info books'), 'error');
    }
  }

  async function openBook(name) {
    if (!name) return;
    selectedBook = name;
    store.activeWorldName = name;
    matchedUids.clear();
    lastScanResult = null;
    renderBookList();
    renderScanResults();
    try {
      const data = await api.getWorld(name);
      bookData = data && typeof data === 'object' ? data : { entries: {} };
      if (!bookData.entries || typeof bookData.entries !== 'object') {
        bookData.entries = {};
      }
      store.activeWorldData = bookData;
      renderEntriesPane();
    } catch (err) {
      showToast(err.message || t('Failed to load lorebook'), 'error');
    }
  }

  async function toggleGlobalActive(name, enabled) {
    const current = new Set(getGlobalActiveWorlds());
    if (enabled) current.add(name);
    else current.delete(name);
    const nextList = Array.from(current);

    const wiSettings = {
      ...(store.settings.world_info_settings || {}),
      world_info: {
        ...((store.settings.world_info_settings && store.settings.world_info_settings.world_info) || {}),
        globalSelect: nextList,
      },
    };
    try {
      const updated = await api.patchSettings({ world_info_settings: wiSettings });
      if (updated && typeof updated === 'object') {
        store.settings = { ...store.settings, ...updated };
      } else {
        store.settings.world_info_settings = wiSettings;
      }
      emitState('settings');
      renderBookList();
      showToast(
        enabled
          ? t('Activated "${name}" globally', { name })
          : t('Deactivated "${name}"', { name }),
        'info',
      );
    } catch (err) {
      showToast(err.message || t('Failed to update active World Info'), 'error');
    }
  }

  async function handleCreateBook() {
    const name = await showPromptModal({
      title: t('Create World Info Book'),
      label: t('Lorebook name'),
      placeholder: t('e.g. Eldoria_Lore'),
      confirmText: t('Create'),
    });
    if (!name) return;
    const clean = name.replace(/\.json$/i, '').trim();
    if (!clean) return;
    try {
      await api.saveWorld(clean, { entries: {} });
      showToast(t('Created lorebook "${name}"', { name: clean }), 'success');
      await reloadWorldsList(clean);
    } catch (err) {
      showToast(err.message || t('Failed to create lorebook'), 'error');
    }
  }

  async function handleDeleteBook() {
    if (!selectedBook) return;
    const ok = await showConfirm({
      title: t('Delete Lorebook'),
      message: t('Permanently delete World Info book "${name}"?', { name: selectedBook }),
      confirmText: t('Delete Book'),
      danger: true,
    });
    if (!ok) return;
    try {
      await api.deleteWorld(selectedBook);
      showToast(t('Deleted "${name}"', { name: selectedBook }), 'info');
      selectedBook = null;
      bookData = null;
      await reloadWorldsList(null);
      renderEntriesPane();
    } catch (err) {
      showToast(err.message || t('Failed to delete lorebook'), 'error');
    }
  }

  async function handleSaveBook() {
    if (!selectedBook || !bookData) return;
    try {
      await api.saveWorld(selectedBook, bookData);
      showToast(t('Saved "${name}"', { name: selectedBook }), 'success');
    } catch (err) {
      showToast(err.message || t('Failed to save lorebook'), 'error');
    }
  }

  function handleAddEntry() {
    if (!bookData) return;
    const entries = getEntriesArray(bookData);
    const maxUid = entries.reduce((acc, item) => Math.max(acc, Number(item.uid) || 0), -1);
    const newEntry = {
      uid: maxUid + 1,
      key: [],
      keysecondary: [],
      comment: t('Entry #${num}', { num: maxUid + 2 }),
      content: '',
      constant: false,
      selective: true,
      selectiveLogic: 0,
      order: 100,
      position: 0,
      depth: 4,
      disable: false,
      probability: 100,
      useProbability: true,
    };
    entries.unshift(newEntry);
    setEntriesFromArray(bookData, entries);
    renderEntriesPane();
  }

  async function handleRunScan() {
    const sample = scanInput.value.trim();
    if (!sample && !selectedBook) {
      showToast(t('Enter sample text or select a lorebook'), 'warn');
      return;
    }

    const activeWorlds = selectedBook ? [selectedBook] : getGlobalActiveWorlds();
    try {
      const res = await api.scanWorld({
        worlds: activeWorlds,
        book: bookData || undefined,
        text: sample,
        messages: sample ? [{ role: 'user', content: sample }] : [],
        scan_depth: Number(scanDepthInput.value) || 4,
        token_budget: Number(scanBudgetInput.value) || 2048,
        case_sensitive: scanCaseCheck.checked,
        match_whole_words: scanWholeCheck.checked,
      });

      const matches = unwrapArray(res, 'matches', 'matched', 'entries', 'results');
      lastScanResult = {
        matches,
        totalTokens: res?.total_tokens ?? res?.token_count ?? matches.reduce((s, m) => s + (Number(m.tokens) || 0), 0),
        budget: res?.token_budget ?? (Number(scanBudgetInput.value) || 2048),
      };

      matchedUids = new Set(matches.map((m) => Number(m.uid)));
      renderScanResults();
      renderEntriesPane();
      showToast(t('Scan matched ${count} entries', { count: matches.length }), 'success');
    } catch (err) {
      showToast(err.message || t('World Info scan failed'), 'error');
    }
  }

  // ============================================================
  // Rendering
  // ============================================================
  function renderBookList() {
    const frag = document.createDocumentFragment();
    const globalActive = new Set(getGlobalActiveWorlds());

    if (store.worlds.length === 0) {
      frag.appendChild(el('div', { className: 'vw-field-hint', textContent: t('No World Info books yet.') }));
      booksListEl.replaceChildren(frag);
      return;
    }

    for (const name of store.worlds) {
      const isSelected = name === selectedBook;
      const isGlobal = globalActive.has(name);

      const activeCheck = el('input', {
        type: 'checkbox',
        checked: isGlobal,
        title: t('Toggle global active status'),
      });
      activeCheck.addEventListener('click', (ev) => ev.stopPropagation());
      activeCheck.addEventListener('change', () => toggleGlobalActive(name, activeCheck.checked));

      const item = el(
        'div',
        {
          className: isSelected ? 'vw-wi-book-item is-active' : 'vw-wi-book-item',
          onClick: () => openBook(name),
        },
        el(
          'div',
          { className: 'vw-row', style: { 'min-width': '0' } },
          activeCheck,
          el('span', {
            className: 'vw-char-name',
            textContent: name,
          }),
        ),
        isGlobal ? el('span', { className: 'vw-pill vw-pill-green', textContent: t('ACTIVE') }) : null,
      );
      frag.appendChild(item);
    }

    booksListEl.replaceChildren(frag);
  }

  function renderEntriesPane() {
    if (!selectedBook || !bookData) {
      mainPane.replaceChildren(
        el(
          'div',
          { className: 'vw-empty' },
          el('div', { className: 'vw-empty-title', textContent: t('World Info Lorebooks') }),
          el('div', { textContent: t('Select or create a World Info book to edit keyword-triggered lore entries.') }),
        ),
      );
      return;
    }

    const entries = getEntriesArray(bookData);
    const filtered = entries.filter((entry) => {
      if (!entryFilter) return true;
      const hay = `${entry.comment || ''} ${(entry.key || []).join(' ')} ${(entry.keysecondary || []).join(' ')} ${entry.content || ''}`.toLowerCase();
      return hay.includes(entryFilter);
    });

    const frag = document.createDocumentFragment();

    const filterInput = el('input', {
      type: 'search',
      className: 'vw-input',
      placeholder: t('Filter entries by title, keyword, or content...'),
      value: entryFilter,
    });
    filterInput.addEventListener('input', () => {
      entryFilter = filterInput.value.trim().toLowerCase();
      renderEntriesListOnly(entriesContainer);
    });

    frag.appendChild(
      el(
        'div',
        { className: 'vw-section-title' },
        el('span', { textContent: t('${name} (${count} entries)', { name: selectedBook, count: entries.length }) }),
        el(
          'div',
          { className: 'vw-row-wrap' },
          el('button', {
            type: 'button',
            className: 'vw-btn vw-btn-sm vw-btn-cyan',
            textContent: `+ ${t('Add Entry')}`,
            onClick: handleAddEntry,
          }),
          el('button', {
            type: 'button',
            className: 'vw-btn vw-btn-sm vw-btn-primary',
            textContent: t('Save Book'),
            onClick: handleSaveBook,
          }),
          el('button', {
            type: 'button',
            className: 'vw-btn vw-btn-sm vw-btn-danger',
            textContent: t('Delete Book'),
            onClick: handleDeleteBook,
          }),
        ),
      ),
    );

    frag.appendChild(filterInput);

    const entriesContainer = el('div', { className: 'vw-field' });
    renderEntriesListOnly(entriesContainer, filtered);
    frag.appendChild(entriesContainer);

    mainPane.replaceChildren(frag);
  }

  function renderEntriesListOnly(container, prefiltered = null) {
    const entries = prefiltered || getEntriesArray(bookData).filter((entry) => {
      if (!entryFilter) return true;
      const hay = `${entry.comment || ''} ${(entry.key || []).join(' ')} ${(entry.keysecondary || []).join(' ')} ${entry.content || ''}`.toLowerCase();
      return hay.includes(entryFilter);
    });

    const frag = document.createDocumentFragment();
    if (entries.length === 0) {
      frag.appendChild(el('div', { className: 'vw-field-hint', textContent: t('No entries match the current filter.') }));
      container.replaceChildren(frag);
      return;
    }

    for (const entry of entries) {
      frag.appendChild(buildEntryCard(entry));
    }
    container.replaceChildren(frag);
  }

  function buildEntryCard(entry) {
    const isMatched = matchedUids.has(Number(entry.uid));
    const cardClasses = ['vw-wi-entry-card'];
    if (entry.disable) cardClasses.push('is-disabled');
    if (isMatched) cardClasses.push('is-matched');

    const card = el('div', { className: cardClasses.join(' ') });

    const enabledCheck = el('input', { type: 'checkbox', checked: !entry.disable });
    enabledCheck.addEventListener('change', () => {
      entry.disable = !enabledCheck.checked;
      card.classList.toggle('is-disabled', entry.disable);
    });

    const constantCheck = el('input', { type: 'checkbox', checked: Boolean(entry.constant) });
    constantCheck.addEventListener('change', () => {
      entry.constant = constantCheck.checked;
    });

    const commentInput = el('input', {
      type: 'text',
      className: 'vw-input',
      value: String(entry.comment || ''),
      placeholder: t('Entry title / memo'),
    });
    commentInput.addEventListener('input', () => {
      entry.comment = commentInput.value;
    });

    const keysInput = el('input', {
      type: 'text',
      className: 'vw-input vw-mono',
      value: Array.isArray(entry.key) ? entry.key.join(', ') : '',
      placeholder: t('Primary keys: dragon, eldoria, /regex/i'),
    });
    keysInput.addEventListener('input', () => {
      entry.key = parseKeyList(keysInput.value);
    });

    const secKeysInput = el('input', {
      type: 'text',
      className: 'vw-input vw-mono',
      value: Array.isArray(entry.keysecondary) ? entry.keysecondary.join(', ') : '',
      placeholder: t('Optional secondary filter keys'),
    });
    secKeysInput.addEventListener('input', () => {
      entry.keysecondary = parseKeyList(secKeysInput.value);
    });

    const logicSelect = el('select', { className: 'vw-select' });
    for (const opt of getSelectiveLogicOptions()) {
      const optEl = el('option', { value: String(opt.value), textContent: opt.label });
      if (Number(entry.selectiveLogic ?? 0) === opt.value) optEl.selected = true;
      logicSelect.appendChild(optEl);
    }
    logicSelect.addEventListener('change', () => {
      entry.selectiveLogic = Number(logicSelect.value);
      entry.selective = true;
    });

    const posSelect = el('select', { className: 'vw-select' });
    for (const opt of getPositionOptions()) {
      const optEl = el('option', { value: String(opt.value), textContent: opt.label });
      if (Number(entry.position ?? 0) === opt.value) optEl.selected = true;
      posSelect.appendChild(optEl);
    }
    posSelect.addEventListener('change', () => {
      entry.position = Number(posSelect.value);
    });

    const depthInput = el('input', {
      type: 'number',
      className: 'vw-input vw-mono',
      min: 0,
      max: 999,
      value: String(entry.depth ?? 4),
    });
    depthInput.addEventListener('input', () => {
      entry.depth = Number(depthInput.value) || 0;
    });

    const orderInput = el('input', {
      type: 'number',
      className: 'vw-input vw-mono',
      min: 0,
      max: 9999,
      value: String(entry.order ?? 100),
    });
    orderInput.addEventListener('input', () => {
      entry.order = Number(orderInput.value) || 0;
    });

    const contentArea = el('textarea', {
      className: 'vw-textarea',
      rows: 4,
      value: String(entry.content || ''),
      placeholder: t('Lore text injected when entry activates...'),
    });
    contentArea.addEventListener('input', () => {
      entry.content = contentArea.value;
    });

    const deleteEntryBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-xs vw-btn-danger',
      textContent: t('Delete'),
      onClick: async () => {
        const ok = await showConfirm({
          title: t('Delete Entry'),
          message: t('Remove lore entry "${name}"?', { name: entry.comment || `#${entry.uid}` }),
          confirmText: t('Remove'),
          danger: true,
        });
        if (!ok) return;
        const next = getEntriesArray(bookData).filter((item) => item.uid !== entry.uid);
        setEntriesFromArray(bookData, next);
        renderEntriesPane();
      },
    });

    const topBar = el(
      'div',
      { className: 'vw-row-wrap', style: { 'justify-content': 'space-between' } },
      el(
        'div',
        { className: 'vw-row-wrap' },
        el('label', { className: 'vw-toggle' }, enabledCheck, t('Enabled')),
        el('label', { className: 'vw-toggle' }, constantCheck, t('Constant')),
        el('span', { className: 'vw-pill', textContent: `UID ${entry.uid}` }),
        isMatched ? el('span', { className: 'vw-pill vw-pill-cyan', textContent: t('MATCHED') }) : null,
      ),
      deleteEntryBtn,
    );

    card.appendChild(topBar);
    card.appendChild(
      el(
        'div',
        { className: 'vw-grid-2' },
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Title / Memo') }), commentInput),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Primary Keys') }), keysInput),
      ),
    );
    card.appendChild(
      el(
        'div',
        { className: 'vw-grid-2' },
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Secondary Keys') }), secKeysInput),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Selective Logic') }), logicSelect),
      ),
    );
    card.appendChild(
      el(
        'div',
        { className: 'vw-grid-3' },
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Position') }), posSelect),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Depth (@D)') }), depthInput),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Order (Priority)') }), orderInput),
      ),
    );
    card.appendChild(
      el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Content') }), contentArea),
    );

    return card;
  }

  function renderScanResults() {
    const frag = document.createDocumentFragment();
    if (!lastScanResult) {
      frag.appendChild(
        el('div', {
          className: 'vw-field-hint',
          textContent: t('Click Run Live Scan to inspect matched entries, trigger keywords, and token cost.'),
        }),
      );
      scanResultsEl.replaceChildren(frag);
      return;
    }

    frag.appendChild(
      el(
        'div',
        { className: 'vw-row-wrap' },
        el('span', { className: 'vw-pill vw-pill-cyan', textContent: t('Matched: ${count}', { count: lastScanResult.matches.length }) }),
        el('span', {
          className: 'vw-pill vw-pill-magenta',
          textContent: t('Tokens: ${used} / ${budget}', { used: lastScanResult.totalTokens, budget: lastScanResult.budget }),
        }),
      ),
    );

    if (lastScanResult.matches.length === 0) {
      frag.appendChild(el('div', { className: 'vw-field-hint', textContent: t('No entries triggered for this input.') }));
    } else {
      for (const hit of lastScanResult.matches) {
        frag.appendChild(
          el(
            'div',
            { className: 'vw-scan-hit' },
            el(
              'div',
              { className: 'vw-row-wrap', style: { 'justify-content': 'space-between' } },
              el('strong', { textContent: hit.comment || t('Entry #${num}', { num: hit.uid }) }),
              el('span', { className: 'vw-pill vw-pill-violet', textContent: t('${count} tok', { count: hit.tokens ?? 0 }) }),
            ),
            el(
              'div',
              { className: 'vw-row-wrap' },
              el('span', {
                className: 'vw-pill vw-pill-green',
                textContent: hit.constant
                  ? t('CONSTANT')
                  : t('Key: ${key}', { key: hit.matched_key || hit.keyword || t('matched') }),
              }),
              el('span', {
                className: 'vw-field-hint',
                textContent: t('pos ${pos} · order ${order}', { pos: hit.position ?? 0, order: hit.order ?? 100 }),
              }),
            ),
            el('div', { className: 'vw-field-hint', textContent: String(hit.content || '').slice(0, 140) }),
          ),
        );
      }
    }

    scanResultsEl.replaceChildren(frag);
  }

  const unsubs = [
    onState('worlds', renderBookList),
    onState('settings', renderBookList),
  ];

  renderBookList();
  renderScanResults();
  if (selectedBook) {
    openBook(selectedBook);
  } else if (store.worlds.length > 0) {
    openBook(store.worlds[0]);
  } else {
    renderEntriesPane();
  }

  return {
    root,
    refresh: () => {
      renderBookList();
      renderEntriesPane();
    },
    destroy: () => {
      for (const fn of unsubs) fn();
    },
  };
}
