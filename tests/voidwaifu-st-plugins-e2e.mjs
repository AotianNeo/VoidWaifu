// Run from the repository after building ./voidwaifu. Only the external LLM CLI is substituted.
import { spawn, execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createRequire } from 'node:module';

import http from 'node:http';
import { once } from 'node:events';
import { setTimeout as delay } from 'node:timers/promises';
import { strict as check } from 'node:assert';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const REPO = path.resolve(__dirname, '..');
const req = createRequire(path.join(__dirname, 'package.json'));
const { chromium } = req('playwright');

function assert(cond, msg) {
  if (!cond) {
    throw new Error(`ASSERTION FAILED: ${msg}`);
  }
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

const extension = `
import { eventSource, event_types, setExtensionPrompt, extension_prompt_types, extension_prompt_roles, saveSettingsDebounced, substituteParams } from '../../../../script.js';
import { setGlobalVariable, getGlobalVariable, deleteGlobalVariable, existsGlobalVariable } from '../../../variables.js';
import { extension_settings, getContext, renderExtensionTemplateAsync } from '../../../extensions.js';
import { SlashCommandParser } from '../../../slash-commands/SlashCommandParser.js';
import { SlashCommand } from '../../../slash-commands/SlashCommand.js';
import { Popup, POPUP_TYPE } from '../../../popup.js';

const settings = extension_settings.st_test_ext ??= { enabled: true };
const test = window.__stTestExt = {
  setGlobalVariable, getGlobalVariable, deleteGlobalVariable, existsGlobalVariable,
  seedFirst: window.seedImported, events: [], interceptCount: 0, initial: settings.enabled,
  character: () => substituteParams('{{char}}'),
  async probe() {
    const results = [];
    for (const method of ['GET', 'PUT', 'DELETE']) {
      const response = await fetch('/api/plugins/echo-plugin/' + (method === 'GET' ? 'ping' : 'state'), {
        method,
        headers: method === 'GET' ? {} : {
          'Content-Type': 'application/json',
          'X-CSRF-Token': getContext().getRequestHeaders()['X-CSRF-Token'] || '',
        },
        body: method === 'PUT' ? JSON.stringify({ ok: true }) : undefined,
      });
      if (!response.ok) throw Error(method + ' ' + response.status);
      results.push(await response.json());
    }
    return results;
  },
};
saveSettingsDebounced();
$('#extensions_settings').append(await renderExtensionTemplateAsync('third-party/st-test-ext', 'settings'));
$('#st-test-ext-enabled').prop('checked', settings.enabled).on('change', function () {
  settings.enabled = this.checked;
  if (settings !== extension_settings.st_test_ext) throw Error("Detached extension settings");
  saveSettingsDebounced();
});
$('#extensionsMenu').append('<button id="st-test-ext-menu-item">ST Test</button>');
setExtensionPrompt('st_test_ext_note', 'EXT_PROMPT_MARKER_9876 {{char}}', extension_prompt_types.IN_CHAT, 1, false, extension_prompt_roles.SYSTEM);
SlashCommandParser.addCommandObject(SlashCommand.fromProps({
  name: 'stping', callback(args, value) {
    test.pong = 'STPONG:' + value;
    toastr.success(test.pong);
    return test.pong;
  }
}));
globalThis.testExtIntercept = async (chat, contextSize, abort, type) => {
  test.interceptCount++;
  if (type === 'regenerate') {
    test.regenLast = chat.at(-1)?.mes;
    return;
  }
  if (chat.at(-1)?.is_user) chat.at(-1).mes += ' EDITED_FOR_PROMPT';
  if (chat.length > 1) {
    chat[0].mes = 'INTERCEPT_HISTORY_42';
    (chat[0].extra ??= {}).promptOnly = true;
  } else chat.push({ name: 'Test', mes: 'INTERCEPT_HISTORY_42', is_user: false });
  if (test.shouldAbort) abort(true);
};
eventSource.on(event_types.MESSAGE_SENT, async i => {
  const ctx = getContext();
  if (ctx.chat[i].mes === 'normal-message-123') {
    ctx.chat[i].extra.savedByListener = true;
    await ctx.saveChat();
  }
});
eventSource.on(event_types.GENERATION_STARTED, async () => {
  const ctx = getContext();
  ctx.chatMetadata.fixture = test.shouldAbort ? 'stopped' : 'ended';
  if (test.shouldAbort) await ctx.saveMetadata();
  else ctx.saveMetadataDebounced();
});
for (const name of ['APP_READY', 'MESSAGE_SENT', 'GENERATION_STARTED', 'MESSAGE_RECEIVED', 'GENERATION_ENDED', 'GENERATION_STOPPED', 'CHAT_CHANGED',
  'WORLD_INFO_ACTIVATED', 'CHAT_COMPLETION_PROMPT_READY', 'CHAT_COMPLETION_SETTINGS_READY']) {
  eventSource.on(event_types[name], () => test.events.push(name));
}
`;

function fixtures(root) {
  const repo = path.join(root, 'st-test-ext');
  fs.mkdirSync(repo);
  const git = (...args) => execFileSync('git', ['-c', 'user.name=E2E', '-c', 'user.email=test@example.org',
    '-c', 'commit.gpgsign=false', ...args], { cwd: repo });
  git('init', '-q', '-b', 'main');
  fs.writeFileSync(path.join(repo, 'index.js'), extension);
  fs.writeFileSync(path.join(repo, 'style.css'), '.st-test-ext-badge { border-left: 4px solid rgb(16, 185, 129); }');
  fs.writeFileSync(path.join(repo, 'settings.html'), `
    <div class="inline-drawer st-test-ext-badge">
      <button class="inline-drawer-toggle">ST Settings</button>
      <div class="inline-drawer-content" style="display:none"><input type="checkbox" id="st-test-ext-enabled"></div>
    </div>`);
  for (const version of ['1.0.0', '2.0.0-dev']) {
    if (version.includes('dev')) git('checkout', '-qb', 'dev');
    fs.writeFileSync(path.join(repo, 'manifest.json'), JSON.stringify({
      display_name: 'ST Test Extension', author: 'E2E', version, homePage: 'https://example.org/',
      js: 'index.js', css: 'style.css', loading_order: 5, generate_interceptor: 'testExtIntercept',
    }));
    git('add', '.');
    git('commit', '-qm', version);
  }
  git('checkout', '-q', 'main');
  git('clone', '-q', '--bare', '.', repo + '.git');
  const pre = path.join(root, 'data/default-user/extensions/preinstalled');
  fs.mkdirSync(pre, { recursive: true });
  fs.writeFileSync(path.join(pre, 'manifest.json'), JSON.stringify({ display_name: 'Seed', loading_order: 0, js: 'seed.js' }));
  fs.writeFileSync(path.join(pre, 'seed.js'), `import { eventSource, event_types } from '../../../../script.js';
    window.seedImported = true;
    eventSource.on(event_types.APP_READY, () => { window.seedLoaded = (window.seedLoaded || 0) + 1; });`);

  const plugin = path.join(root, 'data/plugins/echo-plugin');
  fs.mkdirSync(plugin, { recursive: true });
  fs.writeFileSync(path.join(plugin, 'index.js'), `
    const fs = require('node:fs');
    exports.info = { id: 'echo-plugin', name: 'Echo Test Plugin', description: 'E2E server plugin' };
    exports.init = async router => {
      fs.writeFileSync(__dirname + '/pid', String(process.pid));
      let state;
      router.get('/ping', (req, res) => res.json({ pong: true }));
      router.put('/state', (req, res) => {
        state = req.body;
        res.json({ state, csrf: !!req.headers['x-csrf-token'] });
      });
      router.delete('/state', (req, res) => {
        res.json({ removed: state, csrf: !!req.headers['x-csrf-token'] });
        state = undefined;
      });
    };
    exports.exit = async () => fs.writeFileSync(__dirname + '/exited', 'yes');
  `);
  fs.writeFileSync(path.join(root, 'codex'), `#!/usr/bin/env node
const fs = require('node:fs');
const input = fs.readFileSync(0, 'utf8');
fs.appendFileSync(__dirname + '/calls', JSON.stringify(input) + '\\n');
Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 500);
const text = 'CLI_ECHO ' + input.length + ' ' + (input.includes('EXT_PROMPT_MARKER_9876') ? 'marker-found' : 'missing');
console.log(JSON.stringify({type:'item.completed',item:{type:'agent_message',text}}));
console.log(JSON.stringify({type:'turn.completed',usage:{input_tokens:12,output_tokens:3}}));
`, { mode: 0o755 });
}

// Shallow clones require Git's smart HTTP protocol. Serve the tiny fixture via CGI.
function gitServer(root) {
  return http.createServer(async (req, res) => {
    const url = new URL(req.url, 'http://localhost');
    if (!url.pathname.startsWith('/st-test-ext.git/')) return res.writeHead(404).end();
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const input = Buffer.concat(chunks);
    const { stdout, status } = spawnSync('git', ['http-backend'], { input, env: {
      ...process.env, GIT_PROJECT_ROOT: root, GIT_HTTP_EXPORT_ALL: '1',
      PATH_INFO: url.pathname, QUERY_STRING: url.search.slice(1), REQUEST_METHOD: req.method,
      CONTENT_TYPE: req.headers['content-type'] || '', CONTENT_LENGTH: String(input.length),
    } });
    if (status) return res.writeHead(500).end();
    const split = stdout.indexOf('\r\n\r\n');
    for (const line of stdout.subarray(0, split).toString().split('\r\n')) {
      const i = line.indexOf(':');
      if (line.startsWith('Status:')) res.statusCode = parseInt(line.slice(i + 1));
      else res.setHeader(line.slice(0, i), line.slice(i + 1).trim());
    }
    res.end(stdout.subarray(split + 4));
  });
}

const base = 'http://127.0.0.1:18991';
async function exercise(page, root, url, report) {
  const errors = [];
  const responses = new Map();
  let conflicts = 0;
  let simulatedFailures = 0;
  page.setDefaultTimeout(7000);
  page.on('pageerror', e => errors.push(e.stack));
  page.on('console', m => {
    if (m.location().url?.endsWith('/chats/append') && /409 \(Conflict\)|503 \(Service Unavailable\)/.test(m.text())) return;
    if (m.type() === 'error') errors.push(m.text());
  });
  page.on('response', r => {
    responses.set(new URL(r.url()).pathname, r);
    if (r.status() === 503 && r.url().endsWith('/chats/append')) { simulatedFailures++; return; }
    if (r.status() === 409 && r.url().endsWith('/chats/append')) { conflicts++; return; }
    if (r.status() >= 400) errors.push(r.status() + ' ' + r.url());
  });
  const id = name => page.getByTestId(name);
  const nav = view => page.locator('[data-view="' + view + '"]').click();
  const button = (locator, name) => locator.getByRole('button', { name, exact: true }).click();
  const card = id('ext-list').locator('article').filter({ hasText: 'ST Test Extension' });
  const loaded = () => page.waitForFunction(() => window.__stTestExt?.events.includes('APP_READY'));
  const calls = () => fs.existsSync(root + '/calls') ? fs.readFileSync(root + '/calls', 'utf8').trim().split('\n').map(JSON.parse) : [];
  try {
    await page.goto(base);
    await page.waitForFunction(() => window.seedLoaded);
    await nav('extensions');
    await id('ext-install-url').fill(url);
    await id('ext-install-btn').click();
    await card.locator('.is-active').waitFor();
    await loaded();
    const checkReady = async () => check.deepEqual(await page.evaluate(() =>
      [window.seedLoaded, __stTestExt.events.filter(e => e === 'APP_READY').length]), [1, 1]);
    await checkReady();
    for (const label of ['Active', '1.0.0', 'main']) await card.getByText(label).waitFor();
    const shims = ['/script.js', '/scripts/extensions.js', '/scripts/slash-commands/SlashCommandParser.js',
      '/scripts/slash-commands/SlashCommand.js', '/scripts/popup.js'];
    for (const file of shims) {
      const response = responses.get(file);
      check.equal(response?.status(), 200, file);
      check.match(response.headers()['content-type'], /javascript/);
    }
    report.shims = shims.length;
    const badge = page.locator('#extensions_settings .st-test-ext-badge');
    const checkbox = badge.locator('#st-test-ext-enabled');
    await page.waitForFunction(() => getComputedStyle(document.querySelector('.st-test-ext-badge')).borderLeftColor === 'rgb(16, 185, 129)');
    check.equal(await checkbox.isVisible(), false);
    const drawer = badge.locator('.inline-drawer-toggle');
    await drawer.click();
    await badge.locator('.openDrawer').waitFor();
    await drawer.click();
    await checkbox.waitFor({ state: 'hidden' });
    await drawer.click();
    await checkbox.waitFor();
    check.equal(await checkbox.isChecked(), true);
    const saved = page.waitForResponse(r => r.url() === base + '/api/settings/save' && r.request().method() === 'POST'
      && r.request().postDataJSON()?.extension_settings?.st_test_ext?.enabled === false);
    await page.evaluate(() => __stTestExt.setGlobalVariable('reloadTest', 'kept'));
    await page.evaluate(() => { __VW_ST_RUNTIME__.extensionSettings.my_ext = { keep: true, remove: true }; });
    await checkbox.uncheck();
    assert((await saved).ok(), 'save settings');
    const original = await checkbox.elementHandle();
    await nav('chat');
    await nav('extensions');
    assert(await original.evaluate(node => node === document.querySelector('#st-test-ext-enabled')), 'settings DOM replaced');
    await checkbox.waitFor();
    await button(card, 'Branches');
    await button(page.getByRole('dialog'), 'origin/dev');
    await card.getByText('2.0.0-dev').waitFor();
    await card.getByText(/^dev ·/).waitFor();
    await page.reload();
    await loaded();
    check.equal(await page.evaluate(() => __stTestExt.seedFirst), true);
    check.equal(await page.evaluate(() => __stTestExt.initial), false);
    check.equal(await page.evaluate(() => __stTestExt.getGlobalVariable('reloadTest')), 'kept');
    check.equal(await page.evaluate(() => __VW_ST_RUNTIME__.extensionSettings.my_ext.remove), true);
    await page.evaluate(() => { delete __VW_ST_RUNTIME__.extensionSettings.my_ext.remove; });
    const deleted = page.waitForResponse(r => r.url() === base + '/api/settings/save' && r.request().method() === 'POST'
      && r.request().postDataJSON()?.extension_settings?.variables?.global?.reloadTest === undefined);
    check.equal(await page.evaluate(() => __stTestExt.deleteGlobalVariable('reloadTest')), true);
    assert((await deleted).ok(), 'delete global');
    await page.reload();
    await loaded();
    check.equal(await page.evaluate(() => __stTestExt.existsGlobalVariable('reloadTest')), false);
    check.deepEqual(await page.evaluate(() => __VW_ST_RUNTIME__.extensionSettings.my_ext), { keep: true });
    await checkReady();
    check.match(responses.get('/scripts/extensions/third-party/st-test-ext/index.js').url(), /[?]v=2\.0\.0-dev$/);
    await nav('extensions');
    const server = id('server-plugins-section');
    await server.getByText('Stopped', { exact: true }).waitFor();
    const [toggle] = await Promise.all([
      page.waitForResponse(r => r.url() === base + '/api/v1/server-plugins/toggle' && r.request().method() === 'POST'),
      id('server-plugins-toggle').click(),
    ]);
    assert(toggle.ok(), await toggle.text());
    await server.getByText('Echo Test Plugin', { exact: true }).waitFor();
    check.deepEqual(await page.evaluate(() => __stTestExt.probe()), [
      { pong: true }, { state: { ok: true }, csrf: true }, { removed: { ok: true }, csrf: true },
    ]);
    check.equal((await page.request.delete(base + '/api/v1/health', { headers: { 'X-VoidWaifu-Client': '1' } })).status(), 405);
    await nav('chat');
    await page.locator('#extensionsMenuButton').click();
    await page.locator('#extensionsMenu #st-test-ext-menu-item').waitFor();
    await page.keyboard.press('Escape');
    const composer = page.locator('.vw-composer-input').first();
    async function send(text) {
      await composer.fill(text);
      await composer.press('Enter');
    }
    await send('/stping hello-world');
    await page.waitForFunction(() => __stTestExt.pong === 'STPONG:hello-world');
    await page.getByText('STPONG:hello-world', { exact: true }).first().waitFor();
    check.equal(await page.evaluate(() => __stTestExt.interceptCount), 0);
    check.equal(calls().length, 0);
    const { character, file } = await page.evaluate(() => {
      const s = __VW_ST_RUNTIME__.store;
      return { character: s.activeCharacterAvatar, file: s.activeChatFile };
    });
    const readChat = async () => (await page.request.get(base + '/api/v1/chats/get', { params: { character, file } })).json();
    const before = await readChat();
    const invalid = await page.request.post(base + '/api/chats/save', {
      data: { avatar_url: character, file_name: file, chat: [before.header, { mes: 'valid' }, { mes: 123 }] },
    });
    check.equal(invalid.status(), 400);
    check.deepEqual(await readChat(), before);
    const metadataWrites = [];
    page.on('request', req => {
      if (req.url() === base + '/api/v1/chats/metadata') metadataWrites.push(req.postDataJSON());
    });
    const world = await page.request.post(base + '/api/v1/worlds/save', {
      headers: { 'X-VoidWaifu-Client': '1' },
      data: { name: 'Bridge', book: { entries: { 0: { uid: 0, constant: true, position: 0, content: 'Bridge lore' } } } },
    });
    check.equal(world.ok(), true);
    await page.evaluate(() => {
      __VW_ST_RUNTIME__.store.settings.world_info_settings = { world_info: { globalSelect: ['Bridge'] } };
      const rt = __VW_ST_RUNTIME__;
      const events = rt.event_types;
      rt.eventSource.once(events.CHAT_COMPLETION_PROMPT_READY, data => {
        data.chat = [{ role: 'system', content: 'PROMPT_EVENT_MARKER ' + data.worldInfoBefore }, ...data.chat];
      });
      rt.eventSource.once(events.CHAT_COMPLETION_SETTINGS_READY, data => {
        data.messages.unshift({ role: 'system', content: 'SETTINGS_EVENT_MARKER' });
      });
      const original = window.fetch;
      window.fetch = async (url, init) => {
        if (url !== '/api/backends/chat-completions/generate') return original(url, init);
        window.fetch = original;
        const body = JSON.parse(init.body);
        if (body.type !== 'normal') throw Error('Expected a story turn');
        const turn = body.messages.findLast(m => m.content.includes('normal-message-123'));
        body.messages.splice(body.messages.indexOf(turn), 1,
          { role: 'assistant', content: null, tool_calls: [{ id: 'input', type: 'function',
            function: { name: 'read_turn_input', arguments: '{}' } }] },
          { role: 'tool', tool_call_id: 'input', content: turn.content });
        body.tools = ['read_turn_input', 'submit_story_output'].map(name => ({ type: 'function', function: { name } }));
        const response = await original(url, { ...init, body: JSON.stringify(body) });
        const chunks = (await response.text()).split('\n').filter(line => line.startsWith('data: {'))
          .map(line => JSON.parse(line.slice(6)));
        const calls = chunks.flatMap(c => c.choices[0]?.delta.tool_calls || []);
        const args = JSON.parse(calls.map(c => c.function.arguments).join(''));
        __stTestExt.bridge = [calls[0].function.name, calls.length, chunks.at(-2).choices[0].finish_reason];
        const decoded = { choices: [{ delta: { content: args.response + ' decoded' } }] };
        return new Response('data: ' + JSON.stringify(decoded) + '\n\ndata: [DONE]\n\n',
          { headers: { 'Content-Type': 'text/event-stream' } });
      };
    });
    await composer.fill('normal-message-123');
    await button(page, 'Inspect Prompt');
    const char = await page.evaluate(() => __stTestExt.character());
    assert(char && !char.includes('{{'), 'unresolved character');
    const marker = 'EXT_PROMPT_MARKER_9876 ' + char;
    await page.locator('.vw-inspector-pre').filter({ hasText: marker }).first().waitFor();
    await page.locator('.vw-inspector-pre').filter({ hasText: 'INTERCEPT_HISTORY_42' }).first().waitFor();
    await button(page.locator('.vw-modal-foot'), 'Close');
    await composer.press('Enter');
    await page.waitForFunction(() => __VW_ST_RUNTIME__.store.streaming);
    await delay(350);
    check.equal(metadataWrites.length, 0);
    check.deepEqual(await readChat(), before);
    await page.waitForFunction(() => __stTestExt.events.includes('GENERATION_ENDED'));
    check.equal(metadataWrites.length, 1);
    check.equal('messages' in metadataWrites[0], false);
    const persisted = await readChat();
    check.equal(persisted.header.chat_metadata.fixture, 'ended');
    check.deepEqual(persisted.messages.slice(0, -2), before.messages);
    check.equal(persisted.messages.at(-2).mes, 'normal-message-123');
    check.match(persisted.messages.at(-1).mes, /^CLI_ECHO.* decoded$/);
    check.match(await page.locator('#chat-stream').innerText(), /marker-found decoded/);
    const bridge = await page.evaluate(() => __stTestExt.bridge);
    check.equal(bridge[0], 'submit_story_output');
    check.ok(bridge[1] >= 3);
    check.equal(bridge[2], 'tool_calls');
    check.match(calls()[0], /Tool Result: read_turn_input/);
    check.match(calls()[0], /PROMPT_EVENT_MARKER Bridge lore/);
    check.match(calls()[0], /SETTINGS_EVENT_MARKER/);
    report.bridge = bridge;
    check.equal(await page.evaluate(() => __VW_ST_RUNTIME__.chat.some(m => m.extra?.promptOnly || m.mes === 'INTERCEPT_HISTORY_42')), false);
    check.doesNotMatch(await page.locator('#chat-stream').innerText(), /INTERCEPT_HISTORY_42/);
    check.match(calls()[0], /INTERCEPT_HISTORY_42/);
    check.match(calls()[0], /normal-message-123 EDITED_FOR_PROMPT/);
    check.equal(calls()[0].split('normal-message-123').length, 2);
    check.doesNotMatch(await page.locator('#chat-stream').innerText(), /EDITED_FOR_PROMPT/);
    await page.locator('#chat-stream').getByText(/CLI_ECHO \d+ marker-found/).first().waitFor();
    check.equal(calls().length, 1);
    assert(calls()[0].includes(marker) && calls()[0].includes('normal-message-123'), 'CLI stdin');
    const state = await page.evaluate(() => {
      __stTestExt.shouldAbort = true;
      return { count: __stTestExt.interceptCount, events: __stTestExt.events };
    });
    check.equal(state.count, 2);
    for (const event of ['WORLD_INFO_ACTIVATED', 'CHAT_COMPLETION_PROMPT_READY', 'CHAT_COMPLETION_SETTINGS_READY', 'APP_READY', 'CHAT_CHANGED', 'MESSAGE_SENT', 'GENERATION_STARTED', 'MESSAGE_RECEIVED', 'GENERATION_ENDED']) {
      assert(state.events.includes(event), event + ' missing from ' + state.events);
    }
    await page.evaluate(() => __VW_ST_RUNTIME__.reloadCurrentChat());
    const turns = (await readChat()).messages.filter(m => m.mes === 'normal-message-123');
    check.equal(turns.length, 1);
    check.equal(turns[0].extra.savedByListener, true);
    await send('abort-message');
    await page.waitForFunction(() => __stTestExt.events.includes('GENERATION_STOPPED'));
    check.equal(await page.evaluate(() => __stTestExt.interceptCount), 3);
    check.equal((await readChat()).header.chat_metadata.fixture, 'stopped');
    report.events = await page.evaluate(() => __stTestExt.events);
    await page.evaluate(() => {
      const rt = __VW_ST_RUNTIME__;
      window.rendered = [];
      rt.eventSource.on(rt.event_types.USER_MESSAGE_RENDERED, i => rendered.push(rt.chat[i].mes));
      rt.eventSource.on(rt.event_types.CHARACTER_MESSAGE_RENDERED, i => rendered.push(rt.chat[i].mes));
    });
    await page.evaluate(() => __VW_ST_RUNTIME__.addOneMessage({ name: 'User', is_user: true, mes: 'render-user' }));
    check.equal(await page.evaluate(() => rendered.filter(x => x === 'render-user').length), 1);
    for (const cmd of ['/sys', '/sendas']) {
      const marker = 'render-' + cmd.slice(1);
      const saved = page.waitForResponse(r => r.url() === base + '/api/v1/chats/save');
      await send(cmd + ' ' + marker);
      assert((await saved).ok(), 'slash command save');
      await page.waitForFunction(m => rendered.includes(m), marker);
      check.equal(await page.evaluate(m => rendered.filter(x => x === m).length, marker), 1);
    }
    const userSave = page.waitForResponse(r => r.url() === base + '/api/v1/chats/save');
    await send('/send hello');
    assert((await userSave).ok());
    check.equal((await readChat()).messages.at(-1).mes, 'hello');
    check.equal(await page.evaluate(() => rendered.filter(m => m === 'hello').length), 1);
    check.equal(calls().length, 1);
    await page.evaluate(async () => {
      __stTestExt.shouldAbort = false;
      await __VW_ST_RUNTIME__.Generate();
      await __VW_ST_RUNTIME__.reloadCurrentChat();
    });
    check.equal(calls().length, 2);
    const reply = (await readChat()).messages.at(-1);
    check.equal(reply.swipe_id, undefined);
    check.equal(reply.swipes[0], reply.mes);
    await page.evaluate(() => __VW_ST_RUNTIME__.Generate('continue'));
    const continued = (await readChat()).messages.at(-1);
    check.equal(continued.swipes[0], continued.mes);
    assert(continued.mes.startsWith(reply.mes) && continued.mes.length > reply.mes.length);

    const regenPreview = page.waitForRequest(r => r.url().endsWith('/api/v1/prompt/preview'));
    await page.evaluate(() => {
      const rt = __VW_ST_RUNTIME__;
      rt.eventSource.once(rt.event_types.MESSAGE_RECEIVED, i => { rt.chat[i].mes = 'listener'; });
      rt.eventSource.once(rt.event_types.MESSAGE_SWIPED, i => { rt.chat[i].mes += ' edited'; });
      return rt.Generate('regenerate');
    });
    check.equal(await page.evaluate(() => __stTestExt.regenLast), 'hello');
    check.equal((await regenPreview).postDataJSON().chat_override.at(-1).mes, 'hello');
    const regenerated = (await readChat()).messages.at(-1);
    check.equal(regenerated.swipes[0], continued.mes);
    check.equal(regenerated.swipes[1], regenerated.mes);
    check.equal(regenerated.swipe_id, 1);
    check.equal(regenerated.mes, 'listener edited');
    await page.locator('#chat-stream').getByText('listener edited', { exact: true }).waitFor();

    await page.route('**/api/backends/chat-completions/generate', route =>
      route.fulfill({ json: { choices: [{ message: { content: 'discarded' } }] } }), { times: 3 });
    await page.evaluate(() => {
      const rt = __VW_ST_RUNTIME__;
      rt.eventSource.once(rt.event_types.MESSAGE_SWIPED, i => { rt.chat[i].mes = ' '; });
      return rt.Generate('regenerate');
    });
    check.deepEqual((await readChat()).messages.at(-1), regenerated);
    check.equal(await page.evaluate(() => __VW_ST_RUNTIME__.chat.at(-1).mes), regenerated.mes);

    for (const committed of [true, false]) {
      const before = (await readChat()).messages;
      const question = 'empty reply ' + committed;
      await page.evaluate(() => {
        const rt = __VW_ST_RUNTIME__;
        rt.eventSource.once(rt.event_types.MESSAGE_RECEIVED, i => { rt.chat[i].mes = '  '; });
      });
      const writes = [];
      const record = r => {
        if (/chats\/(append|save)$/.test(r.url())) writes.push(new URL(r.url()).pathname.split('/').pop());
      };
      page.on('request', record);
      await page.route('**/api/v1/chats/append', async route => {
        if (committed) assert((await route.fetch()).ok());
        await route.fulfill({ status: 503, json: { error: 'lost response' } });
      }, { times: 1 });
      await send(question);
      await page.waitForFunction(q => !__VW_ST_RUNTIME__.store.streaming && __VW_ST_RUNTIME__.chat.at(-1)?.mes === q, question);
      page.off('request', record);
      check.deepEqual(writes, committed ? ['append'] : ['append', 'append']);
      const saved = (await readChat()).messages;
      check.deepEqual(saved.slice(0, -1), before);
      check.equal(saved.at(-1).mes, question);
    }
    check.equal(simulatedFailures, 2);

    // Hold a turn open while an earlier edit and a second client both write.
    const countBefore = (await readChat()).messages.length;
    let release;
    const held = new Promise(resolve => { release = resolve; });
    await page.route('**/api/backends/chat-completions/generate', async route => {
      await held;
      await route.fulfill({ json: { choices: [{ message: { content: 'completed once' } }] } });
    }, { times: 1 });
    const generating = page.waitForRequest(r => r.url().endsWith('/chat-completions/generate'));
    await send('pending question');
    await generating;
    const edits = page.locator('#chat-stream [title="Edit message"]');
    await edits.nth(countBefore).evaluate(b => b.click());
    check.equal(await page.locator('.vw-msg-edit-box').count(), 0);
    await edits.nth(countBefore - 2).evaluate(b => b.click());
    await page.locator('.vw-msg-edit-box textarea').fill('edited committed message');
    const edited = page.waitForResponse(r => r.url().endsWith('/chats/save'));
    await button(page, 'Save Edit');
    assert((await edited).ok());
    const committed = await readChat();
    check.equal(committed.messages.length, countBefore);
    check.equal(committed.messages.at(-2).mes, 'edited committed message');
    const firstAppend = page.waitForRequest(r => r.url().endsWith('/chats/append'));
    const remote = await page.request.post(base + '/api/v1/chats/append', {
      headers: { 'X-VoidWaifu-Client': '1' },
      data: { character, file_name: file, expected_size: committed.file_size, expected_tail_hash: committed.tail_hash,
        messages: [{ name: 'Remote', mes: 'other tab' }] },
    });
    assert(remote.ok(), await remote.text());
    // Simulate a background reload that drops both pending objects.
    await page.evaluate(messages => { __VW_ST_RUNTIME__.store.messages = messages; }, committed.messages);
    release();
    const token = (await firstAppend).postDataJSON();
    check.equal(token.expected_size, committed.file_size);
    check.equal(token.expected_tail_hash, committed.tail_hash);
    await page.waitForFunction(() => !__VW_ST_RUNTIME__.store.streaming);
    check.equal(conflicts, 1);
    const merged = (await readChat()).messages;
    check.deepEqual(merged.slice(0, -3), committed.messages);
    const expected = ['other tab', 'pending question', 'completed once'];
    check.deepEqual(merged.slice(-3).map(m => m.mes), expected);
    check.deepEqual(await page.evaluate(() => __VW_ST_RUNTIME__.chat.slice(-3).map(m => m.mes)), expected);
    await page.locator('#chat-stream').getByText('other tab', { exact: true }).waitFor();
    await page.evaluate(() => {
      const rt = __VW_ST_RUNTIME__;
      rt.setExtensionPrompt('stop-test', 'filter', 0, 0, false, 0, async () => {
        await Promise.resolve();
        rt.setExtensionPrompt('stop-test', '');
        rt.stopGeneration();
        return false;
      });
    });
    await send('stopped in filter');
    await page.waitForFunction(() => !__VW_ST_RUNTIME__.store.streaming && __VW_ST_RUNTIME__.chat.at(-1)?.mes === 'stopped in filter');
    check.equal((await readChat()).messages.at(-1).mes, 'stopped in filter');

    for (const stream of [true, false]) {
      await page.route('**/api/backends/chat-completions/generate', route => {
        const call = args => ({ index: 0, function: { name: 'submit_story_output', arguments: args } });
        const args = JSON.stringify({ response: 'decoded carrier' });
        if (!stream) return route.fulfill({ json: { choices: [{ message: { content: null, tool_calls: [call(args)] } }] } });
        const chunks = [args.slice(0, 20), args.slice(20)].map(part =>
          'data: ' + JSON.stringify({ choices: [{ delta: { tool_calls: [call(part)] } }] }) + '\n\n');
        return route.fulfill({ contentType: 'text/event-stream', body: chunks.join('') + 'data: [DONE]\n\n' });
      }, { times: 2 });
      const tokens = await page.evaluate(async () => {
        const rt = __VW_ST_RUNTIME__;
        const tokens = [];
        const record = text => tokens.push(text);
        rt.eventSource.on(rt.event_types.STREAM_TOKEN_RECEIVED, record);
        await rt.Generate();
        rt.eventSource.removeListener(rt.event_types.STREAM_TOKEN_RECEIVED, record);
        return tokens;
      });
      check.deepEqual(tokens, stream ? ['decoded', 'decoded carrier'] : ['decoded carrier']);
      check.equal((await readChat()).messages.at(-1).mes, 'decoded carrier');
      check.equal(await page.evaluate(() => __VW_ST_RUNTIME__.generateRaw({
        prompt: 'carrier test', tools: [{ type: 'function', function: { name: 'submit_story_output' } }],
      })), 'decoded carrier');
    }

    const endpoint = '**/api/backends/chat-completions/generate';
    const tool = { type: 'function', function: { name: 'lookup', description: 'Lookup', parameters: { type: 'object' } } };
    const call = { id: 'call_test', type: 'function', function: { name: 'lookup', arguments: '{"n":7}' } };
    const usage = { completion_tokens: 12 };
    const json = { choices: [{ message: { content: 'working', tool_calls: [call] }, finish_reason: 'tool_calls' }], usage };
    const sse = chunks => ({ contentType: 'text/event-stream', body: chunks.map(chunk =>
      'data: ' + JSON.stringify(chunk) + '\n\n').join('') + 'data: [DONE]\n\n' });
    const streamed = sse([
      { choices: [{ delta: { content: 'working', tool_calls: [{ ...call, function: { name: 'lookup', arguments: '{"n":' } }] } }] },
      { choices: [{ delta: { tool_calls: [{ index: 0, function: { arguments: '7}' } }] }, finish_reason: 'tool_calls' }] },
      { choices: [], usage },
    ]);
    for (const stream of [false, true]) {
      let sent;
      await page.route(endpoint, route => {
        sent = route.request().postDataJSON();
        return route.fulfill(stream ? streamed : { json });
      }, { times: 1 });
      const result = await page.evaluate(input => __VW_ST_RUNTIME__.ChatCompletionService.processRequest({}, input),
        { messages: [{ role: 'user', content: 'test' }], stream, tools: [tool], tool_choice: 'required', model: 'test-model' });
      check.equal(sent.stream, stream);
      check.equal(sent.tool_choice, 'required');
      check.deepEqual(sent.tools, [tool]);
      check.deepEqual(result.choices[0].message.tool_calls, [call]);
      check.equal(result.content, 'working');
      check.equal(result.finish_reason, 'tool_calls');
      check.deepEqual(result.usage, usage);
    }
    const rounds = [];
    await page.route(endpoint, route => {
      rounds.push(route.request().postDataJSON());
      return route.fulfill(rounds.length === 1 ? streamed : sse([{ choices: [{ delta: { content: 'lookup complete' } }] }]));
    }, { times: 2 });
    await page.evaluate(async spec => {
      const rt = __VW_ST_RUNTIME__;
      rt.ToolManager.registerFunctionTool({ ...spec, action: ({ n }) => ({ answer: n + 1 }) });
      rt.ToolManager.registerFunctionTool({ name: 'hidden', shouldRegister: () => false });
      await rt.Generate();
      rt.ToolManager.unregisterFunctionTool('lookup');
      rt.ToolManager.unregisterFunctionTool('hidden');
    }, tool.function);
    check.deepEqual(rounds[0].tools, [tool]);
    check.equal(rounds[0].tool_choice, 'auto');
    check.deepEqual(rounds[1].messages.slice(-2), [
      { role: 'assistant', content: 'working', tool_calls: [call] },
      { role: 'tool', tool_call_id: call.id, name: 'lookup', content: '{"answer":8}' },
    ]);
    check.equal((await readChat()).messages.at(-1).mes, 'lookup complete');

    // Switch files from a completion hook and force a conflict on the original file.
    await page.route(endpoint, route => route.fulfill({ json: { choices: [{ message: { content: 'old reply' } }] } }), { times: 1 });
    await page.route('**/api/v1/chats/append', route => route.fulfill({ status: 409, json: {} }), { times: 1 });
    await page.evaluate(() => {
      const rt = __VW_ST_RUNTIME__;
      rt.eventSource.once(rt.event_types.MESSAGE_RECEIVED, () => {
        rt.store.activeChatFile = 'other.jsonl';
        rt.store.messages = [{ mes: 'other file' }];
      });
    });
    await send('switch at completion');
    await page.waitForFunction(() => !__VW_ST_RUNTIME__.store.streaming && __VW_ST_RUNTIME__.store.activeChatFile === 'other.jsonl');
    check.deepEqual(await page.evaluate(() => __VW_ST_RUNTIME__.chat), [{ mes: 'other file' }]);
    check.deepEqual((await readChat()).messages.slice(-2).map(m => m.mes), ['switch at completion', 'old reply']);
    await page.evaluate(async file => {
      __VW_ST_RUNTIME__.store.activeChatFile = file;
      await __VW_ST_RUNTIME__.reloadCurrentChat();
    }, file);

    // Hold the old stream open while the avatar changes ahead of the file and messages.
    const writes = [];
    page.on('request', r => {
      if (r.url() === base + '/api/v1/chats/save') writes.push(r.postDataJSON());
    });
    await page.route('**/api/backends/chat-completions/generate', async route => {
      await delay(300);
      await route.abort().catch(() => {});
    }, { times: 1 });
    const started = page.waitForRequest(r => r.url() === base + '/api/backends/chat-completions/generate');
    await send('abort-during-selection');
    await started;
    await page.evaluate(() => {
      const rt = __VW_ST_RUNTIME__;
      rt.stopGeneration();
      rt.store.activeCharacterAvatar = 'next-character.png';
    });
    await page.waitForFunction(() => !__VW_ST_RUNTIME__.store.streaming);
    check.deepEqual(writes, []);
    check.deepEqual((await readChat()).messages.slice(-2).map(m => m.mes), ['old reply', 'abort-during-selection']);
    await page.evaluate(async avatar => {
      __VW_ST_RUNTIME__.store.activeCharacterAvatar = avatar;
      await __VW_ST_RUNTIME__.reloadCurrentChat();
    }, character);

    await nav('extensions');
    const history = (await readChat()).messages;
    const request = page.waitForRequest(r => r.url() === base + '/api/v1/prompt/preview');
    await page.evaluate(() => {
      __stTestExt.shouldAbort = false;
      return __VW_ST_RUNTIME__.Generate('normal', { prompt: 'unmounted-turn', skipWIAN: true });
    });
    check.equal((await request).postDataJSON().skip_world_info, true);
    check.equal((await request).postDataJSON().raw_mode, undefined);
    check.match(calls().at(-1), /INTERCEPT_HISTORY_42/);
    const after = (await readChat()).messages;
    check.deepEqual(after.slice(0, -1), history);
    check.match(after.at(-1).mes, /^CLI_ECHO/);
    const capture = async fn => {
      const req = page.waitForRequest(r => r.url() === base + '/api/backends/chat-completions/generate');
      await page.evaluate(fn);
      return (await req).postDataJSON();
    };
    const background = mode => page.evaluate(mode => __VW_ST_RUNTIME__.Generate(mode), mode);
    await check.rejects(background('unsupported'), /Unsupported generation mode/);
    for (const mode of ['quiet', 'impersonate']) check.match(await background(mode), /^CLI_ECHO/);
    check.deepEqual((await readChat()).messages, after);
    for (const mode of ['regenerate', 'swipe']) {
      const preview = page.waitForRequest(r => r.url().endsWith('/prompt/preview'));
      const replacement = await background(mode);
      check.equal((await preview).postDataJSON().chat_override.length, after.length - 1);
      const messages = (await readChat()).messages;
      check.equal(messages.length, after.length);
      check.equal(messages.at(-1).swipe_id, mode === 'swipe' ? 2 : 1);
      check.equal(messages.at(-1).swipes.at(-1), replacement);
      check.equal(messages.at(-1).mes, replacement);
    }
    const prior = (await readChat()).messages.at(-1).mes;
    const suffix = await background('continue');
    const afterModes = (await readChat()).messages;
    const extended = afterModes.at(-1);
    check.equal(extended.mes, prior + suffix);
    check.equal(extended.swipes.at(-1), extended.mes);
    const raw = await capture(() => __VW_ST_RUNTIME__.generateRaw({
      systemPrompt: 'raw rules', prompt: [{ role: 'assistant', content: 'prior' },
        { role: 'user', content: 'raw question' }], prefill: 'prefix',
    }));
    check.equal(raw.type, 'raw');
    check.deepEqual(raw.messages, [
      { role: 'system', content: 'raw rules' }, { role: 'assistant', content: 'prior' },
      { role: 'user', content: 'raw question' }, { role: 'assistant', content: 'prefix' },
    ]);
    check.match(calls().at(-1), /raw question/);
    check.doesNotMatch(calls().at(-1), /normal-message-123|INTERCEPT_HISTORY_42|EXT_PROMPT_MARKER/);
    const quiet = await capture(() => __VW_ST_RUNTIME__.generateQuietPrompt('quiet question'));
    check.equal(quiet.type, 'quiet');
    check.match(calls().at(-1), /normal-message-123/);
    const profile = await capture(() => {
      const rt = __VW_ST_RUNTIME__;
      rt.extensionSettings.connectionManager = { profiles: [{ id: 'fixture', engine: 'codex', model: 'fixture-model' }] };
      return rt.ConnectionManagerRequestService.sendRequest('fixture', 'profile prompt', 45);
    });
    check.equal(profile.voidwaifu_provider, 'codex');
    check.equal(profile.model, 'fixture-model');
    check.equal(profile.max_tokens, 45);
    await page.route('**/api/backends/chat-completions/generate', route => route.fulfill({
      contentType: 'application/json', body: '{"choices":[{"message":{"content":"ok"}}]}',
    }), { times: 1 });
    const alternate = await capture(() => {
      const rt = __VW_ST_RUNTIME__;
      rt.extensionSettings.connectionManager.profiles.push({ name: 'alternate', engine: 'claude', model: 'other-model' });
      return rt.ConnectionManagerRequestService.sendRequest('alternate', 'question').then(reply => { window.alternateReply = reply.content; });
    });
    check.equal(alternate.voidwaifu_provider, 'claude-cli');
    check.equal(alternate.model, 'other-model');
    check.equal(await page.evaluate(() => window.alternateReply), 'ok');
    const count = calls().length;
    await check.rejects(page.evaluate(() => __VW_ST_RUNTIME__.ConnectionManagerRequestService
      .sendRequest('unknown-profile', 'ignore')), /Unsupported or unknown connection profile: unknown-profile/);
    check.equal(calls().length, count);
    check.deepEqual((await readChat()).messages, afterModes);
    await page.setViewportSize({ width: 390, height: 844 });
    for (const theme of ['light', 'obsidian']) {
      if (theme === 'obsidian') await page.locator('.vw-theme-btn').click();
      await page.waitForFunction(t => document.documentElement.dataset.theme === t, theme);
      await card.waitFor();
      report[theme] = await page.evaluate(() => [document.documentElement, document.querySelector('.vw-extensions-page')]
        .map(el => [el.scrollWidth, el.clientWidth]));
      for (const [width, client] of report[theme]) assert(width <= client, theme + ' overflow ' + width + '/' + client);
    }
    await page.setViewportSize({ width: 1440, height: 900 });
    const enabled = id('ext-toggle-st-test-ext');
    await enabled.click();
    await card.getByText('Disabled', { exact: true }).waitFor();
    await page.reload();
    await nav('extensions');
    await card.getByText('Disabled', { exact: true }).waitFor();
    await page.waitForFunction(() => window.seedLoaded);
    check.equal(await page.evaluate(() => typeof window.__stTestExt), 'undefined');
    await enabled.click();
    await card.locator('.is-active').waitFor();
    await loaded();
    await checkReady();
    await page.reload();
    await loaded();
    await nav('extensions');
    await button(card, 'Delete');
    await button(page.getByRole('dialog'), 'Delete');
    await card.waitFor({ state: 'detached' });
    check.equal(fs.existsSync(root + '/data/default-user/extensions/st-test-ext'), false);
    check.equal(calls().length, 13); // Includes five unmounted mode requests.
    await page.reload();
    await page.waitForFunction(() => window.seedLoaded);
    check.equal(await page.evaluate(() => typeof window.__stTestExt), 'undefined');
    if (process.env.TWINTAIL_JS) {
      await nav('chat');
      await page.addScriptTag({ path: process.env.TWINTAIL_JS });
      await page.waitForFunction(() => window.__twintailPlugin__);
      const intercepted = page.waitForRequest(r => r.url().endsWith('/chat-completions/generate'));
      await send('Tell a short story about the sea.');
      const body = (await intercepted).postDataJSON();
      report.twintail = body.tools?.map(t => t.function.name);
      assert(report.twintail?.includes('submit_story_output'), JSON.stringify(report.twintail));
      await page.waitForFunction(() => !__VW_ST_RUNTIME__.store.streaming);
      check.match((await readChat()).messages.at(-1).mes, /CLI_ECHO/);
    }
    report.cliCalls = calls().length;
    report.errors = errors;
    check.deepEqual(errors, []);
  } catch (error) {
    console.error(errors, (await page.locator('body').innerText()).slice(-1200), report);
    throw error;
  }
}

async function main() {
  const root = fs.mkdtempSync('/tmp/vw-st-e2e-');
  const httpd = gitServer(root);
  let proc, browser, exited;
  const interrupt = () => {
    process.exitCode = 130;
    proc?.kill('SIGINT');
    browser?.close().catch(() => {});
  };
  process.once('SIGINT', interrupt);
  process.once('SIGTERM', interrupt);
  const report = {};
  try {
    fixtures(root);
    httpd.listen(0, '127.0.0.1');
    await once(httpd, 'listening');
    proc = spawn('./voidwaifu', ['serve', '--no-import-prompt', '--no-browser', '--data-root', root + '/data',
      '--host', '127.0.0.1', '--port', '18991'], {
      cwd: REPO, env: { ...process.env, VOIDWAIFU_NO_IMPORT_PROMPT: '1', VOIDWAIFU_NO_BROWSER: '1', PATH: root + ':' + process.env.PATH }, stdio: ['ignore', 'inherit', 'inherit'],
    });
    exited = once(proc, 'exit');
    for (let i = 0; i < 200; i++) {
      check.equal(proc.exitCode, null);
      if ((await fetch(base + '/api/v1/health').catch(() => null))?.ok) break;
      await delay(20);
    }
    const seed = await fetch(base + '/api/v1/settings', {
      method: 'POST', headers: { 'Content-Type': 'application/json', 'X-VoidWaifu-Client': '1' },
      body: JSON.stringify({ provider: 'codex', work_dir: root, oai_settings: { chat_completion_source: 'codex', work_dir: root } }),
    });
    assert(seed.ok, 'settings seed');
    browser = await chromium.launch({ executablePath: findChromeExecutable(), headless: true });
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, locale: 'en-US' });
    await exercise(page, root, 'http://127.0.0.1:' + httpd.address().port + '/st-test-ext.git', report);
    await browser.close();
    const plugin = root + '/data/plugins/echo-plugin';
    const pid = Number(fs.readFileSync(plugin + '/pid'));
    process.kill(pid, 0);
    const start = performance.now();
    proc.kill('SIGINT');
    check.deepEqual(await Promise.race([exited, delay(2000, null, { ref: false })]), [0, null]);
    report.shutdownMs = Math.round(performance.now() - start);
    assert(report.shutdownMs < 1500, 'shutdown ' + report.shutdownMs);
    check.throws(() => process.kill(pid, 0), { code: 'ESRCH' });
    check.equal(fs.readFileSync(plugin + '/exited', 'utf8'), 'yes');
    console.log(report);
  } finally {
    await browser?.close();
    if (proc?.exitCode === null && proc.signalCode === null) {
      proc.kill('SIGINT');
      if (!await Promise.race([exited, delay(2500, null, { ref: false })])) proc.kill('SIGKILL');
    }
    process.off('SIGINT', interrupt);
    process.off('SIGTERM', interrupt);
    httpd.close();
    fs.rmSync(root, { recursive: true, force: true });
  }
}
await main();
