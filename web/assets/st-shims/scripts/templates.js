const rt = globalThis.__VW_ST_RUNTIME__;
export const { renderExtensionTemplate, renderExtensionTemplateAsync } = rt;

export const renderTemplate = (id, ...args) => rt.renderExtensionTemplate(...split(id), ...args);
export const renderTemplateAsync = (id, ...args) => rt.renderExtensionTemplateAsync(...split(id), ...args);
function split(id) {
    const parts = id
        .replace(/^.*?scripts\/extensions\//, '')
        .replace(/\.html$/, '')
        .split('/');
    const key = parts.pop();
    return [parts.join('/') || 'shared', key];
}
