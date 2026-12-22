import { openModal, el } from '../state.js';
import { $ } from './jquery_lite.js';
export const POPUP_TYPE = { TEXT: 1, CONFIRM: 2, INPUT: 3, DISPLAY: 4, CROP: 5 };
export const POPUP_RESULT = { AFFIRMATIVE: 1, NEGATIVE: 0, CANCELLED: null };
for (let i = 1; i <= 9; i++) POPUP_RESULT['CUSTOM' + i] = 1000 + i;
export class Popup {
    static show = Object.fromEntries(
        ['text', 'input', 'confirm', 'display'].map((k) => [
            k,
            (title, content, ...args) =>
                callGenericPopup(content, POPUP_TYPE[k.toUpperCase()], k === 'input' ? args.shift() : '', {
                    title,
                    ...args[0],
                }),
        ]),
    );
    constructor(content, type = 1, inputValue = '', options = {}) {
        Object.assign(this, { content, type, inputValue, options, result: null });
    }
    show() {
        if (this.promise) return this.promise;
        this.promise = new Promise((resolve) => (this.resolve = resolve));
        const o = this.options,
            body = (this.dlg = el('div'));
        if (o.allowVerticalScrolling) body.style.overflowY = 'auto';
        body.append(
            ...(typeof this.content === 'string' ? $.parseHTML(this.content) : $(this.content).get()),
        );
        if (this.type === 3) {
            this.mainInput = this.input = el(o.rows > 1 ? 'textarea' : 'input', {
                className: 'vw-input',
                placeholder: o.placeholder || '',
                rows: o.rows || 1,
            });
            this.input.value = this.inputValue ?? '';
            body.append(this.input);
            this.input.onkeydown = (e) => {
                if (e.key === 'Enter' && !e.shiftKey && (o.rows ?? 1) <= 1) this.complete(1);
            };
        }
        const footer = [];
        const button = (label, result, action, classes = '') => {
            const b = el('button', { type: 'button', className: 'vw-btn ' + classes, textContent: label });
            b.onclick = async (e) => {
                if ((await action?.(e, this)) !== false && result !== undefined) this.complete(result);
            };
            footer.push(b);
        };
        o.customButtons?.forEach((b, i) =>
            typeof b === 'string'
                ? button(b, i + 2)
                : button(
                      b.text,
                      b.result ?? (b.action ? undefined : i + 2),
                      b.action,
                      b.classes?.join?.(' ') || b.classes,
                  ),
        );
        if (o.cancelButton ?? [2, 3].includes(this.type))
            button(typeof o.cancelButton === 'string' ? o.cancelButton : 'Cancel', 0);
        if (o.okButton ?? this.type !== 4)
            button(typeof o.okButton === 'string' ? o.okButton : 'OK', 1, null, 'vw-btn-primary');
        this.modal = openModal({
            title: o.title || '',
            body,
            footer,
            large: o.large || o.wide || o.wider,
            onClose: () => this.finish(),
        });
        this.input?.focus();
        Promise.resolve()
            .then(() => o.onOpen?.(this))
            .catch(console.error);
        return this.promise;
    }
    completeAffirmative() {
        return this.complete(1);
    }
    completeNegative() {
        return this.complete(0);
    }
    completeCancelled() {
        return this.complete(null);
    }
    async complete(result) {
        this.result = result;
        if ((await this.options.onClosing?.(this)) === false) {
            this.result = null;
            return;
        }
        this.modal.close();
    }
    async finish() {
        this.value =
            this.type === 3
                ? this.result >= 1
                    ? this.input.value
                    : this.result === 0
                      ? false
                      : null
                : this.result;
        try {
            await this.options.onClose?.(this);
        } catch (e) {
            console.error(e);
        } finally {
            this.resolve(this.value);
        }
    }
}
export const callGenericPopup = (...args) => new Popup(...args).show();
export async function callPopup(text, type = 'text', inputValue = '', options = {}) {
    const kind = typeof type === 'number' ? type : POPUP_TYPE[type.toUpperCase()] || 1;
    const result = await callGenericPopup(text, kind, inputValue, options);
    return kind === 2 ? result === 1 : result;
}
