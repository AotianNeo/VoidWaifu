const rt = globalThis.__VW_ST_RUNTIME__;
export const { ConnectionManagerRequestService } = rt;

export const isWebLlmSupported = () => false;
export const getMultimodalCaption = (image, prompt) =>
    rt.generateQuietPrompt({ quietImage: image, quietPrompt: prompt });
export const generateWebLlmChatPrompt = (messages, params) => rt.generateRaw({ ...params, prompt: messages }),
    countWebLlmTokens = rt.getTokenCountAsync,
    getWebLlmContextSize = () => rt.maxContext;
