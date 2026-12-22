import { substituteParamsExtended } from './macros.js';
const rt = () => globalThis.__VW_ST_RUNTIME__;
export const ARGUMENT_TYPE = {
    STRING: 'string',
    NUMBER: 'number',
    BOOLEAN: 'bool',
    RANGE: 'range',
    LIST: 'list',
    DICTIONARY: 'dictionary',
    CLOSURE: 'closure',
    SUBCOMMAND: 'subcommand',
    VARIABLE_NAME: 'varname',
};
export const enumTypes = Object.fromEntries(
    'enum command namedArgument variable qr macro number name'.split(' ').map((x) => [x, x]),
);
export class SlashCommandEnumValue {
    constructor(
        value,
        description = null,
        type = 'enum',
        typeIcon = '◊',
        matchProvider = null,
        valueProvider = null,
        makeSelectable = false,
    ) {
        Object.assign(this, {
            value,
            description,
            type,
            typeIcon,
            matchProvider,
            valueProvider,
            makeSelectable,
        });
    }
}
const enums = (values) =>
    values.map((v) => (v instanceof SlashCommandEnumValue ? v : new SlashCommandEnumValue(String(v))));
export class SlashCommandArgument {
    static fromProps(props) {
        const obj = Object.assign(new this(), props);
        obj.typeList = [obj.typeList].flat();
        obj.enumList = enums([obj.enumList ?? []].flat());
        return obj;
    }
    constructor(
        description,
        typeList = ['string'],
        isRequired = false,
        acceptsMultiple = false,
        defaultValue = null,
        enumList = [],
        enumProvider = null,
        forceEnum = false,
    ) {
        Object.assign(this, {
            description,
            typeList: [typeList].flat(),
            isRequired,
            acceptsMultiple,
            defaultValue,
            enumList: enums(enumList || []),
            enumProvider,
            forceEnum,
        });
    }
}
export class SlashCommandNamedArgument extends SlashCommandArgument {
    constructor(name, description, types, required, multiple, value, list, aliases = [], provider, force) {
        super(description, types, required, multiple, value, list, provider, force);
        Object.assign(this, { name, aliases });
    }
}
export class SlashCommand {
    aliases = [];
    namedArgumentList = [];
    unnamedArgumentList = [];
    static fromProps(props) {
        return Object.assign(new this(), props);
    }
    constructor(name, callback, aliases = [], helpString = '') {
        Object.assign(this, { name, callback, aliases, helpString });
    }
}
export class SlashCommandScope {
    variables = Object.create(null);
    macros = Object.create(null);
    constructor(parent) {
        this.parent = parent;
        this.pipe = parent?.pipe ?? '';
    }
    getCopy() {
        return Object.assign(new SlashCommandScope(this.parent), {
            pipe: this.pipe,
            variables: { ...this.variables },
            macros: { ...this.macros },
        });
    }
    setMacro(key, value, overwrite = true) {
        if (overwrite || !Object.hasOwn(this.macros, key)) this.macros[key] = value;
    }
    existsVariableInScope(k) {
        return Object.hasOwn(this.variables, k);
    }
    existsVariable(k) {
        return this.existsVariableInScope(k) || !!this.parent?.existsVariable(k);
    }
    letVariable(k, v) {
        if (this.existsVariableInScope(k)) throw Error('Already defined: ' + k);
        this.variables[k] = v;
    }
    setVariable(k, v, index = null) {
        if (!this.existsVariableInScope(k) && this.parent?.existsVariable(k))
            return this.parent.setVariable(k, v, index);
        if (index == null) return (this.variables[k] = v);
        const obj = JSON.parse(this.variables[k] || '{}');
        obj[index] = v;
        return (this.variables[k] = JSON.stringify(obj));
    }
    getVariable(k, index = null) {
        if (!this.existsVariableInScope(k)) return this.parent?.getVariable(k, index);
        const v = this.variables[k];
        return index == null ? v : JSON.parse(v)[index];
    }
}
export class SlashCommandAbortSignal {
    aborted = false;
    paused = false;
    isQuiet = false;
    reason = null;
}
export class SlashCommandAbortController extends EventTarget {
    signal = new SlashCommandAbortSignal();
    abort(reason = 'Aborted', isQuiet = false) {
        Object.assign(this.signal, { reason, isQuiet, aborted: true });
        this.dispatchEvent(new Event('abort'));
    }
    pause() {
        this.signal.paused = true;
        this.dispatchEvent(new Event('pause'));
    }
    continue() {
        this.signal.paused = false;
        this.dispatchEvent(new Event('continue'));
    }
}
export class SlashCommandClosure {
    constructor(text = '', scope = new SlashCommandScope()) {
        Object.assign(this, { text, scope });
    }
    execute(options = {}) {
        return executeSlashCommandsWithOptions(this.text, { scope: this.scope, ...options });
    }
    getCopy() {
        return new SlashCommandClosure(this.text, this.scope.getCopy());
    }
}
export const enumIcons = {
    character: '👤',
    message: '💬',
    variable: '$',
    world: '🌐',
    dictionary: '{}',
    number: '#',
};
export const commonEnumMatchProviders = {
    folderEnum: (input, check) => check.toLowerCase().startsWith(input.toLowerCase()),
};
export const commonEnumProviders = {
    boolean: (mode) => () => enums(mode === 'onOff' ? ['on', 'off'] : ['true', 'false']),
    characters: () => () => enums(rt().characters.map((c) => c.name)),
    variables: () => () =>
        enums(Object.keys({ ...rt().chatMetadata.variables, ...rt().extensionSettings.variables?.global })),
    messages: () => () => enums(rt().chat.map((_, i) => i)),
    worlds: () => enums(rt().world_names),
    messageRoles: () => enums(['user', 'assistant', 'system']),
    messageNames: () => enums([...new Set(rt().chat.map((m) => m.name))]),
};
export const SlashCommandCommonEnumsProvider = commonEnumProviders;
export const slashCommandReturnHelper = {
    enumList: () => enums(['pipe', 'object', 'chat-text', 'popup-text', 'toast-text', 'console', 'none']),
    async doReturn(type, value, { objectToStringFunc = JSON.stringify } = {}) {
        const text = typeof value === 'object' ? objectToStringFunc(value) : String(value ?? '');
        if (!type || type === 'pipe') return text;
        if (type === 'object') return JSON.stringify(value);
        if (type.startsWith('popup')) await rt().callGenericPopup(text);
        if (type.startsWith('toast')) rt().showToast(text);
        if (type.startsWith('chat')) await rt().sendSystemMessage('generic', text);
        if (type === 'console') console.log(value);
        return '';
    },
};
export const SlashCommandReturnHelper = slashCommandReturnHelper;
export class SlashCommandParser {
    static commands = Object.create(null);
    static addCommand(...args) {
        return registerSlashCommand(...args);
    }
    static addCommandObject(cmd) {
        for (const name of [cmd.name, ...(cmd.aliases ?? [])])
            this.commands[name.replace(/^\//, '').toLowerCase()] = cmd;
        return cmd;
    }
    parse(text) {
        return new SlashCommandClosure(text);
    }
}
export function registerSlashCommand(
    name,
    callback,
    aliases,
    helpString,
    interruptsGeneration = true,
    purgeFromMessage = true,
) {
    return SlashCommandParser.addCommandObject(
        SlashCommand.fromProps({
            name,
            callback,
            aliases,
            helpString,
            interruptsGeneration,
            purgeFromMessage,
        }),
    );
}
// Keep delimiters inside quoted arguments and nested closures literal.
function split(text, words = false) {
    const out = [];
    let token = '',
        quote = '',
        depth = 0;
    for (let i = 0; i < text.length; i++) {
        const ch = text[i],
            pair = text.slice(i, i + 2);
        if (ch === '\\' && i + 1 < text.length) {
            token += ch + text[++i];
            continue;
        }
        if (quote) {
            if (ch === quote) quote = '';
        } else if (ch === '"' || (ch === "'" && (!token || /[=\s]$/.test(token)))) quote = ch;
        else if (pair === '{{') {
            depth++;
            token += pair;
            i++;
            continue;
        } else if (pair === '}}' && depth) {
            depth--;
            token += pair;
            i++;
            continue;
        } else if (pair === '{:') {
            depth++;
            token += pair;
            i++;
            continue;
        } else if (pair === ':}' && depth) {
            depth--;
            token += pair;
            i++;
            continue;
        } else if (!depth && (words ? /\s/.test(ch) : ch === '|')) {
            if (token) out.push(token);
            token = '';
            continue;
        }
        token += ch;
    }
    if (quote || depth) throw Error('Unclosed quote or closure');
    if (token) out.push(token);
    return out;
}
export async function executeSlashCommandsWithOptions(text, options = {}) {
    const scope = options.scope ?? new SlashCommandScope(),
        controller = options.abortController ?? new SlashCommandAbortController();
    const signal = options.signal ?? controller.signal;
    const result = {
        pipe: options.pipe ?? scope.pipe ?? '',
        isAborted: false,
        isError: false,
        errorMessage: '',
    };
    try {
        for (const stage of split(text.trim())) {
            while (signal.paused && !signal.aborted) await new Promise((r) => setTimeout(r, 20));
            if (signal.aborted) break;
            const tokens = split(stage, true);
            if (!tokens.length) continue;
            const name = tokens.shift().replace(/^\//, '').toLowerCase();
            const cmd = SlashCommandParser.commands[name];
            if (!cmd) throw Error('Unknown slash command: /' + name);
            scope.pipe = result.pipe;
            const resolve = (value) => {
                if (/^\{:[\s\S]*:\}$/.test(value))
                    return new SlashCommandClosure(value.slice(2, -2), new SlashCommandScope(scope));
                const str = value.replace(/^(["'])([\s\S]*)\1$/, '$2').replace(/\\([|"'\\ ])/g, '$1');
                return substituteParamsExtended(str, {
                    ...scope.macros,
                    pipe: scope.pipe,
                    var: (k) => scope.getVariable(k),
                });
            };
            const named = Object.assign(Object.create(null), {
                _scope: scope,
                _abortController: controller,
                _parserFlags: options.parserFlags ?? {},
            });
            const specs = cmd.namedArgumentList ?? [];
            while (tokens.length) {
                const match = /^([\w.-]+)=([\s\S]*)$/.exec(tokens[0]);
                if (!match) break;
                tokens.shift();
                const spec = specs.find((s) => s.name === match[1] || s.aliases?.includes(match[1])),
                    key = spec?.name ?? match[1],
                    v = resolve(match[2]);
                if (spec?.acceptsMultiple) (named[key] ??= []).push(v);
                else named[key] = v;
            }
            for (const s of specs) {
                if (named[s.name] == null && s.defaultValue != null) named[s.name] = s.defaultValue;
                if (named[s.name] == null && s.isRequired) throw Error('Missing argument: ' + s.name);
            }
            const parts = tokens.map(resolve);
            if (
                !parts.length &&
                cmd.unnamedArgumentList?.[0]?.isRequired &&
                !scope.pipe &&
                cmd.unnamedArgumentList[0].defaultValue == null
            )
                throw Error('Missing unnamed argument for /' + name);
            const input = cmd.splitUnnamedArgument
                ? parts
                : parts.length === 1
                  ? parts[0]
                  : parts.length
                    ? parts.join(' ')
                    : scope.pipe || cmd.unnamedArgumentList?.[0]?.defaultValue || '';
            const value = await cmd.callback(named, input);
            result.pipe = scope.pipe =
                value == null ? '' : typeof value === 'object' ? JSON.stringify(value) : String(value);
        }
    } catch (e) {
        if (!signal.aborted) {
            result.isError = true;
            result.errorMessage = e.message || String(e);
        }
    }
    result.isAborted = signal.aborted;
    return result;
}
export const executeSlashCommands = executeSlashCommandsWithOptions;
const builtin = (name, callback) => registerSlashCommand(name, callback, []);
builtin('echo', (a, v) => {
    if (a.quiet !== 'true') rt().showToast(v, a.severity);
    return v;
});
builtin('send', (_, v) => rt().sendMessage(v));
builtin('sendas', async (a, v) => {
    await rt().addOneMessage({
        name: a.name || rt().name2,
        is_user: false,
        is_system: false,
        mes: v,
        extra: {},
    });
    await rt().saveChat();
    return v;
});
builtin('sys', (_, v) => rt().sendSystemMessage('generic', v));
builtin('inject', (a, v) =>
    rt().setExtensionPrompt(
        a.id || 'default',
        v,
        Number(a.position || 0),
        Number(a.depth || 0),
        a.scan === 'true',
        Number(a.role || 0),
    ),
);
builtin('flushinject', (a) => {
    for (const key of Object.keys(rt().extensionPrompts))
        if (!a.id || a.id === key) rt().setExtensionPrompt(key, '');
});
for (const g of ['', 'global'])
    for (const op of ['get', 'set', 'add', 'inc', 'dec', 'del'])
        builtin(op + g + 'var', (a, v) => {
            const parts = String(v).split(' '),
                key = a.key ?? a.name ?? parts.shift();
            return rt().variables[g ? 'global' : 'local'][op](key, a.key || a.name ? v : parts.join(' '));
        });
builtin('listvar', () =>
    JSON.stringify({
        local: rt().chatMetadata.variables || {},
        global: rt().extensionSettings.variables?.global || {},
    }),
);
builtin('gen', (a, v) =>
    rt().generateQuietPrompt({ quietPrompt: v, responseLength: Number(a.length) || undefined }),
);
builtin('stop', () => rt().stopGeneration());
builtin('help', () =>
    Object.keys(SlashCommandParser.commands)
        .sort()
        .map((n) => '/' + n)
        .join('\n'),
);
