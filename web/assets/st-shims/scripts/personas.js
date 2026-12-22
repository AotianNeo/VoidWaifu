const rt = globalThis.__VW_ST_RUNTIME__;
export let user_avatar;
rt.onBindingSync(() => {
    user_avatar = rt.user_avatar;
});
export const getUserAvatar = (avatar = user_avatar) =>
    !rt.settings.user_avatar && avatar === 'default-user.png'
        ? '/assets/logo.svg'
        : 'User Avatars/' + encodeURIComponent(avatar);
export async function getUserAvatars() {
    const response = await fetch('/api/avatars/get', {
        method: 'POST',
        headers: rt.getRequestHeaders(),
        body: '{}',
    });
    const files = response.ok ? await response.json() : [];
    return [...new Set([...files, user_avatar, ...Object.keys(rt.power_user.personas ?? {})])];
}
export function initUserAvatar(avatar) {
    rt.settings.user_avatar = avatar;
    rt.syncBindings();
}
export async function setUserAvatar(avatar) {
    initUserAvatar(avatar);
    const name = rt.power_user.personas?.[avatar];
    if (name) rt.name1 = name;
    await rt.api.patchSettings({ user_avatar: avatar, name1: rt.name1 });
}
