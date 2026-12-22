const rt = globalThis.__VW_ST_RUNTIME__;
export const {
    loadWorldInfo,
    saveWorldInfo,
    updateWorldInfoList,
    getWorldInfoNames,
    getWorldInfoPrompt,
    convertCharacterBook,
} = rt;
export let world_names, world_info, selected_world_info;
rt.onBindingSync(() => {
    ({ world_names, world_info, selected_world_info } = rt);
});
export const world_info_logic = {
    AND_ANY: 0,
    NOT_ALL: 1,
    NOT_ANY: 2,
    AND_ALL: 3,
};
export const world_info_insertion_strategy = {
    evenly: 0,
    character_first: 1,
    global_first: 2,
};
export const world_info_position = {
    before: 0,
    after: 1,
    ANTop: 2,
    ANBottom: 3,
    atDepth: 4,
    EMTop: 5,
    EMBottom: 6,
    outlet: 7,
};
export const scan_state = {
    /**
     * The scan will be stopped.
     */
    NONE: 0,
    /**
     * Initial state.
     */
    INITIAL: 1,
    /**
     * The scan is triggered by a recursion step.
     */
    RECURSION: 2,
    /**
     * The scan is triggered by a min activations depth skew.
     */
    MIN_ACTIVATIONS: 3,
};
export const wi_anchor_position = {
    before: 0,
    after: 1,
};
export const METADATA_KEY = 'world_info',
    reloadEditor = rt.updateWorldInfoList,
    deleteWorldInfo = async (name) => {
        await rt.api.deleteWorld(name);
        await updateWorldInfoList();
    };
export const DEFAULT_DEPTH = 4,
    DEFAULT_WEIGHT = 100;
export let world_info_include_names;
rt.onBindingSync(() => {
    world_info_include_names = rt.settings.world_info_settings?.world_info_include_names ?? true;
});
export const getWorldInfoSettings = () => ({
    ...rt.settings.world_info_settings,
    world_info,
    world_info_include_names,
});
export const newWorldInfoEntryTemplate = {
    key: [],
    keysecondary: [],
    comment: '',
    content: '',
    constant: false,
    selective: true,
    selectiveLogic: 0,
    order: 100,
    position: 0,
    disable: false,
    depth: DEFAULT_DEPTH,
    probability: 100,
    useProbability: true,
    group: '',
    groupWeight: DEFAULT_WEIGHT,
    vectorized: false,
    addMemo: false,
    ignoreBudget: false,
    excludeRecursion: false,
    preventRecursion: false,
    matchPersonaDescription: false,
    matchCharacterDescription: false,
    matchCharacterPersonality: false,
    matchCharacterDepthPrompt: false,
    matchScenario: false,
    matchCreatorNotes: false,
    delayUntilRecursion: 0,
    outletName: '',
    groupOverride: false,
    scanDepth: null,
    caseSensitive: null,
    matchWholeWords: null,
    useGroupScoring: null,
    automationId: '',
    role: 0,
    sticky: null,
    cooldown: null,
    delay: null,
    triggers: [],
};
export async function createNewWorldInfo(name) {
    if (!name || world_names.includes(name)) return false;
    await saveWorldInfo(name, { entries: {} });
    return true;
}
export function parseRegexFromString(text) {
    const match = /^\/(.*)\/([a-z]*)$/s.exec(text);
    if (!match) return null;
    try {
        return new RegExp(match[1], match[2]);
    } catch {
        return null;
    }
}
export function setWorldInfoButtonClass() {
    document.querySelector('#world_info_button')?.classList.toggle('world_set', !!selected_world_info.length);
}
