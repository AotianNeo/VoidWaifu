const rt = globalThis.__VW_ST_RUNTIME__;
export const {
    getContext,
    eventSource,
    event_types,
    getRequestHeaders,
    activateSendButtons,
    deactivateSendButtons,
    saveReply,
    appendMediaToMessage,
    ensureMessageMediaIsArray,
    getMediaDisplay,
    getMediaIndex,
    scrollOnMediaLoad,
    saveSettingsDebounced,
    saveSettings,
    saveChat,
    saveChatConditional,
    saveMetadata,
    saveMetadataDebounced,
    updateChatMetadata,
    getCurrentChatId,
    reloadCurrentChat,
    renameChat,
    openCharacterChat,
    selectCharacterById,
    getCharacters,
    getOneCharacter,
    getCharacterCardFields,
    getCharacterSource,
    getThumbnailUrl,
    setExtensionPrompt,
    extension_prompts,
    extension_prompt_types,
    extension_prompt_roles,
    Generate,
    generateQuietPrompt,
    generateRaw,
    generateRawData,
    stopGeneration,
    isGenerating,
    sendStreamingRequest,
    sendGenerationRequest,
    extractMessageFromData,
    addOneMessage,
    deleteLastMessage,
    deleteMessage,
    updateMessageBlock,
    sendSystemMessage,
    sendMessageAsUser,
    clearChat,
    printMessages,
    scrollChatToBottom,
    messageFormatting,
    substituteParams,
    substituteParamsExtended,
    getTokenCount,
    getTokenCountAsync,
    callPopup,
    callGenericPopup,
    registerMessageFormatter,
} = rt;
export let chat,
    characters,
    name1,
    name2,
    this_chid,
    chat_metadata,
    main_api,
    online_status,
    max_context,
    streamingProcessor,
    selected_group,
    groups,
    settings,
    is_send_press;
rt.onBindingSync(() => {
    ({
        chat,
        characters,
        name1,
        name2,
        this_chid,
        chat_metadata,
        main_api,
        online_status,
        max_context,
        streamingProcessor,
        selected_group,
        groups,
        settings,
        is_send_press,
    } = rt);
});

export const chatElement = rt.libs.$('#chat, #chat-stream, .vw-chat-stream'),
    MAX_INJECTION_DEPTH = 10000,
    systemUserName = 'System',
    neutralCharacterName = 'Assistant',
    default_avatar = 'img/ai4.png',
    system_avatar = 'img/five.png',
    default_user_avatar = 'img/user-default.png',
    comment_avatar = 'img/quill.png',
    displayVersion = 'VoidWaifu',
    CLIENT_VERSION = 'VoidWaifu',
    animation_duration = 125,
    animation_easing = 'ease-in-out';
export let amount_gen, menu_type, settingsReady;
rt.onBindingSync(() => {
    amount_gen = rt.oai_settings.openai_max_tokens || rt.settings.amount_gen || 80;
    menu_type = rt.menuType;
    settingsReady = !!rt.settings;
});
export const swipe_left = rt.swipe.left,
    swipe_right = rt.swipe.right;
export const getMaxContextSize = () => rt.maxContext;
export const getNextMessageId = () => rt.chat.length;
export { user_avatar } from './scripts/personas.js';
export const { unshallowCharacter, printCharacters } = rt;
export const system_message_types = {
    HELP: 'help',
    WELCOME: 'welcome',
    NARRATOR: 'narrator',
    GENERIC: 'generic',
    COMMENT: 'comment',
    EMPTY: 'empty',
    SLASH_COMMANDS: 'slash_commands',
    FORMATTING: 'formatting',
    HOTKEYS: 'hotkeys',
    MACROS: 'macros',
    WELCOME_PROMPT: 'welcome_prompt',
    ASSISTANT_NOTE: 'assistant_note',
    ASSISTANT_MESSAGE: 'assistant_message',
};
export const isOdd = (n) => n % 2 !== 0;
export const countOccurrences = (value, part) => (part ? value.split(part).length - 1 : 0);
export const getExtensionPromptRoleByName = (name) =>
    [0, 1, 2].includes(name) ? name : (extension_prompt_roles[String(name).toUpperCase()] ?? 0);
export const baseChatReplace = (value, user, char) =>
    substituteParams(
        String(value ?? '')
            .replace(/<USER>|{{user}}/gi, () => user ?? name1)
            .replace(/<BOT>|{{char}}/gi, () => char ?? name2),
    );
export function parseMesExamples(value, instruct) {
    const header =
        main_api === 'openai' || instruct ? '<START>\n' : rt.power_user.context?.example_separator || '';
    return (value || '')
        .split(/<START>/i)
        .filter((s) => s.trim())
        .map((s) => header + s.trim() + '\n');
}
export function getBiasStrings(text, type) {
    if (['continue', 'impersonate'].includes(type))
        return { messageBias: '', promptBias: '', isUserPromptBias: false };
    const messageBias = text?.match(/{{bias\s+([^}]+)}}/i)?.[1] || '';
    const prior =
        !text &&
        chat.findLast((m, i) => (type !== 'swipe' || i < chat.length - 1) && (m.is_user || m.is_system))
            ?.extra?.bias;
    const bias = messageBias || prior || rt.power_user.user_prompt_bias || '';
    return {
        messageBias: substituteParams(messageBias),
        promptBias: substituteParams(bias),
        isUserPromptBias: bias === rt.power_user.user_prompt_bias,
    };
}
export function cleanUpMessage({ getMessage = '', stoppingStrings, isImpersonate, trimNames = true } = {}) {
    let text = String(getMessage).replace(/\r/g, '');
    for (const stop of stoppingStrings ?? []) if (stop) text = text.split(stop)[0];
    const prefix = (isImpersonate ? name1 : name2) + ':';
    if (trimNames && text.startsWith(prefix)) text = text.slice(prefix.length);
    return text.trim();
}
export async function deleteCharacter(key, { deleteChats = true } = {}) {
    await rt.api.deleteCharacter(characters[key]?.avatar ?? key, deleteChats);
    await getCharacters();
    printCharacters();
}
export async function getPastCharacterChats(id) {
    const avatar = characters[id ?? this_chid]?.avatar;
    if (!avatar) return [];
    const result = await rt.api.listChats(avatar);
    return result.chats ?? result;
}
export const saveCharacterDebounced = rt.debounce(async () => {
    const card = rt.store.activeCharacter;
    if (card) await rt.api.saveCharacter(card);
});
export function setUserName(name) {
    rt.name1 = name;
    rt.syncBindings();
    return rt.api.patchSettings({ name1: name });
}
export const setGenerationProgress = (percent) =>
    document.querySelector('#send_textarea')?.style.setProperty('--prog', percent + '%');
export const showSwipeButtons = () => rt.libs.$('.swipe_left, .swipe_right').show();
export const reloadMarkdownProcessor = () => rt.printMessages();
