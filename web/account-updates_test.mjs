import assert from 'node:assert/strict';
import { quotaLevels, newlyRedeemed, mergeAccountMutation, patchProviderList } from './account-updates.js';

const before = { id: 'a', usage: { windows: [{ label: 'Session', used_percent: 100 }, { label: 'Weekly', used_percent: 25 }] } };
const reset = { ...before, last_reset: { id: 'boot-1', outcome: 'reset', pending: true } };
assert.deepEqual([...quotaLevels(before)], [['Session', 0], ['Weekly', 75]]);
assert.deepEqual(newlyRedeemed([], [reset]), [], 'initial loading must not replay historical resets');
assert.deepEqual(newlyRedeemed([before], [reset]), [reset]);
assert.deepEqual(newlyRedeemed([reset], [{ ...reset, last_reset: { ...reset.last_reset, pending: false } }]), [], 'polling must not replay the same reset');
assert.deepEqual(newlyRedeemed([before], [{ ...reset, last_reset: { id: 'boot-1', outcome: 'already_redeemed' } }]), [], 'already-redeemed is not a new credit spend');
assert.deepEqual(newlyRedeemed([before], [before]), []);
assert.deepEqual(newlyRedeemed([before], [{ ...reset, id: 'b' }]), [], 'a newly added account must not replay its reset history');
const automatic = { ...reset, last_reset: { ...reset.last_reset, automatic: true } };
assert.deepEqual(newlyRedeemed([before], [automatic]), [automatic]);
assert.deepEqual([...quotaLevels(null)], []);
const fresh = { ...reset, quota_epoch: 'boot-a', quota_revision: 4, usage: { windows: [{ label: 'Session', used_percent: 5 }] } };
const stale = { ...reset, quota_epoch: 'boot-a', quota_revision: 2 };
assert.equal(mergeAccountMutation(fresh, stale), fresh, 'late POST must not undo fresher polled quota');
assert.equal(mergeAccountMutation(stale, fresh), fresh);
const restarted = { ...stale, quota_epoch: 'boot-b', quota_revision: 1 };
assert.equal(mergeAccountMutation(fresh, restarted), restarted, 'server restart must not freeze the old revision');

// Exercise patchProviderList with a minimal DOM stub so inactive dock
// additions, updates, and removals are proven to happen immediately without
// needing a page refresh.
class StubNode {
  constructor(tag, attrs = {}, children = []) {
    this.tag = tag;
    this.attrs = { ...attrs };
    this.className = attrs.class || '';
    this.dataset = {};
    for (const [k, v] of Object.entries(attrs)) {
      if (k.startsWith('data-')) this.dataset[k.slice(5)] = v;
    }
    this.children = [];
    this._text = attrs._text || '';
    this.open = 'open' in attrs;
    for (const c of children) this.appendChild(c);
  }
  get textContent() { return this._text || this.children.map(c => c.textContent).join(''); }
  set textContent(v) { this._text = v; this.children = []; }
  get outerHTML() { return `<${this.tag} class="${this.className}" data-id="${this.dataset.id || ''}" data-provider="${this.dataset.provider || ''}">${this.innerHTML}</${this.tag}>`; }
  get innerHTML() { return this._text || this.children.map(c => c.outerHTML).join(''); }
  set innerHTML(v) { this._text = v; this.children = []; }
  appendChild(child) { child.parent = this; this.children.push(child); return child; }
  insertBefore(child, ref) {
    if (child.parent) child.parent.children = child.parent.children.filter(c => c !== child);
    child.parent = this;
    const idx = ref ? this.children.indexOf(ref) : -1;
    if (idx === -1) this.children.push(child);
    else this.children.splice(idx, 0, child);
  }
  after(child) {
    if (child.parent) child.parent.children = child.parent.children.filter(c => c !== child);
    child.parent = this.parent;
    const idx = this.parent.children.indexOf(this);
    this.parent.children.splice(idx + 1, 0, child);
  }
  replaceWith(child) {
    const idx = this.parent.children.indexOf(this);
    child.parent = this.parent;
    this.parent.children.splice(idx, 1, child);
    this.parent = null;
  }
  remove() {
    if (!this.parent) return;
    this.parent.children = this.parent.children.filter(c => c !== this);
    this.parent = null;
  }
  matches(sel) {
    return sel.split(',').some(s => {
      s = s.trim();
      if (s.startsWith('.')) return this.className.split(/\s+/).includes(s.slice(1));
      return this.tag === s;
    });
  }
  querySelectorAll(sel) {
    const out = [];
    const walk = n => {
      for (const c of n.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  contains(node) { let cur = node; while (cur) { if (cur === this) return true; cur = cur.parent; } return false; }
}

function buildSection({ activeIds, inactiveIds }) {
  const head = new StubNode('div', { class: 'provider-head' });
  const list = new StubNode('div', { class: 'account-list' },
    activeIds.map(id => new StubNode('div', { class: 'account', 'data-id': id, _text: `active-${id}` })));
  const kids = [head, list];
  if (inactiveIds.length) {
    const count = new StubNode('span', { class: 'inactive-count', _text: String(inactiveIds.length) });
    const summary = new StubNode('summary', { class: 'inactive-head' }, [count]);
    const items = new StubNode('div', { class: 'inactive-items' },
      inactiveIds.map(id => new StubNode('div', { class: 'account inactive-account', 'data-id': id, _text: `inactive-${id}` })));
    kids.push(new StubNode('details', { class: 'inactive-list', open: '' }, [summary, items]));
  }
  return new StubNode('section', { class: 'provider', 'data-provider': 'claude' }, kids);
}

let nextTemplateTree = null;
globalThis.document = {
  activeElement: null,
  createElement: () => ({
    set innerHTML(_) {},
    get content() { return { children: nextTemplateTree }; },
  }),
};
const container = new StubNode('section', { id: 'providers' });
// Initial mount with two active accounts, zero inactive.
nextTemplateTree = [buildSection({ activeIds: ['a', 'b'], inactiveIds: [] })];
patchProviderList(container, 'initial');
assert.equal(container.querySelector('.inactive-list'), null);

// Making 'b' inactive immediately inserts the inactive dock and moves 'b' into it.
nextTemplateTree = [buildSection({ activeIds: ['a'], inactiveIds: ['b'] })];
patchProviderList(container, 'make-b-inactive');
const dock = container.querySelector('.inactive-list');
assert.ok(dock, 'inactive dock must appear immediately without a page reload');
assert.equal(dock.querySelector('.inactive-count').textContent, '1');
assert.deepEqual(dock.querySelectorAll('.account').map(n => n.dataset.id), ['b']);

// User collapses the dock; adding another inactive account preserves its closed state.
dock.open = false;
nextTemplateTree = [buildSection({ activeIds: [], inactiveIds: ['b', 'a'] })];
patchProviderList(container, 'make-a-inactive');
assert.equal(container.querySelector('.inactive-list'), dock, 'dock node must stay stable across updates');
assert.equal(dock.open, false, 'user collapsed state must be preserved');
assert.equal(dock.querySelector('.inactive-count').textContent, '2');
assert.deepEqual(dock.querySelectorAll('.account').map(n => n.dataset.id), ['b', 'a']);

// Making both active again immediately removes the inactive dock.
nextTemplateTree = [buildSection({ activeIds: ['a', 'b'], inactiveIds: [] })];
patchProviderList(container, 'make-both-active');
assert.equal(container.querySelector('.inactive-list'), null, 'inactive dock must disappear immediately when empty');

// Merged layout: inactive dock stays after .merged-windows.
function buildMergedSection({ activeIds, inactiveIds }) {
  const sec = buildSection({ activeIds, inactiveIds });
  const list = sec.querySelector('.account-list');
  const merged = new StubNode('div', { class: 'merged-windows', _text: 'merged' });
  list.after(merged);
  return sec;
}
nextTemplateTree = [buildMergedSection({ activeIds: ['a', 'b'], inactiveIds: ['c'] })];
patchProviderList(container, 'merged-with-inactive');
const claudeSec = container.children[0];
const classes = claudeSec.children.map(c => c.className);
assert.deepEqual(classes, ['provider-head', 'account-list', 'merged-windows', 'inactive-list'],
  'inactive dock must follow merged-windows in merged layout');

// Provider note updates live without a page reload (e.g. Antigravity mode toggle).
{
  const sec1 = buildSection({ activeIds: [], inactiveIds: [] });
  sec1.querySelector('.provider-head').after(new StubNode('p', { class: 'provider-note', _text: 'Safe local mode' }));
  nextTemplateTree = [sec1];
  patchProviderList(container, 'note-1');
  assert.equal(container.querySelector('.provider-note')?.textContent, 'Safe local mode');

  const sec2 = buildSection({ activeIds: [], inactiveIds: [] });
  sec2.querySelector('.provider-head').after(new StubNode('p', { class: 'provider-note', _text: 'Direct OAuth mode' }));
  nextTemplateTree = [sec2];
  patchProviderList(container, 'note-2');
  assert.equal(container.querySelector('.provider-note')?.textContent, 'Direct OAuth mode');
}

console.log('Banked-reset event detection, quota levels, live inactive patching, and replay prevention: OK');
