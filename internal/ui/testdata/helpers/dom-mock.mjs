export function makeClassList(initial = '') {
  const set = new Set(String(initial).split(/\s+/).filter(Boolean));
  return {
    add(...names) { names.forEach(n => set.add(n)); },
    remove(...names) { names.forEach(n => set.delete(n)); },
    toggle(name, force) {
      if (force === undefined) {
        if (set.has(name)) set.delete(name);
        else set.add(name);
        return set.has(name);
      }
      if (force) set.add(name);
      else set.delete(name);
      return Boolean(force);
    },
    contains(n) { return set.has(n); }
  };
}

export function makeEl(extra = {}) {
  const listeners = new Map();
  return {
    id: '',
    tagName: 'DIV',
    value: '',
    defaultValue: '',
    checked: false,
    defaultChecked: false,
    disabled: false,
    innerHTML: '',
    innerText: '',
    textContent: '',
    title: '',
    href: '',
    hidden: false,
    style: {},
    dataset: {},
    children: [],
    classList: makeClassList(extra.className || ''),
    addEventListener(type, fn) { listeners.set(type, fn); },
    dispatch(type, evt) { const fn = listeners.get(type); if (fn) return fn(evt); },
    focus() {},
    setAttribute(k, v) { this[k] = String(v); },
    removeAttribute(k) { delete this[k]; },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    contains() { return false; },
    replaceChildren(...items) { this.children = [...items]; },
    append(...items) { this.children.push(...items); },
    insertBefore(item) { this.children.unshift(item); },
    removeChild(item) { this.children = this.children.filter(c => c !== item); },
    ...extra
  };
}
