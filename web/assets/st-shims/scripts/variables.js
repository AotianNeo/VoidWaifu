const rt = globalThis.__VW_ST_RUNTIME__;
export const { variables } = rt;
export const getGlobalVariable = rt.variables.global.get;
export const setGlobalVariable = rt.variables.global.set;
export const addGlobalVariable = rt.variables.global.add;
export const incrementGlobalVariable = rt.variables.global.inc;
export const decrementGlobalVariable = rt.variables.global.dec;
export const existsGlobalVariable = rt.variables.global.has;
export const deleteGlobalVariable = rt.variables.global.del;
export const getLocalVariable = rt.variables.local.get;
export const setLocalVariable = rt.variables.local.set;
export const addLocalVariable = rt.variables.local.add;
export const incrementLocalVariable = rt.variables.local.inc;
export const decrementLocalVariable = rt.variables.local.dec;
export const existsLocalVariable = rt.variables.local.has;
export const deleteLocalVariable = rt.variables.local.del;
export function resolveVariable(k, scope) {
    return (
        scope?.getVariable(k) ??
        (variables.local.has(k)
            ? variables.local.get(k)
            : variables.global.has(k)
              ? variables.global.get(k)
              : k)
    );
}
