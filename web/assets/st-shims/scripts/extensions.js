const rt = globalThis.__VW_ST_RUNTIME__;
export const {
    getContext,
    extensionNames,
    extensionTypes,
    activeExtensions,
    extensionLoadErrors,
    manifests,
    modules,
    openThirdPartyExtensionMenu,
    ModuleWorkerWrapper,
    doExtrasFetch,
    getApiUrl,
    renderExtensionTemplate,
    renderExtensionTemplateAsync,
    getExtensionManifest,
    runGenerationInterceptors,
    runGenerateInterceptors,
    writeExtensionField,
    writeExtensionFieldBulk,
    UNSET_VALUE,
    saveMetadata,
    saveMetadataDebounced,
    cancelDebouncedMetadataSave,
} = rt;
export let extension_settings;
rt.onBindingSync(() => {
    ({ extension_settings } = rt);
});

export const findExtension = (name) =>
    rt.extensionNames.find((n) => n === name || n === 'third-party/' + name);
export function disableExtension(name) {
    const list = (rt.extensionSettings.disabledExtensions ??= []);
    if (!list.includes(name)) list.push(name);
    rt.saveSettingsDebounced();
}
export function enableExtension(name) {
    rt.extensionSettings.disabledExtensions = (rt.extensionSettings.disabledExtensions || []).filter(
        (n) => n !== name,
    );
    rt.saveSettingsDebounced();
}
