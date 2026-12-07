const fs = require('node:fs');
const vm = require('node:vm');

// Minimal DOM for checking fragment ownership and replacement counts. The
// renderer only queries ID slots and binds range links in these tests.
class Element {
  constructor() { this.writes = 0; this.slots = new Map(); this.children = []; this.scrollTop = this.scrollHeight = this.clientHeight = 0; this.source = ''; this.dataset = {}; }
  set innerHTML(value) {
    this.writes++;
    this.source = value;
    this.slots.clear(); this.children = [];
    for (const match of value.matchAll(/\bid="([^"]+)"/g)) this.slots.set(match[1], new Element());
  }
  insertAdjacentHTML(position, html) { if (position !== 'beforeend') throw Error(position); this.innerHTML += html; }
  get innerHTML() { return this.source + this.children.map(child => child.innerHTML).join(''); }
  querySelector(selector) {
    if (this.slots.has(selector.slice(1))) return this.slots.get(selector.slice(1));
    for (const child of [...this.slots.values(), ...this.children]) {
      const found = child.querySelector(selector);
      if (found) return found;
    }
    return null;
  }
  get firstElementChild() { return this.children[0] || null; }
  get nextElementSibling() { const items = this.parent.children; return items[items.indexOf(this)+1] || null; }
  insertBefore(el, ref) {
    if (el.parent) el.remove();
    this.children.splice(ref ? this.children.indexOf(ref) : this.children.length, 0, el);
    el.parent = this;
  }
  remove() { this.parent.children.splice(this.parent.children.indexOf(this), 1); this.parent = null; }
  getBoundingClientRect() { return {top:0, bottom:0}; }
  querySelectorAll() { return []; }
  setAttribute(name,value) { (this.attributes ??= {})[name] = String(value); }
  removeAttribute(name) { if (this.attributes) delete this.attributes[name]; }
}
function dashboard(fetch, hash = '#/overview', locale = 'zh-CN', search = '') {
  const app = new Element();
  let now = 100000;
  class Clock extends Date { static now() { return now; } }
  const context = vm.createContext({
    URL, Date: Clock, setInterval: () => 0, clearInterval: () => {},
    document: {cookie: 'nekodispatch_locale=' + locale, createElement: () => new Element(), querySelector: () => app, querySelectorAll: () => [], addEventListener: () => {}},
    window: {addEventListener: () => {}}, location: new URL('http://localhost/' + search + hash),
    fetch: async (path, options) => ({ok: true, status: 200, json: async () => fetch(path, options)}),
  });
  for (const file of ['locale-en.js','i18n.js','app.js','overview.js','results.js']) vm.runInContext(fs.readFileSync(__dirname + '/static/' + file, 'utf8'), context);
  return {app, context, run: (code) => vm.runInContext(code, context), advance: (ms) => { now += ms; }};
}
module.exports = {dashboard};
