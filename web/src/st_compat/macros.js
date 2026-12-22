import { MacroCategory, MacroValueType } from './enums.js';
const registry = new Map();
const rt = () => globalThis.__VW_ST_RUNTIME__ || {};
export function registerMacro(key, handler, description) {
    registry.set(key.toLowerCase(), { handler, description, legacy: true });
}
export function unregisterMacro(key) {
    return registry.delete(key.toLowerCase());
}
export const macros = {
    category: MacroCategory,
    valueType: MacroValueType,
    engine: { evaluate: (...args) => MacrosParser.parse(...args) },
    registerAlias(name, alias) {
        const def = registry.get(name.toLowerCase());
        if (def) registry.set(alias.toLowerCase(), def);
    },
    register(name, def) {
        registry.set(name.toLowerCase(), def);
        return () => unregisterMacro(name);
    },
    registry: {
        registerMacro: (...args) => macros.register(...args),
        unregisterMacro,
        getMacro: (name) => registry.get(name.toLowerCase()),
        hasMacro: (name) => registry.has(name.toLowerCase()),
    },
};
function roll(spec) {
    const match = /^(\d*)d(\d+)([+-]\d+)?$/i.exec(spec);
    if (!match) return '';
    let total = Number(match[3] || 0);
    for (let i = 0; i < Math.min(Number(match[1] || 1), 10000); i++)
        total += 1 + Math.floor(Math.random() * Number(match[2]));
    return total;
}
export class MacrosParser {
    static registerMacro = registerMacro;
    static unregisterMacro = unregisterMacro;
    static get(key) {
        return registry.get(key.toLowerCase())?.handler;
    }
    static has(key) {
        return registry.has(key.toLowerCase());
    }
    static populateEnv(env = {}) {
        for (const [k, def] of registry) if (def.legacy) env[k] = def.handler;
        const c = rt(),
            chat = c.chat || [],
            date = new Date();
        const card = c.getCharacterCardFields?.() || c.characters?.[c.characterId] || {};
        const last = (user) => chat.findLast((m) => !m.is_system && !!m.is_user === user)?.mes || '';
        return {
            user: c.name1,
            char: c.name2,
            persona: c.persona,
            description: card.description,
            personality: card.personality,
            scenario: card.scenario,
            mesExamples: card.mes_example,
            lastMessage: chat.at(-1)?.mes,
            lastMessageId: chat.length - 1,
            lastUserMessage: last(true),
            lastCharMessage: last(false),
            time: date.toLocaleTimeString(),
            date: date.toLocaleDateString(),
            weekday: date.toLocaleDateString(undefined, { weekday: 'long' }),
            isotime: date.toTimeString().slice(0, 8),
            isodate: new Date(+date - date.getTimezoneOffset() * 60000).toISOString().slice(0, 10),
            newline: '\n',
            original: '',
            group: '',
            noop: '',
            ...env,
        };
    }
    static parse(text, env = {}, post = (x) => x) {
        const values = new Map(
            Object.entries({ ...this.populateEnv(), ...env }).map(([k, v]) => [k.toLowerCase(), v]),
        );
        let result = String(text ?? '')
            .replace(/\s*{{trim}}\s*/gi, '')
            .replace(/{{\/\/[\s\S]*?}}/g, '');
        for (let pass = 0; pass < 16; pass++) {
            const next = result.replace(/{{([^{}]+)}}/g, (raw, body, offset) => {
                const [key, ...args] = body.split('::').map((x) => x.trim());
                const name = key.toLowerCase(),
                    def = registry.get(name);
                try {
                    let value;
                    const variable = /^(get|set|add|inc|dec|del)(global)?var$/.exec(name);
                    if (variable) {
                        const [, op, g] = variable;
                        value = rt().variables[g ? 'global' : 'local'][op](...args);
                        if (['set', 'add', 'del'].includes(op)) value = '';
                    } else if (name === 'random' || name === 'pick') {
                        const options = args.length === 1 ? args[0].split(',').map((x) => x.trim()) : args;
                        let hash = 0;
                        for (const c of String(rt().chatId) + offset + body)
                            hash = (Math.imul(hash, 31) + c.charCodeAt(0)) >>> 0;
                        value =
                            options[
                                name === 'random'
                                    ? Math.floor(Math.random() * options.length)
                                    : hash % options.length
                            ];
                    } else if (name.startsWith('roll:') || name === 'roll')
                        value = roll(args[0] || name.slice(5).trim());
                    else if (values.has(name)) {
                        value = values.get(name);
                        if (typeof value === 'function') value = value(...args);
                    } else if (def) {
                        value =
                            typeof def.handler !== 'function'
                                ? def.handler
                                : def.legacy
                                  ? def.handler(...args)
                                  : def.handler({
                                        args,
                                        list: args,
                                        unnamedArgs: args,
                                        namedArgs: {},
                                        env,
                                        raw: body,
                                        rawOriginal: raw,
                                        name,
                                        resolve: (x) => this.parse(x, env),
                                    });
                    } else return raw;
                    return post(String(value ?? ''));
                } catch (e) {
                    console.error(e);
                    return raw;
                }
            });
            if (next === result) break;
            result = next;
        }
        return result;
    }
}
export function substituteParams(
    content,
    name1,
    name2,
    original,
    group,
    replaceCharacterCard = true,
    additionalMacro = {},
    postProcessFn,
) {
    if (name1 && typeof name1 === 'object') {
        const o = name1;
        return substituteParams(
            content,
            o.name1,
            o.name2,
            o.original,
            o.group,
            o.replaceCharacterCard,
            o.dynamicMacros,
            o.postProcessFn,
        );
    }
    const env = Object.fromEntries(
        Object.entries({ user: name1, char: name2, original, group }).filter(([, v]) => v != null),
    );
    if (!replaceCharacterCard)
        Object.assign(env, {
            description: '{{description}}',
            personality: '{{personality}}',
            scenario: '{{scenario}}',
        });
    return MacrosParser.parse(content, { ...env, ...additionalMacro }, postProcessFn);
}
export const substituteParamsExtended = (content, additionalMacro = {}, postProcessFn) =>
    MacrosParser.parse(content, additionalMacro, postProcessFn);
