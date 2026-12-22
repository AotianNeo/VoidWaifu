import { holdReady, flushReady, DOMPurify } from './jquery_lite.js';
import { eventSource, event_types as E } from './events.js';
const path = (s) =>
    String(s)
        .split('/')
        .map((part) => {
            if (!part || part === '.' || part === '..' || part.includes('\\'))
                throw Error('Invalid extension path');
            return encodeURIComponent(part);
        })
        .join('/');
function parseLoadingOrder(manifest) {
    const raw = manifest?.loading_order;
    if (raw === undefined || raw === null || raw === '') return 100;
    const n = Number(raw);
    return Number.isFinite(n) ? n : 100;
}
const base = '/scripts/extensions/';
const escape = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => '&#' + c.charCodeAt(0) + ';');
function template(src, data, sanitize, localize) {
    const get = (k) =>
        k.split('.').reduce((v, p) => (v != null && Object.hasOwn(v, p) ? v[p] : undefined), data);
    const html = src
        .replace(
            /{{#if\s+([\w.-]+)}}([\s\S]*?){{\/if}}/g,
            (_, k, inner) => inner.split('{{else}}')[get(k) ? 0 : 1] ?? '',
        )
        .replace(/{{\s*([\w.-]+)\s*}}/g, (_, k) => escape(get(k)));
    const clean = sanitize ? DOMPurify.sanitize(html) : html;
    if (!localize) return clean;
    const t = document.createElement('template');
    t.innerHTML = clean;
    for (const node of t.content.querySelectorAll('[data-i18n]')) {
        const key = node.dataset.i18n,
            translation = globalThis.__VW_ST_RUNTIME__?.translate(key);
        if (translation && translation !== key) node.textContent = translation;
    }
    return t.innerHTML;
}
export class ExtensionLoader {
    initialLifecycleEmitted = false;
    manifests = Object.create(null);
    extensionNames = [];
    extensionTypes = Object.create(null);
    activeExtensions = new Set();
    extensionLoadErrors = new Map();
    loadedModules = new Map();
    templates = new Map();
    async discoverExtensions() {
        const res = await fetch('/api/extensions/discover', { headers: { 'X-VoidWaifu-Client': '1' } });
        if (!res.ok) throw Error('Extension discovery: ' + res.status);
        const data = await res.json(),
            items = data.extensions ?? data.extensionNames ?? data;
        const rows = Array.isArray(items)
            ? items
            : Object.entries(items).map(([name, manifest]) => ({ name, manifest }));
        this.extensionNames.length = 0;
        for (const item of rows) {
            const name = typeof item === 'string' ? item : (item.name ?? item.id);
            if (!name || this.extensionNames.includes(name)) continue;
            try {
                let m =
                    item.manifest ??
                    data.manifests?.[name] ??
                    (item.js || item.css || item.display_name || item.generate_interceptor ? item : null);
                if (!m) {
                    const r = await fetch(base + path(name) + '/manifest.json');
                    if (!r.ok) throw Error('Missing manifest: ' + name);
                    m = await r.json();
                }
                this.manifests[name] = m;
                this.extensionTypes[name] = item.type ?? data.extensionTypes?.[name] ?? 'local';
                this.extensionNames.push(name);
            } catch (e) {
                this.extensionLoadErrors.set(name, String(e));
            }
        }
        return this.extensionNames;
    }
    enabled() {
        const disabled =
            this.runtime?.extensionSettings?.disabledExtensions ??
            this.runtime?.store?.settings?.extension_settings?.disabledExtensions ??
            [];
        const order = (n) => parseLoadingOrder(this.manifests[n]);
        const label = (n) => this.manifests[n].display_name || n;
        return this.extensionNames
            .filter((n) => !disabled.includes(n))
            .sort((a, b) => order(a) - order(b) || label(a).localeCompare(label(b)));
    }
    async loadAllExtensions(runtime) {
        this.runtime = runtime;
        try {
            await this.discoverExtensions();
            holdReady();
            for (const name of this.enabled()) {
                const m = this.manifests[name];
                try {
                    const url = base + path(name) + '/';
                    if (
                        m.css &&
                        ![...document.querySelectorAll('link[data-vw-st-ext]')].some(
                            (l) => l.dataset.vwStExt === name,
                        )
                    ) {
                        const link = document.createElement('link');
                        link.rel = 'stylesheet';
                        link.dataset.vwStExt = name;
                        link.href = url + path(m.css);
                        document.head.append(link);
                    }
                    const locale = runtime.getCurrentLocale?.();
                    const translation = m.i18n?.[locale] ?? m.i18n?.[locale?.split('-')[0]];
                    if (translation) {
                        const response = await fetch(url + path(translation));
                        if (response.ok) runtime.addLocaleData(locale, await response.json());
                    }
                    if (m.js && !this.loadedModules.has(name)) {
                        const src = url + path(m.js) + '?v=' + encodeURIComponent(m.version || Date.now());
                        this.loadedModules.set(name, await import(/* @vite-ignore */ src));
                    }
                    this.activeExtensions.add(name);
                    this.extensionLoadErrors.delete(name);
                } catch (e) {
                    this.extensionLoadErrors.set(name, String(e));
                    console.error(name, e);
                }
            }
        } catch (e) {
            this.extensionLoadErrors.set('discovery', String(e));
            console.error(e);
        } finally {
            await flushReady();
        }
        // Sticky APP_INITIALIZED and APP_READY listeners initialize late imports individually.
        if (!this.initialLifecycleEmitted) {
            this.initialLifecycleEmitted = true;
            for (const key of [E.EXTENSIONS_FIRST_LOAD, E.APP_INITIALIZED, E.APP_READY])
                await eventSource.emit(key);
        }
        return this;
    }
    async runGenerateInterceptors(chat, contextSize, type) {
        const result = { aborted: false, abortQuiet: false };
        const abort = (quiet = false) => {
            result.aborted = true;
            result.abortQuiet = !!quiet;
        };
        for (const n of this.enabled()) {
            const key = this.manifests[n].generate_interceptor;
            if (!key || !this.activeExtensions.has(n)) continue;
            try {
                await globalThis[key]?.(chat, contextSize, abort, type);
            } catch (e) {
                console.error(n, e);
            }
            if (result.aborted) break;
        }
        return result;
    }
    getExtensionManifest(name) {
        return this.manifests[name] ?? this.manifests['third-party/' + name];
    }
    urls(name, id) {
        const suffix = path(name) + '/' + path(id) + '.html';
        return [base + suffix, ...(name.startsWith('third-party/') ? [] : [base + 'third-party/' + suffix])];
    }
    async renderExtensionTemplateAsync(name, id, ...args) {
        for (const url of this.urls(name, id)) {
            if (!this.templates.has(url)) {
                const res = await fetch(url);
                if (!res.ok) continue;
                this.templates.set(url, await res.text());
            }
            return this.renderExtensionTemplate(name, id, ...args);
        }
        throw Error('Missing extension template ' + name + '/' + id);
    }
    renderExtensionTemplate(name, id, data = {}, sanitize = true, localize = true) {
        const urls = this.urls(name, id);
        for (const url of urls)
            if (this.templates.has(url)) return template(this.templates.get(url), data, sanitize, localize);
        // Only legacy synchronous consumers require a blocking first fetch.
        for (const url of urls) {
            const req = new XMLHttpRequest();
            req.open('GET', url, false);
            req.send();
            if (req.status === 200) {
                this.templates.set(url, req.responseText);
                return template(req.responseText, data, sanitize, localize);
            }
        }
        throw Error('Missing extension template ' + name + '/' + id);
    }
}
export const extensionLoader = new ExtensionLoader();
