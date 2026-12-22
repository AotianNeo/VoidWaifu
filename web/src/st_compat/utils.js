import { moment } from './vendor.js';
export const uuidv4 = () =>
    crypto.randomUUID?.() ??
    'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (c) =>
        (
            (crypto.getRandomValues(new Uint8Array(1))[0] & (c === 'x' ? 15 : 3)) |
            (c === 'x' ? 0 : 8)
        ).toString(16),
    );
export const humanizedDateTime = (date = Date.now()) =>
    moment(date).format('YYYY-M-D @HH[h] mm[m] ss[s] SSS[ms]');
export const timestampToMoment = (value) =>
    moment(value, ['YYYY-M-D @HH[h] mm[m] ss[s] SSS[ms]', moment.ISO_8601]);
export const isMobile = () => window.matchMedia?.('(max-width: 1000px)').matches ?? window.innerWidth <= 1000;
export const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
export function debounce(fn, ms = 300) {
    let timer, run;
    function schedule(...args) {
        clearTimeout(timer);
        run = () => {
            run = null;
            return fn.apply(this, args);
        };
        timer = setTimeout(run, ms);
    }
    schedule.cancel = () => {
        clearTimeout(timer);
        run = null;
    };
    schedule.flush = () => {
        clearTimeout(timer);
        return run?.();
    };
    return schedule;
}
export const cancelDebounce = (fn) => fn.cancel?.();
export function throttle(fn, ms = 300) {
    let last = -Infinity;
    return function (...args) {
        if (Date.now() - last >= ms) {
            last = Date.now();
            return fn.apply(this, args);
        }
    };
}
export const clamp = (x, min, max) => Math.max(min, Math.min(max, x));
export const isTrueBoolean = (x) => /^(true|yes|on|1)$/i.test(x);
export const isFalseBoolean = (x) => /^(false|no|off|0)$/i.test(x);
export const escapeHtml = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => '&#' + c.charCodeAt(0) + ';');
export const escapeRegex = (s) => String(s).replace(/[.*+?^$()|[\]{}\\]/g, '\\$&');
export const stringFormat = (s, ...values) => s.replace(/\{(\d+)\}/g, (m, i) => values[i] ?? m);
export const getStringHash = (s) =>
    Array.from(String(s)).reduce((n, c) => (Math.imul(n, 31) + c.charCodeAt(0)) >>> 0, 0);
export const removeFromArray = (a, x) => {
    const i = a.indexOf(x);
    if (i >= 0) a.splice(i, 1);
    return i >= 0;
};
export const onlyUnique = (v, i, a) => a.indexOf(v) === i;
export const getBase64Async = (file) =>
    new Promise((resolve, reject) => {
        const reader = new FileReader();
        reader.onload = () => resolve(reader.result);
        reader.onerror = reject;
        reader.readAsDataURL(file);
    });
export const getFileText = (file) => file.text();
export const parseJsonFile = (file) => file.text().then(JSON.parse);
export const copyText = (text) => navigator.clipboard.writeText(text);
export function download(content, name, type) {
    const a = document.createElement('a');
    a.href = URL.createObjectURL(new Blob([content], { type }));
    a.download = name;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}
export async function waitUntilCondition(fn, timeout = 10000, interval = 100) {
    const start = Date.now();
    while (!(await fn())) {
        if (Date.now() - start >= timeout) throw Error('Condition timed out');
        await delay(interval);
    }
}
export class ModuleWorkerWrapper {
    isBusy = false;
    constructor(callback) {
        this.callback = callback;
    }
    async update(...args) {
        if (this.isBusy) return;
        this.isBusy = true;
        try {
            return await this.callback(...args);
        } finally {
            this.isBusy = false;
        }
    }
}
const segments = (k) =>
    Array.isArray(k)
        ? k
        : String(k)
              .replace(/\[(\d+)\]/g, '.$1')
              .split('.');
export const getValueByPath = (obj, k, fallback) => segments(k).reduce((v, key) => v?.[key], obj) ?? fallback;
export function setValueByPath(obj, k, value) {
    const keys = segments(k);
    if (keys.some((x) => ['constructor', 'prototype', '__proto__'].includes(String(x))))
        throw Error('Invalid object path');
    const last = keys.pop();
    const parent = keys.reduce((v, key) => (v[key] ??= {}), obj);
    if (value === undefined) delete parent[last];
    else parent[last] = value;
    return obj;
}
export const lodash = {
    debounce,
    throttle,
    clamp,
    get: getValueByPath,
    set: setValueByPath,
    cloneDeep: (v) => structuredClone(v),
    uniq: (a) => [...new Set(a)],
    isEqual: (a, b) => JSON.stringify(a) === JSON.stringify(b),
    isEmpty: (o) => !Object.keys(o ?? {}).length,
    escape: escapeHtml,
    sample: (a) => a[Math.floor(Math.random() * a.length)],
    range: (a, b) => Array.from({ length: b == null ? a : b - a }, (_, i) => i + (b == null ? 0 : a)),
    pick: (obj, keys) =>
        Object.fromEntries(keys.filter((k) => Object.hasOwn(obj, k)).map((k) => [k, obj[k]])),
};
