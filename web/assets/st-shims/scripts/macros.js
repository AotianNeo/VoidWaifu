const rt = globalThis.__VW_ST_RUNTIME__;
export const {
    MacrosParser,
    macros,
    registerMacro,
    unregisterMacro,
    substituteParams,
    substituteParamsExtended,
} = rt;

export const evaluateMacros = (...args) => rt.MacrosParser.parse(...args);
export const getLastMessageId = ({ filter, exclude_swipe_in_propress = true } = {}) =>
    rt.chat.findLastIndex(
        (m) =>
            (!exclude_swipe_in_propress || !m.swipes || !(m.swipe_id >= m.swipes.length)) &&
            (!filter || filter(m)),
    );
