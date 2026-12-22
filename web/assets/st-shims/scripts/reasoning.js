const rt = globalThis.__VW_ST_RUNTIME__;
export const {
    parseReasoningFromString,
    removeReasoningFromString,
    getReasoningTemplateByName,
    updateReasoningUI,
} = rt;

export const extractReasoningFromData = (d) =>
    d?.choices?.[0]?.message?.reasoning_content ?? d?.reasoning ?? '';
export const formatReasoning = (reasoning, content) => '<think>' + reasoning + '</think>' + content;
