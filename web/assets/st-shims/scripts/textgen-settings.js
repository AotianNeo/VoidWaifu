const rt = globalThis.__VW_ST_RUNTIME__;
export const { textgen_types, getTextGenServer, TextCompletionService } = rt;
export let textgenerationwebui_settings;
rt.onBindingSync(() => {
    ({ textgenerationwebui_settings } = rt);
});
