const rt = globalThis.__VW_ST_RUNTIME__;
export const { openGroupChat } = rt;
export let selected_group, groups;
rt.onBindingSync(() => {
    ({ selected_group, groups } = rt);
});

export const getGroupMembers = (id = selected_group) =>
    (groups.find((g) => g.id == id)?.members || [])
        .map((a) => rt.characters.find((c) => c.avatar === a))
        .filter(Boolean);
export let is_group_generating;
rt.onBindingSync(() => (is_group_generating = rt.store.roomStreaming));
