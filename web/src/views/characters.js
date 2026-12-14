/**
 * VoidWaifu Character Gallery + Drag-and-Drop PNG/JSON Importer + Full V2/V3 Card Editor.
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
} from '../state.js';
import { t } from '../i18n.js';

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
 * Extracts normalized V2/V3 editable fields from either flat or nested `.data` character card objects.
 */
function normalizeCard(card) {
  const src = card || {};
  const d = src.data && typeof src.data === 'object' ? src.data : {};
  return {
    avatar: src.avatar || '',
    name: d.name ?? src.name ?? '',
    description: d.description ?? src.description ?? '',
    personality: d.personality ?? src.personality ?? '',
    scenario: d.scenario ?? src.scenario ?? '',
    first_mes: d.first_mes ?? src.first_mes ?? '',
    mes_example: d.mes_example ?? src.mes_example ?? '',
    system_prompt: d.system_prompt ?? src.system_prompt ?? '',
    post_history_instructions: d.post_history_instructions ?? src.post_history_instructions ?? '',
    creator_notes: d.creator_notes ?? src.creator_notes ?? src.creatorcomment ?? '',
    creator: d.creator ?? src.creator ?? '',
    character_version: d.character_version ?? src.character_version ?? '',
    tags: Array.isArray(d.tags) ? [...d.tags] : (Array.isArray(src.tags) ? [...src.tags] : []),
    alternate_greetings: Array.isArray(d.alternate_greetings)
      ? [...d.alternate_greetings]
      : (Array.isArray(src.alternate_greetings) ? [...src.alternate_greetings] : []),
    character_book: d.character_book || src.character_book || null,
    extensions: d.extensions || src.extensions || {},
    spec: src.spec || 'chara_card_v2',
    spec_version: src.spec_version || '2.0',
  };
}

/**
 * Creates a blank V2/V3 character card draft.
 */
function blankCard() {
  return normalizeCard({
    name: t('New Character'),
    description: '',
    personality: '',
    scenario: '',
    first_mes: '',
    mes_example: '',
    system_prompt: '',
    post_history_instructions: '',
    creator_notes: '',
    tags: [],
    alternate_greetings: [],
  });
}

export function createCharactersView() {
  let filterQuery = '';
  let selectedAvatar = store.activeCharacterAvatar || null;
  let draft = null;
  let isNewDraft = false;

  const root = el('div', { className: 'vw-view-split' });

  // ============================================================
  // Left Pane: Dropzone + Gallery List
  // ============================================================
  const leftPane = el('aside', { className: 'vw-pane-left' });

  const fileInput = el('input', {
    type: 'file',
    accept: '.png,.json',
    multiple: true,
    hidden: true,
  });

  const dropzone = el(
    'div',
    { className: 'vw-dropzone', role: 'button', tabIndex: 0 },
    el('div', { style: { 'font-weight': '700' }, textContent: t('Drop PNG / JSON Character Card') }),
    el('div', { className: 'vw-field-hint', textContent: t('Supports SillyTavern V1 / V2 / V3 cards') }),
  );

  dropzone.addEventListener('click', () => fileInput.click());
  dropzone.addEventListener('keydown', (ev) => {
    if (ev.key === 'Enter' || ev.key === ' ') {
      ev.preventDefault();
      fileInput.click();
    }
  });
  dropzone.addEventListener('dragover', (ev) => {
    ev.preventDefault();
    dropzone.classList.add('is-dragover');
  });
  dropzone.addEventListener('dragleave', () => dropzone.classList.remove('is-dragover'));
  dropzone.addEventListener('drop', async (ev) => {
    ev.preventDefault();
    dropzone.classList.remove('is-dragover');
    const files = Array.from(ev.dataTransfer?.files || []);
    await importFiles(files);
  });

  fileInput.addEventListener('change', async () => {
    const files = Array.from(fileInput.files || []);
    fileInput.value = '';
    await importFiles(files);
  });

  const searchInput = el('input', {
    type: 'search',
    className: 'vw-input',
    placeholder: t('Search characters or tags...'),
  });
  searchInput.addEventListener('input', () => {
    filterQuery = searchInput.value.trim().toLowerCase();
    renderGallery();
  });

  const newBtn = el('button', {
    type: 'button',
    className: 'vw-btn vw-btn-primary vw-btn-sm',
    textContent: `+ ${t('New Card')}`,
    onClick: () => {
      selectedAvatar = null;
      isNewDraft = true;
      draft = blankCard();
      renderGallery();
      renderEditor();
    },
  });

  const galleryList = el('div', { className: 'vw-scroll-list' });

  leftPane.appendChild(
    el('div', { className: 'vw-section-title' }, el('span', { textContent: t('Character Gallery') }), newBtn),
  );
  leftPane.appendChild(fileInput);
  leftPane.appendChild(dropzone);
  leftPane.appendChild(searchInput);
  leftPane.appendChild(galleryList);

  // ============================================================
  // Main Pane: Full V2 / V3 Card Editor
  // ============================================================
  const mainPane = el('main', { className: 'vw-pane-main' });

  root.appendChild(leftPane);
  root.appendChild(mainPane);

  async function importFiles(files) {
    if (!files.length) return;
    let lastAvatar = null;
    for (const file of files) {
      try {
        const res = await api.importCharacter(file);
        lastAvatar = res?.avatar || lastAvatar;
        showToast(t('Imported ${name}', { name: res?.name || file.name }), 'success');
      } catch (err) {
        showToast(`${file.name}: ${err.message || t('Import failed')}`, 'error');
      }
    }
    await refreshCharactersList(lastAvatar);
  }

  async function refreshCharactersList(selectAfter = null) {
    try {
      const res = await api.listCharacters();
      store.characters = unwrapArray(res, 'characters', 'items');
      emitState('characters');
      if (selectAfter) {
        await openCard(selectAfter);
      } else {
        renderGallery();
      }
    } catch (err) {
      showToast(err.message || t('Failed to refresh characters'), 'error');
    }
  }

  async function openCard(avatar) {
    if (!avatar) return;
    selectedAvatar = avatar;
    isNewDraft = false;
    renderGallery();
    try {
      const card = await api.getCharacter(avatar);
      draft = normalizeCard(card);
      renderEditor();
    } catch (err) {
      showToast(err.message || t('Failed to load character card'), 'error');
    }
  }

  function renderGallery() {
    const frag = document.createDocumentFragment();
    const list = store.characters.filter((c) => {
      if (!filterQuery) return true;
      const hay = `${c.name || ''} ${(c.tags || []).join(' ')} ${c.avatar || ''}`.toLowerCase();
      return hay.includes(filterQuery);
    });

    if (list.length === 0) {
      frag.appendChild(el('div', { className: 'vw-field-hint', textContent: t('No matching character cards.') }));
      galleryList.replaceChildren(frag);
      return;
    }

    for (const ch of list) {
      const active = !isNewDraft && ch.avatar === selectedAvatar;
      const thumb = el('img', {
        className: 'vw-char-thumb',
        loading: 'lazy',
        alt: '',
        src: ch.avatar ? api.getCharacterThumbUrl(ch.avatar) : '/assets/logo.svg',
      });
      thumb.addEventListener('error', () => {
        thumb.src = '/assets/logo.svg';
      });

      const hasBook = Boolean(ch.character_book || ch.data?.character_book || ch.has_world_info);
      const subText = Array.isArray(ch.tags) && ch.tags.length > 0 ? ch.tags.join(', ') : (ch.avatar || '');

      const btn = el(
        'button',
        {
          type: 'button',
          className: active ? 'vw-char-item is-active' : 'vw-char-item',
          onClick: () => openCard(ch.avatar),
        },
        thumb,
        el(
          'div',
          { className: 'vw-char-meta' },
          el('span', { className: 'vw-char-name', textContent: ch.name || ch.avatar }),
          el('span', { className: 'vw-char-sub', textContent: hasBook ? `◈ ${t('Lorebook')} · ${subText}` : subText }),
        ),
      );
      frag.appendChild(btn);
    }

    galleryList.replaceChildren(frag);
  }

  function makeTextareaField(label, hint, value, rows, onInput) {
    const ta = el('textarea', {
      className: 'vw-textarea',
      rows,
      value: String(value || ''),
    });
    ta.addEventListener('input', () => onInput(ta.value));
    return el(
      'div',
      { className: 'vw-field' },
      el(
        'label',
        { className: 'vw-field-label' },
        el('span', { textContent: label }),
        hint ? el('span', { className: 'vw-field-hint', textContent: hint }) : null,
      ),
      ta,
    );
  }

  function renderEditor() {
    if (!draft) {
      mainPane.replaceChildren(
        el(
          'div',
          { className: 'vw-empty' },
          el('div', { className: 'vw-empty-title', textContent: t('Character Card Editor (V2 / V3)') }),
          el('div', { textContent: t('Select a character card on the left, drop a PNG/JSON card, or create a new one.') }),
        ),
      );
      return;
    }

    const frag = document.createDocumentFragment();

    // Action Toolbar
    const openChatBtn = !isNewDraft && draft.avatar
      ? el('button', {
          type: 'button',
          className: 'vw-btn vw-btn-cyan',
          textContent: t('Open Chat'),
          onClick: () => {
            store.activeCharacterAvatar = draft.avatar;
            store.view = 'chat';
            emitState('view');
            emitState('characters');
          },
        })
      : null;

    const exportBtn = !isNewDraft && draft.avatar
      ? el('a', {
          className: 'vw-btn',
          href: api.getCharacterExportUrl(draft.avatar),
          download: draft.avatar.endsWith('.png') ? draft.avatar : `${draft.name || 'character'}.png`,
          textContent: t('Export PNG'),
        })
      : null;

    const deleteBtn = !isNewDraft && draft.avatar
      ? el('button', {
          type: 'button',
          className: 'vw-btn vw-btn-danger',
          textContent: t('Delete'),
          onClick: () => handleDeleteCard(),
        })
      : null;

    const saveBtn = el('button', {
      type: 'button',
      className: 'vw-btn vw-btn-primary',
      textContent: isNewDraft ? t('Create Character') : t('Save Card'),
      onClick: () => handleSaveCard(),
    });

    frag.appendChild(
      el(
        'div',
        { className: 'vw-section-title' },
        el('span', {
          textContent: isNewDraft
            ? t('New Character Card')
            : t('Editing: ${name}', { name: draft.name || draft.avatar }),
        }),
        el('div', { className: 'vw-row-wrap' }, openChatBtn, exportBtn, deleteBtn, saveBtn),
      ),
    );

    // Hero Section: Portrait + Identity + Tags + Embedded Lorebook Badge
    const portrait = el('img', {
      className: 'vw-char-portrait',
      alt: draft.name || t('Character portrait'),
      src: !isNewDraft && draft.avatar ? api.getCharacterAvatarUrl(draft.avatar) : '/assets/logo.svg',
    });
    portrait.addEventListener('error', () => {
      portrait.src = '/assets/logo.svg';
    });

    const nameInput = el('input', {
      type: 'text',
      className: 'vw-input',
      value: draft.name,
      placeholder: t('Character display name'),
    });
    nameInput.addEventListener('input', () => {
      draft.name = nameInput.value;
    });

    const tagsInput = el('input', {
      type: 'text',
      className: 'vw-input',
      value: draft.tags.join(', '),
      placeholder: t('fantasy, cyberpunk, assistant (comma-separated)'),
    });
    tagsInput.addEventListener('input', () => {
      draft.tags = tagsInput.value
        .split(',')
        .map((tag) => tag.trim())
        .filter(Boolean);
    });

    const creatorInput = el('input', {
      type: 'text',
      className: 'vw-input',
      value: draft.creator,
      placeholder: t('Creator handle (optional)'),
    });
    creatorInput.addEventListener('input', () => {
      draft.creator = creatorInput.value;
    });

    const versionInput = el('input', {
      type: 'text',
      className: 'vw-input',
      value: draft.character_version,
      placeholder: '1.0',
    });
    versionInput.addEventListener('input', () => {
      draft.character_version = versionInput.value;
    });

    const badgesRow = el('div', { className: 'vw-row-wrap' });
    badgesRow.appendChild(el('span', { className: 'vw-pill vw-pill-violet', textContent: draft.spec || 'chara_card_v2' }));
    if (draft.avatar) {
      badgesRow.appendChild(el('span', { className: 'vw-pill', textContent: draft.avatar }));
    }
    if (draft.character_book) {
      const entries = Array.isArray(draft.character_book.entries)
        ? draft.character_book.entries.length
        : Object.keys(draft.character_book.entries || {}).length;
      const bookBadge = el('button', {
        type: 'button',
        className: 'vw-pill vw-pill-cyan',
        textContent: `◈ ${t('Embedded character_book (${count} entries)', { count: entries })}`,
        onClick: () => openEmbeddedBookModal(draft.character_book),
      });
      badgesRow.appendChild(bookBadge);
    }

    const identityCol = el(
      'div',
      { className: 'vw-field', style: { flex: '1', 'min-width': '240px' } },
      badgesRow,
      el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Name') }), nameInput),
      el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Tags') }), tagsInput),
      el(
        'div',
        { className: 'vw-grid-2' },
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Creator') }), creatorInput),
        el('div', { className: 'vw-field' }, el('label', { className: 'vw-field-label', textContent: t('Card Version') }), versionInput),
      ),
    );

    frag.appendChild(el('div', { className: 'vw-card vw-char-hero' }, portrait, identityCol));

    // Core Prompt Fields
    const coreCard = el(
      'div',
      { className: 'vw-card vw-field' },
      el('div', { className: 'vw-section-title', textContent: t('Persona & Roleplay Definition') }),
      makeTextareaField(t('Description'), t('Supports {{char}} and {{user}} macros'), draft.description, 6, (v) => {
        draft.description = v;
      }),
      el(
        'div',
        { className: 'vw-grid-2' },
        makeTextareaField(t('Personality'), t('Core traits & temperament'), draft.personality, 4, (v) => {
          draft.personality = v;
        }),
        makeTextareaField(t('Scenario'), t('Current setting & context'), draft.scenario, 4, (v) => {
          draft.scenario = v;
        }),
      ),
      makeTextareaField(t('First Message (Greeting #1)'), t('Sent automatically when starting a new chat'), draft.first_mes, 5, (v) => {
        draft.first_mes = v;
      }),
      makeTextareaField(t('Example Dialogue (mes_example)'), t('Use <START> blocks for style anchoring'), draft.mes_example, 5, (v) => {
        draft.mes_example = v;
      }),
    );
    frag.appendChild(coreCard);

    // Alternate Greetings
    const altWrap = el('div', { className: 'vw-field' });
    const renderAltGreetings = () => {
      const altFrag = document.createDocumentFragment();
      if (draft.alternate_greetings.length === 0) {
        altFrag.appendChild(el('div', { className: 'vw-field-hint', textContent: t('No alternate greetings configured.') }));
      }
      draft.alternate_greetings.forEach((greeting, idx) => {
        const ta = el('textarea', {
          className: 'vw-textarea',
          rows: 3,
          value: String(greeting || ''),
        });
        ta.addEventListener('input', () => {
          draft.alternate_greetings[idx] = ta.value;
        });
        altFrag.appendChild(
          el(
            'div',
            { className: 'vw-field' },
            el(
              'div',
              { className: 'vw-field-label' },
              el('span', { textContent: t('Alternate Greeting #${index}', { index: idx + 1 }) }),
              el('button', {
                type: 'button',
                className: 'vw-btn vw-btn-xs vw-btn-danger',
                textContent: t('Remove'),
                onClick: () => {
                  draft.alternate_greetings.splice(idx, 1);
                  renderAltGreetings();
                },
              }),
            ),
            ta,
          ),
        );
      });
      altWrap.replaceChildren(altFrag);
    };
    renderAltGreetings();

    frag.appendChild(
      el(
        'div',
        { className: 'vw-card vw-field' },
        el(
          'div',
          { className: 'vw-section-title' },
          el('span', { textContent: t('Alternate Greetings') }),
          el('button', {
            type: 'button',
            className: 'vw-btn vw-btn-xs vw-btn-cyan',
            textContent: `+ ${t('Add Greeting')}`,
            onClick: () => {
              draft.alternate_greetings.push('');
              renderAltGreetings();
            },
          }),
        ),
        altWrap,
      ),
    );

    // Advanced Overrides (V2 / V3)
    const advCard = el(
      'div',
      { className: 'vw-card vw-field' },
      el('div', { className: 'vw-section-title', textContent: t('V2 / V3 Prompt Overrides & Creator Notes') }),
      makeTextareaField(t('System Prompt Override'), t('Overrides Main Prompt when non-empty'), draft.system_prompt, 4, (v) => {
        draft.system_prompt = v;
      }),
      makeTextareaField(t('Post-History Instructions'), t('Injected after chat history (jailbreak slot)'), draft.post_history_instructions, 3, (v) => {
        draft.post_history_instructions = v;
      }),
      makeTextareaField(t('Creator Notes'), t('Metadata only (not sent to LLM)'), draft.creator_notes, 3, (v) => {
        draft.creator_notes = v;
      }),
    );
    frag.appendChild(advCard);

    mainPane.replaceChildren(frag);
  }

  function openEmbeddedBookModal(book) {
    const body = el('div', { className: 'vw-field' });
    const entries = Array.isArray(book.entries) ? book.entries : Object.values(book.entries || {});
    body.appendChild(
      el('div', {
        className: 'vw-field-hint',
        textContent: t('Book "${name}" — ${count} entries', {
          name: book.name || t('Embedded Lorebook'),
          count: entries.length,
        }),
      }),
    );
    for (const entry of entries.slice(0, 50)) {
      const keys = Array.isArray(entry.keys) ? entry.keys : (Array.isArray(entry.key) ? entry.key : []);
      body.appendChild(
        el(
          'div',
          { className: 'vw-inspector-msg' },
          el(
            'div',
            { className: 'vw-row-wrap' },
            el('span', { className: 'vw-pill vw-pill-cyan', textContent: entry.comment || entry.name || t('Entry') }),
            el('span', {
              className: 'vw-field-hint',
              textContent: t('Keys: ${keys}', { keys: keys.join(', ') || t('(constant)') }),
            }),
          ),
          el('pre', { className: 'vw-inspector-pre', textContent: String(entry.content || '') }),
        ),
      );
    }
    const closeBtn = el('button', { type: 'button', className: 'vw-btn vw-btn-primary', textContent: t('Close') });
    const modal = openModal({
      title: t('Embedded Character Lorebook'),
      body,
      footer: [closeBtn],
      large: true,
    });
    closeBtn.addEventListener('click', modal.close);
  }

  async function handleSaveCard() {
    if (!draft) return;
    if (!draft.name.trim()) {
      showToast(t('Character name is required'), 'warn');
      return;
    }

    const payload = {
      avatar: draft.avatar,
      spec: draft.spec || 'chara_card_v2',
      spec_version: draft.spec_version || '2.0',
      name: draft.name.trim(),
      description: draft.description,
      personality: draft.personality,
      scenario: draft.scenario,
      first_mes: draft.first_mes,
      mes_example: draft.mes_example,
      creator_notes: draft.creator_notes,
      system_prompt: draft.system_prompt,
      post_history_instructions: draft.post_history_instructions,
      alternate_greetings: draft.alternate_greetings,
      tags: draft.tags,
      creator: draft.creator,
      character_version: draft.character_version,
      character_book: draft.character_book || undefined,
      extensions: draft.extensions || {},
    };

    try {
      const saved = await api.saveCharacter(payload);
      const nextAvatar = saved?.avatar || draft.avatar;
      showToast(t('Saved "${name}"', { name: draft.name }), 'success');
      await refreshCharactersList(nextAvatar);
    } catch (err) {
      showToast(err.message || t('Failed to save character card'), 'error');
    }
  }

  async function handleDeleteCard() {
    if (!draft || !draft.avatar) return;
    const ok = await showConfirm({
      title: t('Delete Character'),
      message: t('Delete "${name}"? Saved chats will be preserved unless also deleted.', {
        name: draft.name || draft.avatar,
      }),
      confirmText: t('Delete Character'),
      danger: true,
    });
    if (!ok) return;

    try {
      await api.deleteCharacter(draft.avatar, false);
      showToast(t('Deleted "${name}"', { name: draft.name || draft.avatar }), 'info');
      if (store.activeCharacterAvatar === draft.avatar) {
        store.activeCharacterAvatar = null;
        store.activeCharacter = null;
      }
      selectedAvatar = null;
      draft = null;
      await refreshCharactersList(null);
      renderEditor();
    } catch (err) {
      showToast(err.message || t('Delete failed'), 'error');
    }
  }

  const unsub = onState('characters', () => {
    renderGallery();
  });

  renderGallery();
  if (selectedAvatar) {
    openCard(selectedAvatar);
  } else if (store.characters.length > 0) {
    openCard(store.characters[0].avatar);
  } else {
    renderEditor();
  }

  return {
    root,
    refresh: () => renderGallery(),
    destroy: () => unsub(),
  };
}
