import hljs from 'highlight.js/lib/core';
import javascript from 'highlight.js/lib/languages/javascript';
import json from 'highlight.js/lib/languages/json';
import xml from 'highlight.js/lib/languages/xml';
import css from 'highlight.js/lib/languages/css';
import markdown from 'highlight.js/lib/languages/markdown';
import lodash from 'lodash';
// Local jQuery Slim build with script evaluation removed. No script or JSONP transport.
import { createQuery, DOMPurify, moment, Fuse, Popper } from './vendor.js';
export { DOMPurify, moment, Fuse, Popper };
export const $ = typeof window !== 'undefined' && window.document ? createQuery(window, true) : null;
export { $ as jQuery };
for (const [language, grammar] of Object.entries({javascript, json, xml, css, markdown})) {
    hljs.registerLanguage(language, grammar);
}
const ready = [];
let holding = false;
export function holdReady() {
    holding = true;
}
async function invoke(fn) {
    try {
        await fn.call(document, $);
    } catch (e) {
        console.error('Extension initialization failed', e);
    }
}
export async function flushReady() {
    if (document.readyState === 'loading')
        await new Promise((resolve) =>
            document.addEventListener('DOMContentLoaded', resolve, { once: true }),
        );
    holding = false;
    await Promise.all(ready.splice(0).map(invoke));
}
if ($) {
    $.fn.ready = function (fn) {
        if (holding || document.readyState === 'loading') ready.push(fn);
        else queueMicrotask(() => invoke(fn));
        return this;
    };
    document.addEventListener(
        'DOMContentLoaded',
        () => {
            if (!holding) flushReady();
        },
        { once: true },
    );
    $.parseHTML = (html, context, keep = false) => {
        if (typeof html !== 'string') return [];
        if (typeof context === 'boolean') keep = context;
        const t = (context?.createElement ? context : document).createElement('template');
        t.innerHTML = html;
        if (!keep || context?.nodeType) t.content.querySelectorAll('script').forEach((n) => n.remove());
        return [...t.content.childNodes];
    };
    $.htmlPrefilter = (html) => (/<script\b/i.test(html) ? DOMPurify.sanitize(html) : html);
    $.fn.input = function (...args) {
        return args.length ? this.on('input', ...args) : this.trigger('input');
    };
    for (const [name, mode] of Object.entries({
        fadeIn: 'show',
        fadeOut: 'hide',
        slideDown: 'show',
        slideUp: 'hide',
        slideToggle: 'toggle',
    })) {
        $.fn[name] = function (...args) {
            const callback = args.find((a) => typeof a === 'function');
            return this.each(function () {
                const show = mode === 'show' || (mode === 'toggle' && $(this).css('display') === 'none');
                if (show) $(this).show();
                const finish = () => {
                    if (!show) $(this).hide();
                    callback?.call(this);
                };
                const frames = name.startsWith('fade')
                    ? [{ opacity: 0 }, { opacity: 1 }]
                    : [{ height: '0px' }, { height: this.scrollHeight + 'px' }];
                if (this.animate)
                    this.animate(
                        show ? frames : frames.reverse(),
                        typeof args[0] === 'number' ? args[0] : 200,
                    ).onfinish = finish;
                else finish();
            });
        };
    }
    $.ajax = function (url, options) {
        const o = typeof url === 'string' ? { ...options, url } : url;
        const target = new URL(o.url || location.href, location.href);
        const method = (o.method || o.type || 'GET').toUpperCase();
        const headers = new Headers(o.headers);
        if (target.origin === location.origin) headers.set('X-VoidWaifu-Client', '1');
        let body = o.data;
        if (body && typeof body === 'object' && o.processData !== false && !(body instanceof FormData))
            body = $.param(body);
        if (/^(GET|HEAD)$/.test(method)) {
            if (body) target.search += (target.search ? '&' : '?') + body;
            body = undefined;
        } else if (o.contentType !== false && !(body instanceof FormData))
            headers.set(
                'Content-Type',
                o.contentType ||
                    headers.get('Content-Type') ||
                    'application/x-www-form-urlencoded; charset=UTF-8',
            );
        const control = new AbortController(),
            d = $.Deferred();
        const xhr = d.promise({
            status: 0,
            abort() {
                control.abort();
                return this;
            },
            setRequestHeader: (k, v) => headers.set(k, v),
        });
        const ctx = o.context || o;
        d.done(o.success).fail(o.error);
        if (o.beforeSend?.call(ctx, xhr, o) === false) control.abort();
        const timer = o.timeout && setTimeout(() => control.abort(), o.timeout);
        (async () => {
            let status = 'error';
            try {
                const res = await fetch(target, {
                    body,
                    method,
                    headers,
                    signal: control.signal,
                    credentials: o.xhrFields?.withCredentials ? 'include' : 'same-origin',
                });
                xhr.status = res.status;
                xhr.getResponseHeader = (k) => res.headers.get(k);
                xhr.responseText = await res.text();
                if (!res.ok) throw Error(res.statusText);
                let value = xhr.responseText;
                if (
                    value &&
                    (o.dataType === 'json' || (!o.dataType && /json/i.test(res.headers.get('content-type'))))
                ) {
                    status = 'parsererror';
                    value = xhr.responseJSON = JSON.parse(value);
                }
                status = 'success';
                d.resolveWith(ctx, [value, status, xhr]);
            } catch (e) {
                if (control.signal.aborted) status = 'abort';
                d.rejectWith(ctx, [xhr, status, e]);
            } finally {
                clearTimeout(timer);
                o.complete?.call(ctx, xhr, status);
            }
        })().catch(console.error);
        return xhr;
    };
    for (const name of ['get', 'post', 'getJSON'])
        $[name] = (url, data, success, dataType) => {
            if (typeof data === 'function') {
                dataType = success;
                success = data;
                data = undefined;
            }
            return $.ajax({
                url,
                data,
                success,
                dataType: name === 'getJSON' ? 'json' : dataType,
                method: name === 'post' ? 'POST' : 'GET',
            });
        };
}
export function installGlobals(runtime) {
    const toasts = new Set();
    function clear(node) {
        for (const t of toasts)
            if (!node || node === t || node[0] === t) {
                t.remove();
                toasts.delete(t);
            }
    }
    const toastr = { options: {}, clear, remove: clear };
    for (const type of ['success', 'info', 'warning', 'error'])
        toastr[type] = (msg, title, opts) => {
            runtime.showToast(
                [title, msg].filter(Boolean).join(' — '),
                type,
                opts?.timeOut ?? toastr.options.timeOut,
            );
            const t = document.querySelector('#vw-toast-root > :last-child');
            if (t) {
                toasts.add(t);
                setTimeout(() => toasts.delete(t), opts?.timeOut || toastr.options.timeOut || 3500);
            }
            return $(t);
        };
    const libs = {
        DOMPurify,
        jQuery: $,
        $,
        moment,
        Fuse,
        Popper,
        toastr,
        hljs,
        lodash,
        _: lodash,
    };
    runtime.libs = libs;
    Object.assign(window, libs, { SillyTavern: { getContext: runtime.getContext, libs } });
}
