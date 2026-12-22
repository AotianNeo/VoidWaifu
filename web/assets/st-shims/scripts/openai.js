const rt = globalThis.__VW_ST_RUNTIME__;
export const { chat_completion_sources, getChatCompletionModel, ChatCompletionService } = rt;
export let oai_settings;
rt.onBindingSync(() => {
    ({ oai_settings } = rt);
});
export const sendOpenAIRequest = (type, messages, signal) => rt.generateRaw({ prompt: messages, signal });
import { Prompt, PromptCollection } from './PromptManager.js';
export class Message {
    constructor(role, content, identifier) {
        Object.assign(this, { role, content, identifier, tokens: 0 });
    }
    static async createAsync(...args) {
        const item = new Message(...args);
        item.tokens = await rt.getTokenCountAsync(item.content, 3);
        return item;
    }
    static fromPromptAsync(p) {
        return Message.createAsync(p.role, p.content, p.identifier);
    }
    async setName(name) {
        this.name = name;
    }
    getTokens() {
        return this.tokens;
    }
}
export class MessageCollection {
    constructor(identifier, ...items) {
        this.identifier = identifier;
        this.collection = items;
    }
    getCollection() {
        return this.collection;
    }
    add(item) {
        this.collection.push(item);
    }
    getItemByIdentifier(id) {
        return this.collection.find((item) => item?.identifier === id);
    }
    hasItemWithIdentifier(id) {
        return !!this.getItemByIdentifier(id);
    }
    flatten() {
        return this.collection.flatMap((m) => (m instanceof MessageCollection ? m.flatten() : [m]));
    }
    getTokens() {
        return this.flatten().reduce((sum, m) => sum + m.getTokens(), 0);
    }
    getChat() {
        return this.flatten().map(({ identifier, tokens, ...message }) => message);
    }
}
export class ChatCompletion {
    messages = new MessageCollection('root');
    tokenBudget = Infinity;
    getMessages() {
        return this.messages;
    }
    setTokenBudget(context, response) {
        this.tokenBudget = context - response;
    }
    reserveBudget(m) {
        this.tokenBudget -= typeof m === 'number' ? m : m.getTokens();
    }
    freeBudget(m) {
        this.tokenBudget += m.getTokens();
    }
    canAfford(m) {
        return this.tokenBudget >= m.getTokens();
    }
    canAffordAll(items) {
        return this.tokenBudget >= items.reduce((sum, m) => sum + m.getTokens(), 0);
    }
    add(item, position = null) {
        this.reserveBudget(item);
        this.messages.collection.splice(position ?? this.messages.collection.length, 0, item);
    }
    insert(m, id, position = 'end') {
        const items = this.messages.getItemByIdentifier(id).collection;
        this.reserveBudget(m);
        items.splice(position === 'end' ? items.length : position === 'start' ? 0 : position, 0, m);
    }
    insertAtStart(m, id) {
        this.insert(m, id, 'start');
    }
    insertAtEnd(m, id) {
        this.insert(m, id);
    }
    has(id) {
        return this.messages.hasItemWithIdentifier(id);
    }
    getTotalTokenCount() {
        return this.messages.getTokens();
    }
    getChat() {
        return this.messages.getChat();
    }
}
export const proxies = rt.settings.proxies ?? [];
export const promptManager = {
    get serviceSettings() {
        return rt.oai_settings;
    },
    get activeCharacter() {
        return rt.store.activeCharacter;
    },
    getPromptCollection() {
        return new PromptCollection(...(oai_settings.prompts ?? []).map((p) => new Prompt(p)));
    },
    preparePrompt(prompt) {
        return new Prompt({ ...prompt, content: rt.substituteParams(prompt.content ?? '') });
    },
    tokenHandler: { counts: {}, countAsync: rt.getTokenCountAsync },
};
export const setupChatCompletionPromptManager = () => promptManager;
export const isImageInliningSupported = () => !!oai_settings.image_inlining;
export const setOpenAIMessages = (chat) =>
    chat.map((m) => ({
        role: m.role ?? (m.is_user ? 'user' : m.is_system ? 'system' : 'assistant'),
        content: m.content ?? m.mes,
    }));
export const setOpenAIMessageExamples = (examples) =>
    examples.map((content) => [{ role: 'system', content }]);
export async function prepareOpenAIMessages(options = {}) {
    const {
        messages = setOpenAIMessages(rt.chat),
        messageExamples = [],
        extensionPrompts = rt.extension_prompts,
    } = options;
    const context = [
        options.systemPromptOverride,
        options.worldInfoBefore,
        options.charDescription,
        options.charPersonality,
        options.scenario,
        options.worldInfoAfter,
        ...Object.values(extensionPrompts).map((p) => p.value),
    ];
    const system = (content) => ({ role: 'system', content: rt.substituteParams(content) });
    const chat = [...context.filter(Boolean).map(system), ...messageExamples.flat(), ...messages];
    if (options.quietPrompt) chat.push(system(options.quietPrompt));
    return [chat, { total: rt.getTokenCount(JSON.stringify(chat)) }];
}
export function getStreamingReply(data, state) {
    const delta = data.choices?.[0]?.delta ?? data.delta;
    if (state && delta?.reasoning_content)
        state.reasoning = (state.reasoning || '') + delta.reasoning_content;
    return (
        delta?.content ??
        delta?.text ??
        data.candidates?.[0]?.content?.parts?.[0]?.text ??
        rt.extractMessageFromData(data)
    );
}
export function tryParseStreamingError(response, decoded) {
    let data;
    try {
        data = JSON.parse(decoded);
    } catch {
        return;
    }
    const error = data.error ?? data.detail?.error;
    if (error) throw Error(error.message || error.code || error || response.statusText);
}
