import { parseRegexFromString } from '../../world-info.js';
const rt = globalThis.__VW_ST_RUNTIME__;
export const regex_placement = {
    MD_DISPLAY: 0,
    USER_INPUT: 1,
    AI_OUTPUT: 2,
    SLASH_COMMAND: 3,
    WORLD_INFO: 5,
    REASONING: 6,
};
export function getRegexedString(rawString, placement, params = {}) {
    if (typeof rawString !== 'string') return '';
    const { characterOverride: key, depth, isMarkdown, isPrompt, isEdit } = params;
    const character =
        (typeof key === 'object'
            ? key
            : (rt.characters[key] ?? rt.characters.find((c) => c.name === key || c.avatar === key))) ??
        rt.store.activeCharacter ??
        rt.characters[rt.this_chid];
    const extensions = character?.data?.extensions ?? character?.extensions;
    const local = extensions?.regex_scripts ?? extensions?.regex;
    let text = rawString;
    for (const scripts of [rt.extension_settings.regex, local]) {
        if (!Array.isArray(scripts)) continue;
        for (const s of scripts) {
            if (!s?.findRegex || s.disabled || !s.placement?.includes(placement) || (isEdit && !s.runOnEdit))
                continue;
            if (!(
                (s.markdownOnly && isMarkdown) ||
                (s.promptOnly && isPrompt) ||
                (!s.markdownOnly && !s.promptOnly && !isMarkdown && !isPrompt)
            ))
                continue;
            if (
                depth != null &&
                ((s.minDepth >= 0 && depth < s.minDepth) ||
                    (s.maxDepth != null && s.maxDepth >= 0 && depth > s.maxDepth))
            )
                continue;
            try {
                const regex = s.findRegex.startsWith('/')
                    ? parseRegexFromString(s.findRegex)
                    : new RegExp(s.findRegex, 'g');
                if (!regex) continue;
                text = text.replace(regex, (...args) => {
                    const groups = typeof args.at(-1) === 'object' ? args.pop() : {};
                    const captures = args.slice(0, -2);
                    const replacement = (s.replaceString ?? '').replace(
                        /{{match}}|\$(\d+|&|\$|<[^>]+>)/gi,
                        (_, token) => {
                            if (token === '$') return '$';
                            let value = token?.startsWith('<')
                                ? groups[token.slice(1, -1)]
                                : captures[Number(token) || 0];
                            for (const trim of s.trimStrings ?? []) value = value?.replaceAll(trim, '');
                            return value ?? '';
                        },
                    );
                    return rt.substituteParams(replacement);
                });
            } catch {
                /* Ignore malformed imported rules independently. */
            }
        }
    }
    return text;
}
