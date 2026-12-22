export class Prompt {
    constructor(values = {}) {
        Object.assign(this, { extension: false, injection_order: 100, injection_trigger: [] }, values);
    }
}
export class PromptCollection {
    collection = [];
    overriddenPrompts = [];
    constructor(...items) {
        this.add(...items);
    }
    checkPromptInstance(...items) {
        if (items.some((item) => !(item instanceof Prompt))) throw new TypeError('Expected a Prompt');
    }
    add(...items) {
        this.checkPromptInstance(...items);
        this.collection.push(...items);
    }
    index(id) {
        return this.collection.findIndex((item) => item?.identifier === id);
    }
    get(id) {
        return this.collection[this.index(id)];
    }
    has(id) {
        return this.index(id) >= 0;
    }
    set(item, position) {
        this.checkPromptInstance(item);
        this.collection[position] = item;
    }
    override(item, position) {
        this.set(item, position);
        this.overriddenPrompts.push(item.identifier);
    }
    remove(id) {
        const i = this.index(id?.identifier ?? id);
        if (i >= 0) return this.collection.splice(i, 1)[0];
    }
    toArray() {
        return this.collection.slice();
    }
}
