const rt = globalThis.__VW_ST_RUNTIME__;
export const { tokenizers, getTokenCount, getTokenCountAsync, getTextTokens, getTokenizerModel } = rt;
export const BYTES_PER_TOKEN = 3.35,
    getFriendlyTokenizerName = () => ({ tokenizerKey: 'NONE', tokenizerName: 'Estimate' });
