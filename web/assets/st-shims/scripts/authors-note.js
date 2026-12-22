export const NOTE_MODULE_NAME = '2_floating_prompt';
export const metadata_keys = Object.fromEntries(
    ['prompt', 'interval', 'position', 'depth', 'role', 'scan'].map((key) => [key, 'note_' + key]),
);
export function shouldWIAddPrompt() {
    const rt = globalThis.__VW_ST_RUNTIME__;
    return Boolean(rt.chat_metadata.note_scan ?? rt.extension_settings.note?.allowWIScan);
}
