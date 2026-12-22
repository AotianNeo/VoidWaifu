const rt = globalThis.__VW_ST_RUNTIME__;
export const { registerDebugFunction } = rt;
export let power_user;
rt.onBindingSync(() => {
    ({ power_user } = rt);
});
export const chat_styles = {
    DEFAULT: 0,
    BUBBLES: 1,
    DOCUMENT: 2,
};
export const send_on_enter_options = {
    DISABLED: -1,
    AUTO: 0,
    ENABLED: 1,
};
export const MAX_CONTEXT_DEFAULT = 8192,
    MAX_RESPONSE_DEFAULT = 2048,
    collapseNewlines = (s) => s.replace(/\n{2,}/g, '\n'),
    getContextSettings = () => rt.power_user.context;
export const persona_description_positions = {
    IN_PROMPT: 0,
    AFTER_CHAR: 1,
    TOP_AN: 2,
    BOTTOM_AN: 3,
    AT_DEPTH: 4,
    NONE: 9,
};
export function flushEphemeralStoppingStrings() {
    return rt.power_user.ephemeralStoppingStrings?.splice(0) ?? [];
}
