const rt = globalThis.__VW_ST_RUNTIME__;
export const { SECRET_KEYS } = rt;

export let secret_state = {};
rt.onBindingSync(() => {
    secret_state = Object.fromEntries(rt.store.secrets.map((s) => [s.key ?? s.name ?? s, true]));
});
export const writeSecret = rt.api.setSecret,
    deleteSecret = rt.api.deleteSecret;
export async function readSecretState() {
    const r = await rt.api.getSecrets();
    rt.store.secrets = r.secrets ?? r;
    rt.syncBindings();
    return secret_state;
}
