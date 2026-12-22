import * as api from '../api.js';
import * as i18n from '../i18n.js';
import {
    store,
    onState,
    emitState,
    showToast,
    openModal,
    resolveActiveConnection,
    normalizeProviderId,
    getUserName,
    getUserPersona,
    getGlobalActiveWorlds,
    getActivePresetName,
    syncActivePresetToSettings,
} from '../state.js';
import { renderMarkdown, extractInlineThink } from '../markdown.js';
import { eventSource, event_types as E, EventEmitter } from './events.js';
import * as slash from './slash_commands.js';
import * as macros from './macros.js';
import * as popup from './popup.js';
import * as utils from './utils.js';
import * as enums from './enums.js';
import { installGlobals, DOMPurify } from './jquery_lite.js';
import { extensionLoader as loader } from './loader.js';
const hooks = {},
    bindings = new Set(),
    prompts = Object.create(null),
    pending = new Set();
export function registerChatHooks(next) {
    Object.assign(hooks, next);
    return () => {
        for (const k of Object.keys(next)) if (hooks[k] === next[k]) delete hooks[k];
    };
}
let syncing = false;
export function syncBindings() {
    if (syncing) return;
    syncing = true;
    try {
        for (const fn of bindings)
            try {
                fn(rt);
            } catch (e) {
                console.error(e);
            }
    } finally {
        syncing = false;
    }
}
// The host mutates the store directly, sometimes before emitting its UI events.
// Preserve object identity and enumerability while observing replacement writes.

function watch(obj, keys) {
    if (!obj || typeof obj !== 'object' || !Object.isExtensible(obj)) return;

    for (const key of keys) {
        const desc = Object.getOwnPropertyDescriptor(obj, key);
        if (desc && (!desc.configurable || desc.get || !desc.writable)) continue;
        let value = obj[key];
        const get = () => value;

        Object.defineProperty(obj, key, {
            configurable: true,
            enumerable: desc?.enumerable ?? value !== undefined,
            get,
            set(next) {
                if (!Object.getOwnPropertyDescriptor(obj, key).enumerable)
                    Object.defineProperty(obj, key, { enumerable: true });
                value = next;
                observeNested();
                syncBindings();
            },
        });
    }
}
function observeNested() {
    watch(store.settings, [
        'name1',
        'username',
        'user_avatar',
        'world_info_settings',
        'extension_settings',
        'oai_settings',
        'power_user',
        'main_api',
        'max_context',
        'online_status',
        'textgenerationwebui_settings',
    ]);
    watch(store.settings?.power_user, ['persona_name']);
    watch(store.settings?.oai_settings, ['openai_max_context']);
    watch(store.activeCharacter, ['name', 'data']);
    watch(store.activeCharacter?.data, ['name']);
    watch(store.health, ['ok']);
    watch(
        store.characters?.find((c) => c.avatar === store.activeCharacterAvatar),
        ['name'],
    );
    watch(store.chatHeader, ['chat_metadata']);
}
const setting = (k) => (store.settings[k] ??= {});
const metadata = () => ((store.chatHeader ??= {}).chat_metadata ??= {});
const extensionSettings = () => setting('extension_settings');
export function getRequestHeaders({ omitContentType = false } = {}) {
    return {
        'X-VoidWaifu-Client': '1',
        'X-CSRF-Token': 'voidwaifu-compat',
        ...(omitContentType ? {} : { 'Content-Type': 'application/json' }),
    };
}
function setExtensionPrompt(key, value, position = 0, depth = 0, scan = false, role = 0, filter = null) {
    if (!value) delete prompts[key];
    else prompts[key] = { value, position, depth, scan, role, filter };
}
export async function serializeExtensionPrompts(type) {
    const result = Object.create(null);
    for (const [key, entry] of Object.entries(prompts)) {
        if (Number(entry?.position) === -1 || !String(entry?.value ?? '').trim()) continue;
        try {
            if (typeof entry.filter === 'function' && !await entry.filter(type)) continue;
            result[key] = {
                value: String(entry.value), position: Number(entry.position ?? 0),
                depth: Number(entry.depth ?? 0), scan: Boolean(entry.scan),
                role: Number(entry.role ?? 0), order: Number(entry.order ?? 100),
            };
        } catch (error) {
            console.error('Extension prompt filter failed', key, error);
        }
    }
    return result;
}

async function saveSettings() {
    await api.saveSTSettings({
        extension_settings: extensionSettings(),
        power_user: setting('power_user'),
        oai_settings: setting('oai_settings'),
    });
    syncBindings();
    await eventSource.emit(E.SETTINGS_UPDATED);
}
const saveSettingsDebounced = utils.debounce(() => saveSettings().catch(console.error));
const saves = new Map();
let metadataWrites = Promise.resolve();
function updateIntegrity(avatar, file, result) {
    if (avatar === store.activeCharacterAvatar && file === store.activeChatFile) {
        store.chatSize = Number(result?.file_size ?? result?.size ?? store.chatSize);
        store.chatTailHash = result?.tail_hash ?? result?.tailHash ?? store.chatTailHash;
    }
    return result;
}
function cancelDebouncedMetadataSave(header = store.chatHeader) {
    clearTimeout(saves.get(header)?.timer);
    saves.delete(header);
}
let pendingChatSave;
async function saveChat() {
    const { activeCharacterAvatar: avatar, activeChatFile: file, chatHeader, messages } = store;
    if (!avatar || !file) return;
    if (store.streaming) {
        // An awaited MESSAGE_SENT listener must return before the turn can finish.
        pendingChatSave = { avatar, file, messages };
        return;
    }
    cancelDebouncedMetadataSave();
    const clean = messages.map(({ _streamingPlaceholder, _pendingTurn, ...message }) => message);
    return updateIntegrity(avatar, file, await api.saveChat(avatar, file, chatHeader, clean));
}
function flushMetadata(header) {
    const job = saves.get(header);
    if (!job || store.streaming) return;
    cancelDebouncedMetadataSave(header);
    const { avatar, file } = job;
    const write = metadataWrites.then(async () =>
        updateIntegrity(avatar, file, await api.saveChatMetadata(avatar, file, header.chat_metadata ?? {})),
    );
    metadataWrites = write.catch(console.error);
    return write;
}
function scheduleMetadata(debounce) {
    const { activeCharacterAvatar: avatar, activeChatFile: file, chatHeader: header } = store;
    if (!avatar || !file || !header) return;
    cancelDebouncedMetadataSave(header);
    const job = { avatar, file };
    saves.set(header, job);
    if (debounce && !store.streaming) job.timer = setTimeout(() => flushMetadata(header), 300);
    else return flushMetadata(header);
}
async function saveMetadata() {
    return scheduleMetadata(false);
}
function saveMetadataDebounced() {
    scheduleMetadata(true);
}
// A generation must read its append token after any already-started header write.
eventSource.on(E.GENERATION_STARTED, () => metadataWrites);
for (const event of [E.GENERATION_ENDED, E.GENERATION_STOPPED]) {
    eventSource.on(event, async () => {
        const pending = pendingChatSave;
        pendingChatSave = undefined;
        for (const header of [...saves.keys()]) await flushMetadata(header);
        if (pending && pending.messages === store.messages && pending.avatar === store.activeCharacterAvatar &&
            pending.file === store.activeChatFile) await saveChat();
    });
}
function variables(global) {
    const dict = () =>
        global ? ((extensionSettings().variables ??= {}).global ??= {}) : (metadata().variables ??= {});
    const save = global ? saveSettingsDebounced : saveMetadataDebounced;
    const has = (k) => Object.hasOwn(dict(), k);
    const get = (k, { index } = {}) => {
        if (!has(k)) return '';
        const v = dict()[k];
        if (index == null) return typeof v === 'string' && v.trim() && !isNaN(Number(v)) ? Number(v) : v;
        try {
            return JSON.parse(v)?.[index] ?? '';
        } catch {
            return '';
        }
    };
    const set = (k, v, { index } = {}) => {
        if (index != null) {
            let obj;
            try {
                obj = JSON.parse(get(k));
            } catch {
                obj = {};
            }
            Object.defineProperty(obj, index, { value: v, enumerable: true, configurable: true });
            v = JSON.stringify(obj);
        }
        Object.defineProperty(dict(), k, { value: v, writable: true, enumerable: true, configurable: true });
        save();
        return v;
    };
    const add = (k, v) => {
        const old = get(k);
        return set(k, isNaN(Number(old)) || isNaN(Number(v)) ? String(old) + v : Number(old) + Number(v));
    };
    return {
        get,
        set,
        has,
        add,
        inc: (k) => add(k, 1),
        dec: (k) => add(k, -1),
        del: (k) => {
            const found = has(k);
            delete dict()[k];
            save();
            return found;
        },
    };
}
function generateRaw(options = {}) {
    const o = typeof options === 'string' ? { prompt: options } : options;
    const messages = Array.isArray(o.prompt)
        ? o.prompt.map(message => ({ ...message }))
        : [{ role: 'user', content: o.prompt ?? '' }];
    if (o.systemPrompt) messages.unshift({ role: 'system', content: o.systemPrompt });
    if (o.prefill) messages.push({ role: 'assistant', content: o.prefill });
    return requestGeneration(o, { raw_mode: true, raw_messages: messages });
}

function generateContextual(o) {
    return requestGeneration(o, {
        character: store.activeCharacterAvatar || '',
        chat_file: store.activeChatFile || '',
        prompt: [o.systemPrompt, o.prompt, o.prefill].filter(Boolean).join('\n'),
        preset: getActivePresetName(),
        worlds: o.skipWIAN ? [] : getGlobalActiveWorlds(),
        skip_world_info: Boolean(o.skipWIAN),
        chat_override: o.chatOverride,
        extension_prompts: o.extension_prompts,
        user_name: o.quietName || getUserName(),
        persona: getUserPersona(),
    });
}

const carrierNames = new Set([
    'submit_story_output', 'transam_content', 'output_everything_here', 'submit_output',
    'submit_response', 'output_response', 'deliver_response', 'return_response',
]);

export function extractCarrierToolText(calls, final = false) {
    for (const { name, args } of calls.values()) {
        if (!carrierNames.has(name)) continue;
        let value;
        try {
            value = JSON.parse(args);
        } catch {
            if (final) continue;
            // Complete only the first string field, leaving split JSON escapes for the next chunk.
            const partial = args.match(/^\s*\{\s*"[^"]+"\s*:\s*"((?:[^"\\]|\\(?:["\\/bfnrt]|u[\da-fA-F]{4}))*)/);
            if (!partial) continue;
            try { value = JSON.parse('"' + partial[1] + '"'); } catch { continue; }
        }
        if (typeof value === 'string' && value) return value;
        if (!value || typeof value !== 'object') continue;
        for (const key of ['response', 'content', 'text', 'output', 'reply', 'story', ...Object.keys(value)]) {
            if (typeof value[key] === 'string' && value[key]) return value[key];
        }
    }
    return '';
}

export function decodeCarrierStreamDelta(state, choice) {
    const part = choice?.delta ?? choice?.message;
    if (typeof part?.content === 'string' && part.content) state.content += part.content;

    for (const [position, tool] of (part?.tool_calls ?? []).entries()) {
        const index = tool.index ?? position;
        const call = state.calls.get(index) ?? { name: '', args: '' };
        if (tool.id) call.id = tool.id;
        if (tool.function?.name) call.name = tool.function.name;
        call.args += tool.function?.arguments ?? '';
        state.calls.set(index, call);
    }
    return state.content || extractCarrierToolText(state.calls);
}

export function functionCalls(state) {
    return [...state.calls].map(([index, { id, name, args }]) => ({
        id: id || 'call_' + index, type: 'function', function: { name, arguments: args },
    }));
}

async function requestGeneration(o, input) {
    const state = { calls: new Map(), content: '' };
    const conn = o.connection ?? resolveActiveConnection();
    const ac = new AbortController();
    let output = '';
    pending.add(ac);
    try {
        const preview = input.raw_mode ? null : await api.previewPrompt({
            ...input, max_tokens: o.responseLength, image: o.quietImage,
        }, ac.signal);
        ac.signal.throwIfAborted();
        const data = {
            ...api.completionConnection(conn),
            type: input.raw_mode ? 'raw' : 'quiet',
            messages: input.raw_messages ?? preview?.messages,
            model: o.model || conn.model || '',
            max_tokens: o.responseLength || o.max_tokens || preview?.max_tokens,
            tools: o.tools, tool_choice: o.tool_choice,
            voidwaifu_preset: input.preset, voidwaifu_enable_actions: false,
        };
        await eventSource.emit(E.CHAT_COMPLETION_SETTINGS_READY, data, { customProviderId: '' });
        await api.streamOpenAIChatCompletion(data, parsed => {
            output = decodeCarrierStreamDelta(state, parsed.choices?.[0]);
        }, ac.signal);
        return output || extractCarrierToolText(state.calls, true);
    } finally {
        pending.delete(ac);
    }
}
const generateQuietPrompt = (o) =>
    generateContextual(typeof o === 'string' ? { prompt: o } : { ...o, prompt: o?.quietPrompt ?? o?.prompt });
function stopGeneration() {
    for (const c of pending) c.abort();
    if (hooks.stopGeneration) return hooks.stopGeneration();
    store.abortController?.abort();
}
function render() {
    if (hooks.renderMessages) return hooks.renderMessages();
    emitState('messages');
}
async function addOneMessage(mes, opts = {}) {
    let index = store.messages.indexOf(mes);
    if (index < 0) {
        index =
            opts.insertBefore ?? (opts.insertAfter != null ? opts.insertAfter + 1 : store.messages.length);
        store.messages.splice(index, 0, mes);
        await eventSource.emit(mes.is_user ? E.MESSAGE_SENT : E.MESSAGE_RECEIVED, index);
    }
    if (hooks.renderMessages) await hooks.renderMessages();
    else {
        emitState('messages');
        await eventSource.emit(mes.is_user ? E.USER_MESSAGE_RENDERED : E.CHARACTER_MESSAGE_RENDERED, index);
    }
    return index;
}
async function sendMessage(text) {
    if (store.streaming) return;
    if (hooks.sendMessage) return hooks.sendMessage(text);
    await addOneMessage({
        name: getUserName(),
        is_user: true,
        is_system: false,
        mes: text,
        send_date: utils.humanizedDateTime(),
        extra: {},
    });
    await saveChat();
    return text;
}
async function sendSystemMessage(type, text) {
    await addOneMessage({
        name: 'System',
        mes: text,
        is_user: false,
        is_system: true,
        send_date: utils.humanizedDateTime(),
        extra: { type },
    });
    await saveChat();
    return text;
}
async function deleteMessage(i) {
    if (hooks.deleteMessage) return hooks.deleteMessage(i);
    if (!store.messages[i]) return;
    store.messages.splice(i, 1);
    await render();
    await saveChat();
    await eventSource.emit(E.MESSAGE_DELETED, store.messages.length);
}
async function updateMessageBlock(i, m) {
    if (m) store.messages[i] = m;
    if (hooks.updateMessage) await hooks.updateMessage(i, m);
    else await render();
    await eventSource.emit(E.MESSAGE_UPDATED, i);
}
async function clearChat() {
    if (hooks.clearChat) return hooks.clearChat();
    store.messages = [];
    await render();
    await saveChat();
}
async function openCharacterChat(file) {
    if (hooks.openChat) return hooks.openChat(file);
    const avatar = store.activeCharacterAvatar,
        data = await api.getChat(avatar, file);
    if (store.activeCharacterAvatar !== avatar) return;
    Object.assign(store, {
        activeChatFile: data.file_name || file,
        chatHeader: data.header || {},
        messages: data.messages || [],
        chatSize: data.file_size ?? data.size ?? 0,
        chatTailHash: data.tail_hash || '',
    });
    await render();
    await eventSource.emit(E.CHAT_CHANGED, rt.chatId);
    await eventSource.emit(E.CHAT_LOADED, rt.chatId);
}
async function selectCharacterById(id) {
    const avatar = store.characters[id]?.avatar;
    if (!avatar) return;
    if (hooks.selectCharacter) return hooks.selectCharacter(avatar);
    const card = await api.getCharacter(avatar);
    Object.assign(store, {
        activeCharacterAvatar: avatar,
        activeCharacter: card,
        activeChatFile: null,
        chatHeader: {},
        messages: [],
    });
    if (store.characters[id].chat) return openCharacterChat(store.characters[id].chat);
    return render();
}
export async function interceptHistory(history, type) {
    const snapshot = JSON.stringify(history);
    const copy = JSON.parse(snapshot);
    const result = await loader.runGenerateInterceptors(copy, rt.maxContext, type);
    if (JSON.stringify(copy) !== snapshot) {
        result.chatOverride = copy.map(({ name, mes, is_user, is_system }) => ({ name, mes, is_user, is_system }));
    }
    return result;
}

async function Generate(type = 'normal', params = {}) {
    if (hooks.generate) return hooks.generate(type, params);
    if (type === 'quiet') return generateQuietPrompt({
        ...(typeof params === 'string' ? { quietPrompt: params } : params),
        extension_prompts: await serializeExtensionPrompts(type),
    });
    // A background refresh can replace the message array for the same chat.
    const { activeCharacterAvatar: avatar, activeChatFile: file } = store;
    const sameChat = () => avatar === store.activeCharacterAvatar && file === store.activeChatFile;
    const replace = type === 'regenerate' || type === 'swipe';
    const extend = type === 'continue';
    if (!replace && !extend && !['normal', '', 'impersonate'].includes(type)) {
        throw new Error('Unsupported generation mode: ' + type);
    }
    const index = replace ? rt.chat.findLastIndex(m => !m.is_user) : rt.chat.length - 1;
    if ((replace || extend) && index < 0) throw new Error('No message to ' + type);
    const history = replace ? rt.chat.slice(0, index) : rt.chat;
    const { aborted, chatOverride } = await interceptHistory(history, type);
    if (aborted || !sameChat()) return;
    const text = await generateContextual({
        ...params,
        prompt: params.quietPrompt ?? params.prompt ?? (type === 'impersonate' ? 'Write the next message as ' + getUserName() + '.' :
            extend ? 'Continue the previous reply without repeating it.' : ''),
        chatOverride: chatOverride ?? (replace ? history : undefined),
        skipWIAN: params.skipWIAN,
        extension_prompts: await serializeExtensionPrompts(type),
    });
    if (!sameChat() || type === 'impersonate') return text;
    if (replace || extend) {
        const target = rt.chat[index];
        if (!target || (replace && target.is_user)) throw new Error('Generation target changed');
        if (replace) {
            if (!target.swipes?.length) target.swipes = [target.mes];
            target.swipe_info ??= target.swipes.map(() => ({ send_date: target.send_date, extra: target.extra }));
            target.swipe_id = target.swipes.push(text) - 1;
            target.swipe_info[target.swipe_id] = { send_date: utils.humanizedDateTime(), extra: {} };
            target.mes = text;
        } else {
            target.mes += text;
            if (target.swipes?.length) target.swipes[target.swipe_id ?? 0] = target.mes;
        }
        await saveChat();
        render();
        return text;
    }
    await addOneMessage({
        name: rt.name2,
        is_user: false,
        is_system: false,
        mes: text,
        send_date: utils.humanizedDateTime(),
        extra: {},
    });
    await saveChat();
    return text;
}
async function writeExtensionField(id, key, value) {
    const summary = store.characters[id];
    if (!summary) throw Error('Unknown character');
    const card = await api.getCharacter(summary.avatar);
    const fields = card.data ?? card;
    utils.setValueByPath((fields.extensions ??= {}), key, value === rt.constants.unset ? undefined : value);
    await api.saveCharacter({ ...card, ...fields, avatar: summary.avatar });
    for (const target of [
        summary,
        store.activeCharacterAvatar === summary.avatar && store.activeCharacter,
    ].filter(Boolean)) {
        target.extensions = fields.extensions;
        (target.data ??= {}).extensions = fields.extensions;
    }
    await eventSource.emit(E.CHARACTER_EDITED, id);
}
async function writeExtensionFieldBulk(avatars, key, value, { filterPath } = {}) {
    for (const [id, c] of store.characters.entries())
        if (
            (!avatars?.length || avatars.includes(c.avatar) || avatars.includes(id)) &&
            (!filterPath || utils.getValueByPath(c, filterPath) !== undefined)
        )
            await writeExtensionField(id, key, value);
}
async function updateWorldInfoList() {
    const res = await api.listWorlds();
    store.worlds = (res.worlds ?? res.books ?? res.items ?? res).map((w) => w.name || w.file || w);
    emitState('worlds');
    return store.worlds;
}
async function saveWorldInfo(name, data) {
    await api.saveWorld(name, data);
    if (store.activeWorldName === name) store.activeWorldData = data;
    if (!store.worlds.includes(name)) store.worlds = [...store.worlds, name];
    await eventSource.emit(E.WORLDINFO_UPDATED, name, data);
}
const tools = new Map();
const ToolManager = {
    registerFunctionTool(tool) {
        tools.set(tool.name, tool);
    },
    unregisterFunctionTool: (name) => tools.delete(name),
    isToolCallingSupported: () => !!rt.chatCompletionSettings.function_calling,
    canPerformToolCalls: () => ToolManager.isToolCallingSupported() && tools.size > 0,
    getTools: () => [...tools.values()].filter((t) => typeof t.shouldRegister !== 'function' || Boolean(t.shouldRegister())),
};
export function getRegisteredOpenAITools() {
    return ToolManager.getTools().filter(t => !carrierNames.has(t.name)).map(({ name, description, parameters }) => ({
        type: 'function', function: { name, description, parameters },
    }));
}

export async function invokeRegisteredToolCall(name, argsJson) {
    try {
        const result = await tools.get(name).action(JSON.parse(argsJson || '{}'));
        return typeof result === 'string' ? result : JSON.stringify(result ?? null);
    } catch (err) {
        return JSON.stringify({ error: err?.message || String(err) });
    }
}

const prefix = 'vw:st:';
class AccountStorage {
    getItem(k) {
        return localStorage.getItem(prefix + k);
    }
    setItem(k, v) {
        localStorage.setItem(prefix + k, v);
    }
    removeItem(k) {
        localStorage.removeItem(prefix + k);
    }
    getState() {
        return Object.fromEntries(
            Object.keys(localStorage)
                .filter((k) => k.startsWith(prefix))
                .map((k) => [k.slice(prefix.length), localStorage.getItem(k)]),
        );
    }
    clear() {
        for (const k of Object.keys(localStorage)) if (k.startsWith(prefix)) localStorage.removeItem(k);
    }
}
const formatters = new Set();
export function registerMessageFormatter(fn) {
    formatters.add(fn);
    return () => formatters.delete(fn);
}
export function formatExtensionMessage(text, idx, isUser) {
    for (const fn of formatters)
        try {
            const value = fn(text, idx, isUser);
            if (typeof value === 'string') text = value;
        } catch (e) {
            console.error(e);
        }
    return text;
}
const stages = { BEFORE_REGEX: 'beforeRegex', AFTER_REGEX: 'afterRegex', AFTER_MARKDOWN: 'afterMarkdown' };
const formatting = [];
const MessageFormatter = {
    stage: stages,
    order: { EARLIEST: 0, EARLY: 10, NORMAL: 50, LATE: 90, LATEST: 100 },
    addHook(fn, { stage = stages.AFTER_MARKDOWN, order = 50 } = {}) {
        const item = { fn, stage, order };
        formatting.push(item);
        formatting.sort((a, b) => a.order - b.order);
        return () => utils.removeFromArray(formatting, item);
    },
    runStage(stage, text, base) {
        for (const h of formatting)
            if (h.stage === stage)
                try {
                    text = h.fn(text, { ...base, stage }) ?? text;
                } catch (e) {
                    console.error(e);
                }
        return text;
    },
    format: messageFormatting,
};
function messageFormatting(text, characterName, isSystem, isUser, messageId) {
    const ctx = { characterName, isSystem, isUser, messageId };
    text = formatExtensionMessage(text, messageId, isUser);
    for (const s of [stages.BEFORE_REGEX, stages.AFTER_REGEX]) text = MessageFormatter.runStage(s, text, ctx);
    const div = document.createElement('div');
    div.append(renderMarkdown(text));
    return DOMPurify.sanitize(MessageFormatter.runStage(stages.AFTER_MARKDOWN, div.innerHTML, ctx));
}
const locales = new Map();
const translate = (key, fallback) =>
    locales.get(i18n.getLanguage())?.[key] ??
    (i18n.t(key) === key && typeof fallback === 'string' ? fallback : i18n.t(key));
function t(parts, ...args) {
    if (typeof parts === 'string') return i18n.t(parts, args[0]);
    return utils.stringFormat(
        translate(parts.reduce((s, p, i) => s + (i ? '{' + (i - 1) + '}' : '') + p, '')),
        ...args,
    );
}
const getTokenCount = (s, padding = 0) =>
    Math.ceil(new TextEncoder().encode(String(s ?? '')).length / 3.35) + Number(padding);
const getPresetManager = () => ({
    getSelectedPresetName: getActivePresetName,
    getSelectedPreset: () => store.presets.indexOf(getActivePresetName()),
    findPreset: name => store.presets.indexOf(name),
    getAllPresets: () => [...store.presets],
    deletePreset: api.deletePreset,
    getPresetList: () => ({
        presets: store.presets.map(name => name === getActivePresetName() ? store.activePresetData ?? rt.oai_settings : {name}),
        preset_names: Object.fromEntries(store.presets.map((name, index) => [name, index])),
        settings: rt.oai_settings,
    }),
    getPresetByName: api.getPreset,
    savePreset: api.savePreset,
    selectPreset: async (name) => {
        const presetData = await api.getPreset(name);
        syncActivePresetToSettings(presetData, name);
        rt.chatCompletionSettings.preset_settings_openai = name;
        saveSettingsDebounced();
        await eventSource.emit(E.PRESET_CHANGED, name);
    },
});
const getContext = () => rt;
const localesFor = (lang, data) => locales.set(lang, { ...locales.get(lang), ...data });
const getCard = () =>
    store.activeCharacter?.avatar && store.activeCharacter.avatar !== store.activeCharacterAvatar
        ? (store.characters[rt.characterId] ?? {})
        : (store.activeCharacter ?? store.characters[rt.characterId] ?? {});
function getCharacterCardFields({ chid } = {}) {
    const source = chid == null ? getCard() : (store.characters[chid] ?? {});
    const c = { ...source, ...source.data };
    return {
        ...c,
        persona: getUserPersona(),
        system: c.system_prompt,
        jailbreak: c.post_history_instructions,
        version: c.character_version,
        creatorNotes: c.creator_notes,
        firstMessage: c.first_mes,
        alternateGreetings: c.alternate_greetings,
        mesExamples: c.mes_example,
        charDepthPrompt: c.extensions?.depth_prompt?.prompt,
    };
}
const doExtrasFetch = (url, opts = {}) => {
    const headers = new Headers(opts.headers);
    if (new URL(url, location.href).origin === location.origin) headers.set('X-VoidWaifu-Client', '1');
    return fetch(url, { ...opts, headers });
};
class ChatCompletionService {
    static async processRequest(settings, params) {
        const { connection, responseLength, prompt, ...options } = params ?? settings;
        const input = options.messages ?? prompt ?? '';
        const data = {
            ...api.completionConnection(connection ?? resolveActiveConnection()),
            type: 'raw', stream: false, max_tokens: responseLength, voidwaifu_enable_actions: false,
            ...options, messages: Array.isArray(input) ? input : [{ role: 'user', content: input }],
        };
        const ac = new AbortController();
        pending.add(ac);
        try {
            await eventSource.emit(E.CHAT_COMPLETION_SETTINGS_READY, data, { customProviderId: '' });
            const response = {};
            const states = new Map();
            await api.streamOpenAIChatCompletion(data, chunk => {
                const { choices, ...metadata } = chunk;
                Object.assign(response, metadata);
                for (const [position, choice] of (choices ?? []).entries()) {
                    const index = choice.index ?? position;
                    const state = states.get(index) ?? { calls: new Map(), content: '', choice: {} };
                    states.set(index, state);
                    Object.assign(state.choice, choice);
                    if (!choice.delta) continue;
                    decodeCarrierStreamDelta(state, choice);
                    const message = state.choice.message ??= { role: 'assistant', content: null };
                    Object.assign(message, choice.delta);
                    if (state.content) message.content = state.content;
                    if (state.calls.size) message.tool_calls = functionCalls(state);
                    delete state.choice.delta;
                }
            }, ac.signal);
            response.choices = [...states.values()].map(state => state.choice);
            const first = response.choices[0];
            return { content: first?.message?.content ?? first?.text ?? null,
                tool_calls: first?.message?.tool_calls, finish_reason: first?.finish_reason, ...response };
        } finally {
            pending.delete(ac);
        }
    }
}
class ConnectionManagerRequestService {
    static async sendRequest(profileId, messages, maxTokens) {
        const id = String(profileId ?? '').trim();
        if (!id) return ChatCompletionService.processRequest({ messages, responseLength: maxTokens });

        const profiles = Object.values(extensionSettings().connectionManager?.profiles ?? {});
        const profile = profiles.find(p => p?.id === id) ?? profiles.find(p => p?.name === id);
        const engine = String(profile?.engine || profile?.provider || profile?.api ||
            profile?.chat_completion_source || id).trim().toLowerCase();
        const direct = engine.replace(/-cli$/, '');
        const provider = normalizeProviderId(engine === 'claude' ? 'claude-cli' : engine);
        if (!engine || (provider === 'custom' && engine !== 'custom') ||
            (!profile && !Object.hasOwn(store.engines.detected, direct))) {
            throw new Error(`Unsupported or unknown connection profile: ${profileId}`);
        }
        const settings = store.settings;
        const connection = resolveActiveConnection({
            ...settings,
            oai_settings: { ...settings.oai_settings, chat_completion_source: provider },
        });
        if (profile?.model) connection.model = profile.model;
        if (profile?.base_url) connection.baseUrl = profile.base_url;
        return ChatCompletionService.processRequest({ messages, responseLength: maxTokens, connection });
    }
}
const rt = {
    ...slash,
    ...popup,
    ...macros,
    ...utils,
    ...enums,
    ...ToolManager,
    store,
    api,
    i18n,
    showToast,
    openModal,
    getContext,
    getRequestHeaders,
    registerChatHooks,
    registerMessageFormatter,
    formatExtensionMessage,
    eventSource,
    EventEmitter,
    eventTypes: E,
    event_types: E,
    ToolManager,
    MessageFormatter,
    messageFormatter: MessageFormatter,
    onBindingSync(fn) {
        bindings.add(fn);
        fn(rt);
        return () => bindings.delete(fn);
    },
    syncBindings,
    get chat() {
        return store.messages;
    },
    set chat(v) {
        store.messages = v;
    },
    get characters() {
        return store.characters;
    },
    set characters(v) {
        store.characters = v;
    },
    get groups() {
        return store.rooms;
    },
    set groups(v) {
        store.rooms = v;
    },
    get user_avatar() {
        return store.settings.user_avatar || 'default-user.png';
    },
    printCharacters: () => emitState('characters'),
    get name1() {
        return getUserName();
    },
    set name1(v) {
        store.settings.name1 = v;
    },
    get name2() {
        return getCharacterCardFields().name || 'Assistant';
    },
    set name2(v) {
        store.activeCharacter = { ...getCharacterCardFields(), name: v, data: undefined };
    },
    get persona() {
        return getUserPersona();
    },
    get characterId() {
        return store.characters.findIndex((c) => c.avatar === store.activeCharacterAvatar);
    },
    get this_chid() {
        return rt.characterId;
    },
    set this_chid(v) {
        store.activeCharacterAvatar = store.characters[v]?.avatar;
        store.activeCharacter = store.characters[v];
    },
    get groupId() {
        return store.activeRoomId;
    },
    get selected_group() {
        return rt.groupId;
    },
    set selected_group(v) {
        store.activeRoomId = v;
    },
    get chatId() {
        return rt.groupId == null
            ? store.activeChatFile
            : (rt.groups.find((g) => g.id == rt.groupId)?.chat_id ?? rt.groupId);
    },
    getCurrentChatId: () => rt.chatId,
    getCurrentEntityId: () => rt.groupId ?? rt.characterId,
    get settings() {
        return store.settings;
    },
    get chatMetadata() {
        return metadata();
    },
    get chat_metadata() {
        return metadata();
    },
    set chat_metadata(v) {
        store.chatHeader.chat_metadata = v;
    },
    get extensionSettings() {
        return extensionSettings();
    },
    get extension_settings() {
        return extensionSettings();
    },
    set extension_settings(v) {
        store.settings.extension_settings = v;
    },
    get chatCompletionSettings() {
        return setting('oai_settings');
    },
    get oai_settings() {
        return rt.chatCompletionSettings;
    },
    get powerUserSettings() {
        return setting('power_user');
    },
    get power_user() {
        return rt.powerUserSettings;
    },
    get textCompletionSettings() {
        return setting('textgenerationwebui_settings');
    },
    get textgenerationwebui_settings() {
        return rt.textCompletionSettings;
    },
    get mainApi() {
        return store.settings.main_api || 'openai';
    },
    get main_api() {
        return rt.mainApi;
    },
    get onlineStatus() {
        return (
            store.settings.online_status ??
            (store.health.ok ? resolveActiveConnection().model || 'connected' : 'no_connection')
        );
    },
    get online_status() {
        return rt.onlineStatus;
    },
    get maxContext() {
        return Number(store.settings.max_context || rt.oai_settings.openai_max_context || 8192);
    },
    get max_context() {
        return rt.maxContext;
    },
    get streamingProcessor() {
        return store.streamingProcessor ?? (store.streaming ? store.abortController : null);
    },
    get is_send_press() {
        return store.streaming;
    },
    isGenerating: () => store.streaming || pending.size > 0,
    get world_names() {
        return store.worlds;
    },
    get selected_world_info() {
        return getGlobalActiveWorlds();
    },
    get world_info() {
        return (setting('world_info_settings').world_info ??= {});
    },
    get tags() {
        return (store.settings.tags ??= []);
    },
    get tagMap() {
        return setting('tag_map');
    },
    menuType: '',
    createCharacterData: {},
    extensionPrompts: prompts,
    extension_prompts: prompts,
    setExtensionPrompt,
    extension_prompt_types: { NONE: -1, IN_PROMPT: 0, IN_CHAT: 1, BEFORE_PROMPT: 2 },
    extension_prompt_roles: { SYSTEM: 0, USER: 1, ASSISTANT: 2 },
    saveChat,
    saveChatConditional: saveChat,
    saveMetadata,
    saveMetadataDebounced,
    saveSettingsDebounced,
    saveSettings,
    updateChatMetadata(data, reset = false) {
        store.chatHeader.chat_metadata = { ...(reset ? {} : metadata()), ...data };
    },
    cancelDebouncedMetadataSave: () => cancelDebouncedMetadataSave(),
    addOneMessage,
    sendMessage,
    sendMessageAsUser: sendMessage,
    deleteMessage,
    deleteLastMessage: () => deleteMessage(store.messages.length - 1),
    updateMessageBlock,
    clearChat,
    sendSystemMessage,
    printMessages: render,
    reloadCurrentChat: () =>
        hooks.reloadChat ? hooks.reloadChat() : openCharacterChat(store.activeChatFile),
    openCharacterChat,
    selectCharacterById,
    openGroupChat: async (id) => {
        store.activeRoomId = id;
        emitState('rooms');
    },
    renameChat: async (oldName, newName) => {
        await api.renameChat(store.activeCharacterAvatar, oldName, newName);
        if (store.activeChatFile === oldName) store.activeChatFile = newName;
        await eventSource.emit(E.CHAT_RENAMED, oldName, newName);
    },
    swipe: {
        left: (...args) => hooks.swipeLeft?.(...args),
        right: (...args) => hooks.swipeRight?.(...args),
        isAllowed: () => !store.streaming,
        state: () => (store.streaming ? 'swiping' : 'none'),
    },
    generate: Generate,
    Generate,
    stopGeneration,
    generateRaw,
    generateQuietPrompt,
    generateRawData: async (o) => ({ content: await generateRaw(o) }),
    ChatCompletionService,
    TextCompletionService: ChatCompletionService,
    ConnectionManagerRequestService,
    sendGenerationRequest: (type, data) => ChatCompletionService.processRequest(data),
    sendStreamingRequest: (type, data, signal) =>
        api.streamOpenAIChatCompletion(data, data.onEvent ?? (() => {}), signal),
    variables: { local: variables(false), global: variables(true) },
    AccountStorage,
    accountStorage: new AccountStorage(),
    writeExtensionField,
    writeExtensionFieldBulk,
    loadWorldInfo: api.getWorld,
    saveWorldInfo,
    getWorldInfoNames: () => [...store.worlds],
    updateWorldInfoList,
    reloadWorldInfoEditor: updateWorldInfoList,

    getPresetManager,
    getChatCompletionModel: () => resolveActiveConnection().model,
    getTokenizerModel: () => resolveActiveConnection().model,
    getTextGenServer: () => resolveActiveConnection().baseUrl,
    extractMessageFromData: (d) =>
        d?.choices?.[0]?.message?.content ?? d?.choices?.[0]?.text ?? d?.content ?? '',
    getCharacters: async () => {
        const r = await api.listCharacters();
        return (store.characters = r.characters ?? r.items ?? r);
    },
    getOneCharacter: api.getCharacter,
    getCharacterCardFields,
    getCharacterSource: () => getCharacterCardFields().extensions?.source,
    getThumbnailUrl: (type, file) => (type === 'avatar' ? api.getCharacterThumbUrl(file) : file),
    unshallowCharacter: async (id) =>
        Object.assign(rt.characters[id], await api.getCharacter(rt.characters[id].avatar)),
    getTokenCount,
    getTokenCountAsync: async (...args) => getTokenCount(...args),
    getTextTokens: (_, text) => Array.from(new TextEncoder().encode(text)),
    messageFormatting,
    parseReasoningFromString: (s) => {
        const { reasoning, body } = extractInlineThink(s);
        return { reasoning, content: body };
    },
    removeReasoningFromString: (s) => extractInlineThink(s).body,
    updateReasoningUI: render,
    getReasoningTemplateByName: (name) => rt.power_user.reasoning_templates?.find((t) => t.name === name),
    scrollChatToBottom() {
        const el = document.querySelector('#chat, #chat-stream, .vw-chat-stream');
        if (el) el.scrollTop = el.scrollHeight;
    },
    shouldSendOnEnter: () => store.enterToSend,
    t,
    translate,
    getCurrentLocale: i18n.getLanguage,
    addLocaleData: localesFor,
    loader,
    extensionLoader: loader,
    doExtrasFetch,
    modules: [],
    getApiUrl: () => extensionSettings().apiUrl || location.origin,
    symbols: { ignore: Symbol.for('ignore') },
    constants: { unset: '__@@UNSET@@__' },
    UNSET_VALUE: '__@@UNSET@@__',
};
for (const k of [
    'extensionTypes',
    'extensionNames',
    'activeExtensions',
    'extensionLoadErrors',
    'manifests',
    'loadedModules',
])
    rt[k] = loader[k];
for (const k of [
    'getExtensionManifest',
    'renderExtensionTemplate',
    'renderExtensionTemplateAsync',
    'runGenerateInterceptors',
    'discoverExtensions',
])
    rt[k] = loader[k].bind(loader);
rt.runGenerationInterceptors = rt.runGenerateInterceptors;
let initialized = false,
    loading;
export function getRuntime() {
    return rt;
}
export function initSTCompat() {
    if (initialized) return rt;
    initialized = true;
    globalThis.__VW_ST_RUNTIME__ = rt;
    watch(store, [
        'messages',
        'characters',
        'rooms',
        'activeCharacterAvatar',
        'activeCharacter',
        'activeRoomId',
        'activeChatFile',
        'chatHeader',
        'settings',
        'worlds',
        'health',
        'streaming',
        'streamingProcessor',
        'abortController',
    ]);
    observeNested();
    onState('*', syncBindings);
    if (typeof window !== 'undefined') {
        window.__VW_ST_RUNTIME__ = rt;
        installGlobals(rt);
    }
    return rt;
}
export function loadSTExtensions() {
    return (loading ??= loader.loadAllExtensions(initSTCompat()));
}
export const runGenerateInterceptors = (...args) => loader.runGenerateInterceptors(...args);
export {
    getContext,
    setExtensionPrompt,
    saveSettingsDebounced,
    saveMetadataDebounced,
    generateQuietPrompt,
    generateRaw,
};

// Additional context services shared by direct context consumers and module imports.
const providers = new Map(),
    scrapers = new Map(),
    debugFunctions = new Map(),
    helpers = new Map();
const customProviders = {
    apiVersion: 1,
    controls: {},
    register(owner, id, definition) {
        const key = owner + ':' + id;
        if (providers.has(key)) throw Error('Duplicate provider: ' + key);
        providers.set(key, { id: key, ownerExtension: owner, definition });
        eventSource.emit(E.CUSTOM_PROVIDER_REGISTRY_CHANGED, key);
        return { id: key, unregister: () => providers.delete(key) };
    },
    get: (id) => providers.get(id),
    list: () => [...providers.values()],
    active: () => rt.oai_settings.custom_provider_id,
    select(id) {
        if (!providers.has(id)) throw Error('Unknown provider: ' + id);
        rt.oai_settings.custom_provider_id = id;
        saveSettingsDebounced();
        return eventSource.emit(E.CUSTOM_CONNECTION_CHANGED, id);
    },
};
function sendButtons(disabled) {
    for (const button of document.querySelectorAll('#send_but,.vw-composer-box .vw-btn-primary'))
        button.disabled = disabled;
}
function showLoader() {
    document.body.setAttribute('aria-busy', 'true');
    document.body.style.cursor = 'progress';
}
function hideLoader() {
    document.body.removeAttribute('aria-busy');
    document.body.style.cursor = '';
}
Object.assign(loader, { show: showLoader, hide: hideLoader });
function ensureMessageMediaIsArray(mes) {
    const extra = (mes.extra ??= {});
    if (!Array.isArray(extra.media))
        extra.media = extra.image ? [{ url: extra.image, type: 'image', title: extra.title }] : [];
    return extra.media;
}
function scrollOnMediaLoad(el) {
    (el?.[0] ?? el)?.addEventListener('load', rt.scrollChatToBottom, { once: true });
}
function appendMediaToMessage(mes, target) {
    const parent = target?.[0] ?? target;
    for (const item of ensureMessageMediaIsArray(mes)) {
        const url = new URL(item.url, location.href);
        if (!['https:', 'http:', 'blob:'].includes(url.protocol)) continue;
        const node = document.createElement(
            item.type === 'video' ? 'video' : item.type === 'audio' ? 'audio' : 'img',
        );
        node.controls = true;
        node.src = url.href;
        node.title = item.title ?? '';
        scrollOnMediaLoad(node);
        parent.append(node);
    }
}
async function getWorldInfoPrompt(chat, maxContext, isDryRun = false) {
    const messages = chat.map((m) => ({
        role: m.is_user ? 'user' : 'assistant',
        content: m.mes ?? m.content ?? String(m),
    }));
    const res = await api.scanWorld({
        worlds: getGlobalActiveWorlds(),
        messages,
        text: messages.map((m) => m.content).join('\n'),
        token_budget: maxContext,
    });
    const matches = res.matches ?? res.matched ?? res.entries ?? res.results ?? [];
    const worldInfoBefore = matches
        .filter((m) => m.position !== 1)
        .map((m) => m.content)
        .join('\n');
    const worldInfoAfter = matches
        .filter((m) => m.position === 1)
        .map((m) => m.content)
        .join('\n');
    if (!isDryRun && matches.length) await eventSource.emit(E.WORLD_INFO_ACTIVATED, matches);
    return {
        ...res,
        worldInfoBefore,
        worldInfoAfter,
        worldInfoString: worldInfoBefore + worldInfoAfter,
        allActivatedEntries: new Set(matches),
    };
}
Object.assign(rt, {
    customProviders,
    showLoader,
    hideLoader,
    getWorldInfoPrompt,
    CONNECT_API_MAP: {},
    activateSendButtons: () => sendButtons(false),
    deactivateSendButtons: () => sendButtons(true),
    async saveReply({ getMessage, title = '', swipes = [], reasoning = '' }) {
        const mes = {
            name: rt.name2,
            is_user: false,
            is_system: false,
            mes: typeof getMessage === 'function' ? getMessage() : getMessage,
            send_date: utils.humanizedDateTime(),
            title,
            swipes,
            extra: { reasoning },
        };
        await addOneMessage(mes);
        await saveChat();
        return mes;
    },
    registerHelper: (name, fn) => helpers.set(name, fn),
    registerDebugFunction: (id, name, description, fn) => debugFunctions.set(id, { name, description, fn }),
    registerDataBankScraper: (scraper) => scrapers.set(scraper.id ?? scraper.name, scraper),
    async importFromExternalUrl(url, { preserveFileName } = {}) {
        const response = await fetch(url);
        if (!response.ok) throw Error(response.statusText);
        const blob = await response.blob();
        return api.importCharacter(
            new File([blob], preserveFileName || new URL(url).pathname.split('/').pop(), { type: blob.type }),
        );
    },
    importTags(names, avatar = store.activeCharacterAvatar) {
        const ids = (rt.tagMap[avatar] ??= []);
        for (const name of names) {
            let tag = rt.tags.find((t) => t.name === name);
            if (!tag) {
                tag = { id: utils.uuidv4(), name };
                rt.tags.push(tag);
            }
            if (!ids.includes(tag.id)) ids.push(tag.id);
        }
        return api.patchSettings({ tags: rt.tags, tag_map: rt.tagMap });
    },
    appendMediaToMessage,
    ensureMessageMediaIsArray,
    scrollOnMediaLoad,
    getMediaDisplay: (m) => m.extra?.media_display || rt.power_user.media_display || 'list',
    getMediaIndex: (m) => (m.extra?.media?.[m.extra.media_index] ? m.extra.media_index : 0),
    convertCharacterBook: (book) => ({
        originalData: book,
        entries: Object.fromEntries(
            book.entries.map((e, i) => [
                e.id ?? i,
                {
                    ...e,
                    ...e.extensions,
                    uid: e.id ?? i,
                    key: e.keys ?? [],
                    keysecondary: e.secondary_keys ?? [],
                    disable: e.enabled === false,
                    order: e.insertion_order,
                    position: e.position === 'after_char' ? 1 : 0,
                },
            ]),
        ),
    }),
    unshallowGroupMembers: async (id = rt.groupId) =>
        Promise.all(
            (rt.groups.find((g) => g.id == id)?.members ?? [])
                .map((a) => rt.characters.findIndex((c) => c.avatar === a))
                .filter((i) => i >= 0)
                .map(rt.unshallowCharacter),
        ),
    openThirdPartyExtensionMenu: () =>
        document.querySelector('#extensionsMenuButton, [data-view="extensions"]')?.click(),
});
