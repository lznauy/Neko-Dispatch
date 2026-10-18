const fs = require('node:fs');
const vm = require('node:vm');

// Minimal DOM for checking fragment ownership and replacement counts. The
// renderer only queries ID slots and binds range links in these tests.
class Element {
  constructor() { this.writes = 0; this.children = new Map(); this.source = ''; }
  set innerHTML(value) {
    this.writes++;
    this.source = value;
    this.children.clear();
    for (const match of value.matchAll(/\bid="([^"]+)"/g)) this.children.set(match[1], new Element());
  }
  get innerHTML() { return this.source; }
  querySelector(selector) {
    if (this.children.has(selector.slice(1))) return this.children.get(selector.slice(1));
    for (const child of this.children.values()) {
      const found = child.querySelector(selector);
      if (found) return found;
    }
    return null;
  }
  querySelectorAll() { return []; }
}
function dashboard(fetch, hash = '#/overview') {
  const app = new Element();
  let now = 100000;
  class Clock extends Date { static now() { return now; } }
  const context = vm.createContext({
    Date: Clock, setInterval: () => 0, clearInterval: () => {},
    document: {querySelector: () => app, querySelectorAll: () => [], addEventListener: () => {}},
    window: {addEventListener: () => {}}, location: {hash, search: ''},
    fetch: async (path) => ({ok: true, status: 200, json: async () => fetch(path)}),
  });
  vm.runInContext(fs.readFileSync(__dirname + '/static/app.js', 'utf8'), context);
  return {app, context, run: (code) => vm.runInContext(code, context), advance: (ms) => { now += ms; }};
}
module.exports = {dashboard};
