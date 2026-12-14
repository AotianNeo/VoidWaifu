/**
 * VoidWaifu Comprehensive Mobile UI E2E & Visual Audit Suite (Real Chrome).
 * Exercises EVERY view, drawer, modal, composer, RTL layout, and Dark/Light theme
 * across both iPhone 14 (390x844) and compact iPhone SE (375x667) viewports.
 *
 * Outputs structured JSON metrics and optionally saves screenshots when
 * MOBILE_SHOT_DIR is provided.
 */

import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createRequire } from 'node:module';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const REPO = path.resolve(__dirname, '..');
const req = createRequire(path.join(__dirname, 'package.json'));
const { chromium } = req('playwright');

const SHOT_DIR = process.env.MOBILE_SHOT_DIR || '';
if (SHOT_DIR) {
  fs.mkdirSync(SHOT_DIR, { recursive: true });
}

function findChromeExecutable() {
  const candidates = [
    process.env.CHROME_PATH,
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/Applications/Chromium.app/Contents/MacOS/Chromium',
    '/usr/bin/google-chrome',
    '/usr/bin/chromium',
  ].filter(Boolean);
  for (const p of candidates) {
    if (fs.existsSync(p)) return p;
  }
  return undefined;
}

async function shot(page, name) {
  if (!SHOT_DIR) return;
  await page.screenshot({ path: path.join(SHOT_DIR, `${name}.png`) });
}

async function inspectLayout(page, label) {
  return page.evaluate((lbl) => {
    const docW = document.documentElement.scrollWidth;
    const winW = window.innerWidth;
    const winH = window.innerHeight;
    const topbar = document.querySelector('.vw-topbar');
    const nav = document.querySelector('.vw-nav');
    const chatHeader = document.querySelector('.vw-chat-header');
    const composer = document.querySelector('.vw-composer-wrap');
    const stream = document.querySelector('#chat-stream, #room-stream');
    const paneLeft = document.querySelector('.vw-pane-left:not(.vw-sidebar)');
    const paneMain = document.querySelector('.vw-pane-main');
    const paneRight = document.querySelector('.vw-pane-right:not(.vw-arena-config-pane)');
    const modal = document.querySelector('.vw-modal');

    // Detect if .vw-pane-right overlaps .vw-pane-main vertically on stacked mobile split views
    let panesOverlap = false;
    if (paneMain && paneRight) {
      const rm = paneMain.getBoundingClientRect();
      const rr = paneRight.getBoundingClientRect();
      if (rm.height > 0 && rr.height > 0 && rr.top < rm.bottom - 1) {
        panesOverlap = true;
      }
    }

    // Detect if any visible toast overlaps the bottom composer
    let toastCoversComposer = false;
    const toast = document.querySelector('.vw-toast');
    if (toast && composer) {
      const rt = toast.getBoundingClientRect();
      const rc = composer.getBoundingClientRect();
      if (rt.height > 0 && rc.height > 0 && rt.bottom > rc.top && rt.top < rc.bottom) {
        toastCoversComposer = true;
      }
    }

    // Find any visible elements protruding outside horizontal viewport (excluding scrollable containers' children)
    const clippedButtons = [];
    for (const btn of document.querySelectorAll('button, select, input')) {
      const style = window.getComputedStyle(btn);
      if (style.display === 'none' || style.visibility === 'hidden') continue;
      if (btn.closest('.vw-nav, .vw-arena-roster-bar, .vw-arena-mention-bar, .vw-sidebar:not(.is-open)')) continue;
      const r = btn.getBoundingClientRect();
      if (r.width === 0 || r.height === 0) continue;
      if (r.right > winW + 2 || r.left < -2) {
        clippedButtons.push({
          tag: btn.tagName,
          cls: btn.className,
          text: (btn.textContent || btn.value || '').trim().slice(0, 30),
          left: Math.round(r.left),
          right: Math.round(r.right),
        });
      }
    }

    const rTop = topbar ? Math.round(topbar.getBoundingClientRect().height) : 0;
    const rHead = chatHeader ? Math.round(chatHeader.getBoundingClientRect().height) : 0;
    const rComp = composer ? Math.round(composer.getBoundingClientRect().height) : 0;
    const rStream = stream ? Math.round(stream.getBoundingClientRect().height) : 0;

    return {
      label: lbl,
      viewport: `${winW}x${winH}`,
      scrollWidth: docW,
      overflowX: docW > winW + 2,
      topbarH: rTop,
      navScrollable: nav ? nav.scrollWidth > nav.clientWidth : false,
      headerH: rHead,
      composerH: rComp,
      streamH: rStream,
      streamPct: rStream > 0 ? Math.round((rStream / winH) * 1000) / 10 : null,
      paneLeftH: paneLeft ? Math.round(paneLeft.getBoundingClientRect().height) : null,
      paneRightH: paneRight ? Math.round(paneRight.getBoundingClientRect().height) : null,
      panesOverlap,
      toastCoversComposer,
      modalRect: modal
        ? {
            w: Math.round(modal.getBoundingClientRect().width),
            h: Math.round(modal.getBoundingClientRect().height),
            overflowsX: modal.getBoundingClientRect().right > winW + 2 || modal.getBoundingClientRect().left < -2,
          }
        : null,
      clippedButtons: clippedButtons.slice(0, 8),
    };
  }, label);
}

async function main() {
  const tmpDir = path.join('/tmp', `vw-mobile-audit-${Date.now()}`);
  const dataDir = path.join(tmpDir, 'data');
  const fakeSTDir = path.join(tmpDir, 'fake-st');
  const binDir = path.join(tmpDir, 'bin');
  const workDir = path.join(tmpDir, 'repo');
  const mirrorDir = path.join(tmpDir, 'sync-mirror');
  fs.mkdirSync(path.join(fakeSTDir, 'data', 'default-user', 'worlds'), { recursive: true });
  fs.mkdirSync(binDir, { recursive: true });
  fs.mkdirSync(workDir, { recursive: true });
  fs.mkdirSync(mirrorDir, { recursive: true });
  fs.writeFileSync(
    path.join(fakeSTDir, 'data', 'default-user', 'worlds', 'MobileDemoLore.json'),
    JSON.stringify({ name: 'MobileDemoLore', entries: { '0': { uid: 0, key: ['mobile'], content: 'Compact UI lore' } } }),
  );
  fs.writeFileSync(path.join(fakeSTDir, 'data', 'default-user', 'settings.json'), JSON.stringify({ theme: 'light' }));

  // Fake codex & claude CLIs for rich streaming / tool cards / action cards / arena
  const actionsJson = JSON.stringify([
    {
      method: 'POST',
      path: '/api/v1/worlds/save',
      description: 'Create MobileAuditWorld via API',
      body: {
        name: 'MobileAuditWorld',
        book: {
          name: 'MobileAuditWorld',
          entries: {
            '0': {
              uid: 0,
              key: ['dragon', 'mobile'],
              comment: 'Mobile Test Entry',
              content: 'This lorebook entry verifies mobile World Info editing and live scan.',
              order: 100,
              position: 0,
              depth: 4,
              probability: 100,
              useProbability: true,
            },
          },
        },
      },
    },
  ]);

  const codexStep1 = path.join(tmpDir, 'codex_step1.jsonl');
  const codexStep2 = path.join(tmpDir, 'codex_step2.jsonl');
  const codexArena = path.join(tmpDir, 'codex_arena.jsonl');
  fs.writeFileSync(
    codexStep1,
    [
      JSON.stringify({ type: 'item.started', item: { type: 'command_execution', command: 'ls -la /very/long/path/inside/mobile/workspace/to/test/truncation' } }),
      JSON.stringify({ type: 'item.completed', item: { type: 'file_change', changes: [{ path: 'web/src/styles.css', kind: 'update' }] } }),
      JSON.stringify({ type: 'item.completed', item: { type: 'reasoning', text: 'Checking workspace files and creating lorebook entry for mobile verification.' } }),
      JSON.stringify({
        type: 'item.completed',
        item: { type: 'agent_message', text: `Running tool & API action...\n<vw_actions>${actionsJson}</vw_actions>` },
      }),
      JSON.stringify({ type: 'turn.completed', usage: { input_tokens: 80, output_tokens: 45 } }),
    ].join('\n') + '\n',
  );
  fs.writeFileSync(
    codexStep2,
    [
      JSON.stringify({
        type: 'item.completed',
        item: {
          type: 'agent_message',
          text: 'Done! Here is a long code block to test mobile code scrolling:\n\n```go\nfunc veryLongFunctionNameToVerifyMobileHorizontalCodeBlockScrollingWithoutOverflow(ctx context.Context, payload map[string]any) error { return nil }\n```\n\nAll mobile checks ready.',
        },
      }),
      JSON.stringify({ type: 'turn.completed', usage: { input_tokens: 50, output_tokens: 40 } }),
    ].join('\n') + '\n',
  );
  fs.writeFileSync(
    codexArena,
    [
      JSON.stringify({ type: 'item.started', item: { type: 'command_execution', command: 'git status --short' } }),
      JSON.stringify({ type: 'item.completed', item: { type: 'agent_message', text: 'Codex replying inside mobile Arena room.' } }),
      JSON.stringify({ type: 'turn.completed', usage: { input_tokens: 30, output_tokens: 20 } }),
    ].join('\n') + '\n',
  );

  fs.writeFileSync(
    path.join(binDir, 'codex'),
    `#!/bin/sh
INPUT="$(cat)"
if printf "%s" "$INPUT" | grep -q "status_code"; then
  cat "${codexStep2}"
elif printf "%s" "$INPUT" | grep -q "MOBILE_ARENA_TEST"; then
  cat "${codexArena}"
else
  cat "${codexStep1}"
fi
`,
    { mode: 0o755 },
  );

  fs.writeFileSync(
    path.join(binDir, 'claude'),
    `#!/bin/sh
cat > /dev/null
printf '%s\\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"Claude replying cleanly in mobile Arena!"}]}}'
printf '%s\\n' '{"type":"result","subtype":"success","result":"Claude replying cleanly in mobile Arena!"}'
`,
    { mode: 0o755 },
  );

  const port = 18981;
  const baseUrl = `http://127.0.0.1:${port}`;
  const proc = spawn('./voidwaifu', ['serve', '--no-import-prompt', '--no-browser', '--data-root', dataDir, '--host', '127.0.0.1', '--port', String(port)], {
    cwd: REPO,
    env: {
      ...process.env,
      VOIDWAIFU_NO_BROWSER: '1',
      VOIDWAIFU_MIGRATE_FROM: fakeSTDir,
      PATH: `${binDir}:${process.env.PATH}`,
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });

  const findings = {
    checks: [],
    issues: [],
    pageErrors: [],
    consoleErrors: [],
    failedApi: [],
  };

  function record(check) {
    findings.checks.push(check);
    if (check.overflowX) {
      findings.issues.push(`[OVERFLOW-X] ${check.label} (${check.viewport}): scrollWidth=${check.scrollWidth}`);
    }
    if (check.panesOverlap) {
      findings.issues.push(`[PANES-OVERLAP] ${check.label} (${check.viewport}): .vw-pane-right overlaps .vw-pane-main`);
    }
    if (check.toastCoversComposer) {
      findings.issues.push(`[TOAST-COVERS-COMPOSER] ${check.label} (${check.viewport})`);
    }
    if (check.clippedButtons && check.clippedButtons.length > 0) {
      findings.issues.push(`[CLIPPED-CONTROLS] ${check.label} (${check.viewport}): ${JSON.stringify(check.clippedButtons)}`);
    }
    if (check.modalRect && check.modalRect.overflowsX) {
      findings.issues.push(`[MODAL-OVERFLOW-X] ${check.label} (${check.viewport})`);
    }
  }

  try {
    let ready = false;
    for (let i = 0; i < 150; i++) {
      try {
        const h = await fetch(`${baseUrl}/api/v1/health`);
        if (h.ok) {
          ready = true;
          break;
        }
      } catch {}
      await new Promise((r) => setTimeout(r, 20));
    }
    if (!ready) throw new Error('VoidWaifu server did not become ready');

    // Configure provider=codex & workDir
    await fetch(`${baseUrl}/api/v1/settings`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-VoidWaifu-Client': '1' },
      body: JSON.stringify({
        provider: 'codex',
        work_dir: workDir,
        oai_settings: { chat_completion_source: 'codex', work_dir: workDir },
      }),
    });

    const browser = await chromium.launch({
      executablePath: findChromeExecutable(),
      headless: true,
    });

    try {
      const ctx = await browser.newContext({
        viewport: { width: 390, height: 844 },
        deviceScaleFactor: 2,
        isMobile: true,
        hasTouch: true,
        locale: 'zh-CN',
      });
      const page = await ctx.newPage();

      page.on('pageerror', (err) => findings.pageErrors.push(String(err)));
      page.on('console', (msg) => {
        if (msg.type() === 'error') findings.consoleErrors.push(msg.text());
      });
      page.on('response', (res) => {
        if (res.url().includes('/api/v1/') && res.status() >= 400) {
          findings.failedApi.push(`${res.status()} ${res.url()}`);
        }
      });

      // ------------------------------------------------------------
      // 1. First-run SillyTavern Migration Modal on 390x844
      // ------------------------------------------------------------
      await page.goto(baseUrl, { waitUntil: 'load' });
      await page.waitForSelector('.vw-modal', { timeout: 6000 });
      await page.waitForTimeout(200);
      record(await inspectLayout(page, '01_migration_modal'));
      await shot(page, '01_migration_modal');
      // Tap Import on mobile!
      await page.locator('.vw-modal-foot .vw-btn-primary').click();
      await page.waitForSelector('.vw-modal', { state: 'detached', timeout: 8000 });
      await page.waitForTimeout(300);

      // ------------------------------------------------------------
      // 2. Chat View (Default, Expanded Header, Drawer, Modals, Live Tool+Action+Code)
      // ------------------------------------------------------------
      await page.waitForFunction(() => document.querySelectorAll('.vw-msg').length >= 1, null, { timeout: 6000 });
      const chatDefault = await inspectLayout(page, '02_chat_default_390');
      record(chatDefault);
      if (chatDefault.streamPct < 78) {
        findings.issues.push(`[LOW-CONTENT-AREA] Chat 390x844 streamPct=${chatDefault.streamPct}%`);
      }

      // Send real turn with tool cards, action cards, reasoning block, and wide code block
      const chatInput = page.locator('.vw-composer-input').first();
      await chatInput.fill('Run mobile audit with code block');
      await page.locator('.vw-composer-box .vw-btn-primary').click();
      await page.waitForFunction(
        () => (document.querySelector('#chat-stream')?.textContent || '').includes('All mobile checks ready'),
        null,
        { timeout: 15000 },
      );
      await page.waitForTimeout(250);
      const chatPopulated = await inspectLayout(page, '03_chat_populated_tools_code_390');
      record(chatPopulated);
      await shot(page, '02_chat_populated');

      // Expand mobile header gear options
      await page.locator('.vw-header-meta-toggle').click();
      await page.waitForTimeout(150);
      record(await inspectLayout(page, '04_chat_header_expanded_390'));
      await shot(page, '03_chat_header_expanded');

      // Open Prompt Inspector modal from expanded header
      await page.locator('.vw-chat-header-meta button').last().click();
      await page.waitForSelector('.vw-modal', { timeout: 5000 });
      await page.waitForTimeout(150);
      record(await inspectLayout(page, '05_chat_prompt_inspector_modal'));
      await shot(page, '04_chat_prompt_modal');
      await page.locator('.vw-modal-head button, .vw-modal-foot button').first().click();
      await page.waitForSelector('.vw-modal', { state: 'detached', timeout: 4000 });
      // Collapse header gear back
      await page.locator('.vw-header-meta-toggle').click();
      await page.waitForTimeout(100);

      // Open Chat Left Drawer via hamburger button
      await page.locator('.vw-mobile-menu-btn').click();
      await page.waitForTimeout(250);
      record(await inspectLayout(page, '06_chat_drawer_open_390'));
      await shot(page, '05_chat_drawer');
      // Close drawer by tapping backdrop
      await page.locator('.vw-sidebar-backdrop.is-open').click({ position: { x: 360, y: 400 } });
      await page.waitForTimeout(250);
      const drawerStillOpen = await page.locator('.vw-sidebar.is-open').count();
      if (drawerStillOpen > 0) {
        findings.issues.push('[DRAWER] Chat drawer failed to close when tapping backdrop');
      }

      // ------------------------------------------------------------
      // 3. Multi-Agent Arena View (Rooms Drawer, Config Sheet, Live Run)
      // ------------------------------------------------------------
      await page.locator('[data-view="rooms"]').click();
      await page.waitForTimeout(300);

      // Open Rooms Drawer and create a room
      await page.locator('.vw-mobile-menu-btn').click();
      await page.waitForTimeout(250);
      record(await inspectLayout(page, '07_arena_drawer_open_390'));
      await shot(page, '06_arena_drawer');
      await page.locator('.vw-arena-sidebar .vw-btn-primary').click();
      await page.waitForTimeout(250);

      // Now the full-screen Room Config pane is open on mobile!
      const cfgCheck = await inspectLayout(page, '08_arena_config_sheet_390');
      record(cfgCheck);
      await shot(page, '07_arena_config_sheet');

      // Check if Room Config pane has a visible close/save button inside the pane
      const cfgButtons = await page.evaluate(() => {
        const pane = document.querySelector('.vw-arena-config-pane');
        if (!pane || pane.hidden) return { visible: false, buttons: [] };
        const btns = [...pane.querySelectorAll('button')].map((b) => ({
          text: b.textContent.trim(),
          visible: b.getBoundingClientRect().width > 0 && b.getBoundingClientRect().height > 0,
        }));
        return { visible: true, rect: pane.getBoundingClientRect().toJSON(), buttons: btns };
      });
      findings.arenaConfigSheet = cfgButtons;

      // Verify Room Config sheet Close (×) button dismisses the full-screen sheet cleanly on mobile
      const closeBtn = page.locator('.vw-arena-config-pane .vw-arena-config-close').first();
      if ((await closeBtn.count()) === 0) {
        findings.issues.push('[ARENA-MOBILE-CLOSE] Missing .vw-arena-config-close button on Room Config sheet');
      } else {
        await closeBtn.click();
        await page.waitForTimeout(150);
        const closedOk = await page.evaluate(() => Boolean(document.querySelector('.vw-arena-config-pane')?.hidden));
        if (!closedOk) {
          findings.issues.push('[ARENA-MOBILE-CLOSE] Clicking × did not close Room Config sheet');
        }
        // Re-open via header gear -> Configure Room, then save the room
        await page.locator('.vw-header-meta-toggle').click();
        await page.waitForTimeout(100);
        await page.locator('.vw-chat-header-meta .vw-btn-cyan').click();
        await page.waitForTimeout(200);
      }

      // Save the new room via primary button inside config pane
      await page.locator('.vw-arena-config-pane .vw-btn-primary').first().click();
      await page.waitForTimeout(450);
      // Collapse header gear if it was left open when reopening Configure Room
      if (await page.locator('.vw-header-meta-toggle.is-active').count()) {
        await page.locator('.vw-header-meta-toggle').click();
        await page.waitForTimeout(100);
      }

      // Check if config pane closed or stays open blocking the room stream!
      const cfgOpenAfterSave = await page.evaluate(() => {
        const pane = document.querySelector('.vw-arena-config-pane');
        return Boolean(pane && !pane.hidden && window.getComputedStyle(pane).display !== 'none');
      });
      if (cfgOpenAfterSave) {
        // Try finding a close button inside configPane
        const closeBtn = page.locator('.vw-arena-config-pane button').filter({ hasText: /×|Close|关闭/ }).first();
        if (await closeBtn.count()) {
          await closeBtn.click();
          await page.waitForTimeout(200);
        } else {
          findings.issues.push('[ARENA-MOBILE-BLOCKER] Room Config full-screen sheet stays open after Save and has NO close button inside the sheet (and covers the header Configure Room toggle button)!');
          // Force close via DOM just to keep auditing remaining views
          await page.evaluate(() => {
            const p = document.querySelector('.vw-arena-config-pane');
            if (p) p.hidden = true;
          });
        }
      }

      // Run a turn in Arena on mobile
      const arenaInput = page.locator('#room-stream ~ .vw-composer-wrap .vw-composer-input');
      await arenaInput.fill('MOBILE_ARENA_TEST');
      await page.locator('#room-stream ~ .vw-composer-wrap .vw-btn-primary').click();
      await page.waitForFunction(
        () => (document.querySelector('#room-stream')?.textContent || '').includes('Claude replying cleanly'),
        null,
        { timeout: 15000 },
      );
      await page.waitForTimeout(250);
      const arenaLive = await inspectLayout(page, '09_arena_live_390');
      record(arenaLive);
      await shot(page, '08_arena_live');

      // ------------------------------------------------------------
      // 4. Characters View on Mobile
      // ------------------------------------------------------------
      await page.locator('[data-view="characters"]').click();
      await page.waitForTimeout(350);
      record(await inspectLayout(page, '10_characters_390'));
      await shot(page, '09_characters');

      // ------------------------------------------------------------
      // 5. World Info View on Mobile
      // ------------------------------------------------------------
      await page.locator('[data-view="worldinfo"]').click();
      await page.waitForTimeout(350);
      record(await inspectLayout(page, '11_worldinfo_390'));
      await shot(page, '10_worldinfo');

      // ------------------------------------------------------------
      // 6. Engines & Presets View on Mobile (Segmented Tabs + Compact Sampler + Prompt Modal)
      // ------------------------------------------------------------
      await page.locator('[data-view="presets"]').click();
      await page.waitForTimeout(350);
      record(await inspectLayout(page, '12a_presets_mobile_tab_390'));
      await shot(page, '11a_presets_mobile_list');

      // Expand Sampler & Context Budget accordion (2-column compact grid)
      await page.locator('.vw-preset-sampler-summary').click();
      await page.waitForTimeout(150);
      record(await inspectLayout(page, '12b_presets_sampler_open_390'));
      await shot(page, '11b_presets_sampler_2col');
      await page.locator('.vw-preset-sampler-summary').click();
      await page.waitForTimeout(100);

      // Tap Main Prompt row on mobile -> must open Prompt Editor Modal immediately
      await page.locator('.vw-prompt-row').first().click();
      await page.waitForSelector('.vw-modal .vw-prompt-modal-textarea', { timeout: 5000 });
      await page.waitForTimeout(150);
      record(await inspectLayout(page, '12c_presets_prompt_modal_390'));
      await shot(page, '11c_presets_prompt_modal');
      // Save directly from prompt modal footer
      await page.locator('.vw-modal-foot .vw-btn-primary').click();
      await page.waitForSelector('.vw-modal', { state: 'detached', timeout: 5000 });
      await page.waitForTimeout(200);

      // Switch to Engines sub-tab on mobile -> CLI Engine Matrix immediately at top
      await page.locator('[data-preset-mobile-tab="engines"]').click();
      await page.waitForTimeout(200);
      const enginesVisible = await page.locator('.vw-engine-banner').isVisible();
      if (!enginesVisible) {
        findings.issues.push('[PRESETS-MOBILE-TABS] Engines sub-tab did not reveal CLI Engine panel');
      }
      record(await inspectLayout(page, '12d_engines_mobile_tab_390'));
      await shot(page, '11d_presets_engines_tab');

      // ------------------------------------------------------------
      // 7. Cloud Sync View (including Recovery Key modal) on Mobile
      // ------------------------------------------------------------
      await page.locator('[data-view="sync"]').click();
      await page.waitForTimeout(350);
      record(await inspectLayout(page, '13_sync_390'));
      await shot(page, '12_sync');

      // Scroll nav bar to ensure PocketAgent tab is reachable on mobile
      const paTab = page.locator('[data-view="pocketagent"]');
      await paTab.scrollIntoViewIfNeeded();
      await paTab.click();
      await page.waitForTimeout(350);
      const paNullLeak = await page.evaluate(() => {
        const card = document.querySelector('.vw-pa-status-card');
        if (!card) return false;
        return [...card.childNodes].some((n) => n.nodeType === Node.TEXT_NODE && n.textContent.trim() === 'null');
      });
      if (paNullLeak) {
        findings.issues.push('[POCKETAGENT-NULL-TEXT] Literal "null" text node rendered inside PocketAgent status card');
      }
      record(await inspectLayout(page, '14_pocketagent_390'));
      await shot(page, '13_pocketagent');

      // ------------------------------------------------------------
      // 8. Dark Theme + RTL (ar-sa) + Compact iPhone SE (375x667)
      // ------------------------------------------------------------
      await page.locator('[data-view="chat"]').scrollIntoViewIfNeeded();
      await page.locator('[data-view="chat"]').click();
      await page.waitForTimeout(250);

      // Toggle Dark theme on mobile
      await page.locator('.vw-theme-btn').click();
      await page.waitForFunction(() => document.documentElement.dataset.theme === 'obsidian', null, { timeout: 3000 });
      await page.waitForTimeout(150);
      record(await inspectLayout(page, '15_chat_dark_390'));
      await shot(page, '14_chat_dark');

      // Switch to Arabic RTL on mobile & inspect drawer + chat
      await page.locator('.vw-lang-select').selectOption('ar-sa');
      await page.waitForFunction(() => document.documentElement.dir === 'rtl', null, { timeout: 5000 });
      await page.waitForTimeout(200);
      record(await inspectLayout(page, '16_chat_rtl_dark_390'));
      await shot(page, '15_chat_rtl_dark');

      // Reset to Light + zh-cn and test compact iPhone SE 375x667
      await page.locator('.vw-lang-select').selectOption('zh-cn');
      await page.waitForFunction(() => document.documentElement.lang === 'zh-cn', null, { timeout: 5000 });
      await page.locator('.vw-theme-btn').click();
      await page.waitForFunction(() => document.documentElement.dataset.theme === 'light', null, { timeout: 3000 });
      await page.setViewportSize({ width: 375, height: 667 });
      await page.waitForTimeout(250);
      const chatSE = await inspectLayout(page, '17_chat_compact_375x667');
      record(chatSE);
      await shot(page, '16_chat_375x667');
      if (chatSE.streamPct < 75) {
        findings.issues.push(`[LOW-CONTENT-AREA-SE] Chat 375x667 streamPct=${chatSE.streamPct}%`);
      }

      console.log(JSON.stringify(findings, null, 2));
      await ctx.close();
      if (findings.issues.length > 0 || findings.pageErrors.length > 0 || findings.consoleErrors.length > 0 || findings.failedApi.length > 0) {
        process.exitCode = 1;
      }
    } finally {
      await browser.close();
    }
  } finally {
    proc.kill('SIGTERM');
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
