/**
 * Safe, XSS-resistant Markdown renderer built exclusively with pure DOM APIs.
 * Avoids raw HTML string injection sinks completely.
 */

import { showToast } from './state.js';

/**
 * Validates that a link URL uses strictly http:// or https://.
 * Rejects javascript:, data:, vbscript:, file:, etc.
 * @param {string} rawUrl
 * @returns {string|null}
 */
function sanitizeHref(rawUrl) {
  const trimmed = String(rawUrl || '').trim();
  if (!trimmed) return null;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return parsed.href;
    }
  } catch {
    return null;
  }
  return null;
}

/**
 * Splits out inline <think>...</think> reasoning blocks safely via plain string scan.
 * @param {string} text
 * @returns {{ reasoning: string, body: string, thinkingOpen: boolean }}
 */
export function extractInlineThink(text) {
  const src = String(text ?? '');
  const openTag = '<think>';
  const closeTag = '</think>';
  const start = src.indexOf(openTag);
  if (start === -1) {
    return { reasoning: '', body: src, thinkingOpen: false };
  }
  const end = src.indexOf(closeTag, start + openTag.length);
  if (end === -1) {
    return {
      reasoning: src.slice(start + openTag.length).trim(),
      body: src.slice(0, start).trim(),
      thinkingOpen: true,
    };
  }
  const reasoning = src.slice(start + openTag.length, end).trim();
  const body = (src.slice(0, start) + src.slice(end + closeTag.length)).trim();
  return { reasoning, body, thinkingOpen: false };
}

/**
 * Builds a collapsible <details> block for reasoning / chain-of-thought.
 * @param {string} reasoningText
 * @param {{ open?: boolean, streaming?: boolean, label?: string }} [opts]
 * @returns {HTMLDetailsElement}
 */
export function renderReasoningDetails(reasoningText, opts = {}) {
  const details = document.createElement('details');
  details.className = 'vw-reasoning';
  if (opts.open || opts.streaming) {
    details.open = true;
  }

  const summary = document.createElement('summary');
  const marker = document.createElement('span');
  marker.textContent = opts.streaming ? '◈ THINKING...' : '◈ REASONING';
  summary.appendChild(marker);

  if (opts.label) {
    const meta = document.createElement('span');
    meta.className = 'vw-field-hint';
    meta.textContent = opts.label;
    summary.appendChild(meta);
  }
  details.appendChild(summary);

  const body = document.createElement('div');
  body.className = 'vw-reasoning-body vw-md';
  body.appendChild(renderMarkdown(reasoningText));
  details.appendChild(body);

  return details;
}

/**
 * Parses inline Markdown syntax into safe DOM nodes (linear scan, no ReDoS).
 * Supports: escape, inline code, links (http/https only), bold+italic, bold, italic, strikethrough.
 * @param {string} text
 * @returns {DocumentFragment}
 */
function renderInline(text) {
  const frag = document.createDocumentFragment();
  const str = String(text ?? '');
  const len = str.length;
  let i = 0;
  let buf = '';

  const flushBuf = () => {
    if (buf.length > 0) {
      frag.appendChild(document.createTextNode(buf));
      buf = '';
    }
  };

  while (i < len) {
    const ch = str[i];

    // Backslash escape for Markdown punctuation
    if (ch === '\\' && i + 1 < len && '\\`*_{}[]()#+-.!~'.includes(str[i + 1])) {
      buf += str[i + 1];
      i += 2;
      continue;
    }

    // Inline code: `code`
    if (ch === '`') {
      const closeIdx = str.indexOf('`', i + 1);
      if (closeIdx !== -1 && closeIdx > i + 1) {
        flushBuf();
        const codeEl = document.createElement('code');
        codeEl.textContent = str.slice(i + 1, closeIdx);
        frag.appendChild(codeEl);
        i = closeIdx + 1;
        continue;
      }
    }

    // Safe link: [label](https://...)
    if (ch === '[') {
      const closeBracket = str.indexOf(']', i + 1);
      if (closeBracket !== -1 && str[closeBracket + 1] === '(') {
        const closeParen = str.indexOf(')', closeBracket + 2);
        if (closeParen !== -1) {
          const label = str.slice(i + 1, closeBracket);
          const rawUrl = str.slice(closeBracket + 2, closeParen);
          const safeHref = sanitizeHref(rawUrl);
          if (safeHref) {
            flushBuf();
            const anchor = document.createElement('a');
            anchor.setAttribute('href', safeHref);
            anchor.setAttribute('target', '_blank');
            anchor.setAttribute('rel', 'noopener noreferrer nofollow');
            anchor.appendChild(renderInline(label));
            frag.appendChild(anchor);
            i = closeParen + 1;
            continue;
          }
        }
      }
    }

    // Bold + Italic: ***text***
    if (ch === '*' && str.startsWith('***', i)) {
      const closeIdx = str.indexOf('***', i + 3);
      if (closeIdx !== -1 && closeIdx > i + 3) {
        flushBuf();
        const strong = document.createElement('strong');
        const em = document.createElement('em');
        em.appendChild(renderInline(str.slice(i + 3, closeIdx)));
        strong.appendChild(em);
        frag.appendChild(strong);
        i = closeIdx + 3;
        continue;
      }
    }

    // Bold: **text** or __text__
    if ((ch === '*' && str[i + 1] === '*') || (ch === '_' && str[i + 1] === '_')) {
      const delim = ch + ch;
      const closeIdx = str.indexOf(delim, i + 2);
      if (closeIdx !== -1 && closeIdx > i + 2) {
        flushBuf();
        const strong = document.createElement('strong');
        strong.appendChild(renderInline(str.slice(i + 2, closeIdx)));
        frag.appendChild(strong);
        i = closeIdx + 2;
        continue;
      }
    }

    // Strikethrough: ~~text~~
    if (ch === '~' && str[i + 1] === '~') {
      const closeIdx = str.indexOf('~~', i + 2);
      if (closeIdx !== -1 && closeIdx > i + 2) {
        flushBuf();
        const del = document.createElement('del');
        del.appendChild(renderInline(str.slice(i + 2, closeIdx)));
        frag.appendChild(del);
        i = closeIdx + 2;
        continue;
      }
    }

    // Italic: *text* or _text_ (avoid splitting snake_case words for _)
    if (ch === '*' || (ch === '_' && (i === 0 || !/[A-Za-z0-9]/.test(str[i - 1])))) {
      const closeIdx = findClosingSingleDelim(str, i + 1, ch);
      if (closeIdx !== -1 && closeIdx > i + 1) {
        flushBuf();
        const em = document.createElement('em');
        em.appendChild(renderInline(str.slice(i + 1, closeIdx)));
        frag.appendChild(em);
        i = closeIdx + 1;
        continue;
      }
    }

    buf += ch;
    i += 1;
  }

  flushBuf();
  return frag;
}

function findClosingSingleDelim(str, start, delim) {
  let pos = start;
  while (pos < str.length) {
    const idx = str.indexOf(delim, pos);
    if (idx === -1) return -1;
    if (str[idx - 1] === '\\') {
      pos = idx + 1;
      continue;
    }
    if (delim === '_' && idx + 1 < str.length && /[A-Za-z0-9]/.test(str[idx + 1])) {
      pos = idx + 1;
      continue;
    }
    if (str[idx + 1] === delim) {
      pos = idx + 2;
      continue;
    }
    return idx;
  }
  return -1;
}

/**
 * Builds a fenced code block node with language badge and Copy button.
 * @param {string} lang
 * @param {string} code
 * @returns {HTMLDivElement}
 */
function createCodeBlock(lang, code) {
  const wrap = document.createElement('div');
  wrap.className = 'vw-code-block';

  const head = document.createElement('div');
  head.className = 'vw-code-head';

  const langSpan = document.createElement('span');
  langSpan.textContent = lang || 'code';
  head.appendChild(langSpan);

  const copyBtn = document.createElement('button');
  copyBtn.type = 'button';
  copyBtn.className = 'vw-btn vw-btn-xs';
  copyBtn.textContent = 'Copy';
  copyBtn.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(code);
      copyBtn.textContent = 'Copied';
      showToast('Code copied to clipboard', 'success');
      setTimeout(() => {
        copyBtn.textContent = 'Copy';
      }, 1400);
    } catch {
      showToast('Clipboard copy failed', 'error');
    }
  });
  head.appendChild(copyBtn);
  wrap.appendChild(head);

  const pre = document.createElement('pre');
  pre.className = 'vw-code-pre';
  const codeEl = document.createElement('code');
  codeEl.textContent = code;
  pre.appendChild(codeEl);
  wrap.appendChild(pre);

  return wrap;
}

/**
 * Parses full Markdown text into a safe DocumentFragment using only DOM creation APIs.
 * @param {string} source
 * @returns {DocumentFragment}
 */
export function renderMarkdown(source) {
  const frag = document.createDocumentFragment();
  const normalized = String(source ?? '').replace(/\r\n?/g, '\n');
  if (!normalized.trim()) {
    return frag;
  }

  const lines = normalized.split('\n');
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];

    // Skip blank lines
    if (!line.trim()) {
      i += 1;
      continue;
    }

    // Fenced code block: ```lang
    const fenceMatch = line.match(/^```([A-Za-z0-9_+-]*)\s*$/);
    if (fenceMatch) {
      const lang = fenceMatch[1] || '';
      const codeLines = [];
      i += 1;
      while (i < lines.length && !lines[i].startsWith('```')) {
        codeLines.push(lines[i]);
        i += 1;
      }
      if (i < lines.length && lines[i].startsWith('```')) {
        i += 1;
      }
      frag.appendChild(createCodeBlock(lang, codeLines.join('\n')));
      continue;
    }

    // Horizontal rule
    if (/^\s*(?:---+|\*\*\*+|___+)\s*$/.test(line)) {
      frag.appendChild(document.createElement('hr'));
      i += 1;
      continue;
    }

    // ATX Heading (# to ######)
    const headingMatch = line.match(/^(#{1,6})\s+(.+?)\s*#*$/);
    if (headingMatch) {
      const level = headingMatch[1].length;
      const h = document.createElement(`h${level}`);
      h.appendChild(renderInline(headingMatch[2]));
      frag.appendChild(h);
      i += 1;
      continue;
    }

    // Blockquote
    if (/^\s*>\s?/.test(line)) {
      const quoteLines = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i])) {
        quoteLines.push(lines[i].replace(/^\s*>\s?/, ''));
        i += 1;
      }
      const bq = document.createElement('blockquote');
      bq.appendChild(renderMarkdown(quoteLines.join('\n')));
      frag.appendChild(bq);
      continue;
    }

    // Unordered list
    if (/^\s*[-*+]\s+/.test(line)) {
      const ul = document.createElement('ul');
      while (i < lines.length && /^\s*[-*+]\s+/.test(lines[i])) {
        const li = document.createElement('li');
        li.appendChild(renderInline(lines[i].replace(/^\s*[-*+]\s+/, '')));
        ul.appendChild(li);
        i += 1;
      }
      frag.appendChild(ul);
      continue;
    }

    // Ordered list
    if (/^\s*\d+\.\s+/.test(line)) {
      const ol = document.createElement('ol');
      while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
        const li = document.createElement('li');
        li.appendChild(renderInline(lines[i].replace(/^\s*\d+\.\s+/, '')));
        ol.appendChild(li);
        i += 1;
      }
      frag.appendChild(ol);
      continue;
    }

    // Paragraph (gather until blank line or next block construct)
    const paraLines = [];
    while (
      i < lines.length &&
      lines[i].trim() !== '' &&
      !lines[i].startsWith('```') &&
      !/^(#{1,6})\s+/.test(lines[i]) &&
      !/^\s*>\s?/.test(lines[i]) &&
      !/^\s*[-*+]\s+/.test(lines[i]) &&
      !/^\s*\d+\.\s+/.test(lines[i]) &&
      !/^\s*(?:---+|\*\*\*+|___+)\s*$/.test(lines[i])
    ) {
      paraLines.push(lines[i]);
      i += 1;
    }

    const p = document.createElement('p');
    for (let idx = 0; idx < paraLines.length; idx += 1) {
      if (idx > 0) {
        p.appendChild(document.createElement('br'));
      }
      p.appendChild(renderInline(paraLines[idx]));
    }
    frag.appendChild(p);
  }

  return frag;
}
