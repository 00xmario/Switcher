import test from 'node:test';
import assert from 'node:assert/strict';
import { menuHTML, layoutFor, withGPU, metrics, peak, offText, shape, nameOf, tagOf, shown } from './fleet.js';
import { cardHTML, toggled, chosenIDs } from './menu-load-settings.js';

// Blocks become spaces, inline marks such as the % sign's do not.
const text = html => html.replace(/<\/?(?:span|div|a|section|strong|p|b|label|button|h3)\b[^>]*>/g, ' ').replace(/<[^>]*>/g, '').replace(/\s+/g, ' ').trim();
const GB = 2 ** 30;
const host = { id: 'host', role: 'host', machine: 'k12', platform: 'linux', remote: true, available: true, cpu: 21, cores: 16, memory: 13, memory_used: 4 * GB, memory_total: 29.6 * GB, menu: true };
const self = { id: 'self', role: 'device', this: true, machine: 'MacBook Pro', platform: 'darwin', available: true, cpu: 34, cores: 12, memory: 71, memory_used: 25.6 * GB, memory_total: 36 * GB, gpu: 22, menu: true };
const mini = { id: 'a1b2c3d4e5f60718', role: 'device', machine: 'M1 mini', platform: 'darwin', remote: true, available: true, cpu: 93, cores: 8, memory: 58, gpu: 4, menu: true };
const studio = { id: '0f1e2d3c4b5a6978', role: 'device', machine: 'studio', platform: 'darwin', remote: true, available: false, reason: 'offline', seen_at: 1000, menu: true };

test('automatic draws rings for one computer and rows for more', () => {
  assert.equal(layoutFor('auto', 1), 'rings');
  assert.equal(layoutFor('auto', 3), 'rows');
  assert.equal(layoutFor('peak', 1), 'peak');
  assert.equal(layoutFor('nonsense', 2), 'rows');
  assert.match(menuHTML({ machines: [host], layout: 'auto' }), /fleet-menu is-rings/);
  assert.match(menuHTML({ machines: [host, self], layout: 'auto' }), /fleet-menu is-rows/);
});

test('only the computers chosen for the menu are drawn, and none draws nothing', () => {
  const fleet = { machines: [host, { ...self, menu: false }], layout: 'rings' };
  assert.deepEqual(shown(fleet).map(m => m.id), ['host']);
  assert.doesNotMatch(text(menuHTML(fleet)), /MacBook/);
  assert.equal(menuHTML({ machines: [{ ...host, menu: false }], layout: 'rings' }), '');
});

test('no empty GPU: a computer without a graphics reading shows two rings', () => {
  assert.equal(withGPU([host]), false);
  assert.deepEqual(metrics([host]).map(m => m.id), ['cpu', 'memory']);
  assert.deepEqual(metrics([host, self]).map(m => m.id), ['cpu', 'memory', 'gpu']);
  const html = menuHTML({ machines: [host, self], layout: 'rings' });
  const [k12, mac] = html.split('data-machine=').slice(1);
  assert.equal((k12.match(/class="gauge /g) || []).length, 2);
  assert.equal((mac.match(/class="gauge /g) || []).length, 3);
  // Rows keep the column for the computers that have one.
  assert.match(text(menuHTML({ machines: [host, self], layout: 'rows' })), /CPU Memory GPU/);
  assert.doesNotMatch(text(menuHTML({ machines: [host], layout: 'rows' })), /GPU/);
});

test('rows: one line each, busy and strained values coloured, offline ones say since when', () => {
  const html = menuHTML({ machines: [host, self, mini, studio], layout: 'rows' }, { now: 1000 + 25 * 60 });
  assert.match(text(html), /Computers 4/);
  assert.match(text(html), /k12 21% 13% – MacBook Pro 34% 71% 22% M1 mini 93% 58% 4% studio Offline · seen 25 min ago/);
  assert.match(html, /fl-cell is-strained"><b>93/);
  assert.match(html, /fl-cell is-busy"><b>71/);
  assert.match(html, /fl-row-name is-this" title="MacBook Pro \(this\)"/);
});

test('busiest: the highest reading of each, and the computer it is on', () => {
  const top = peak([host, self, mini, studio]);
  assert.equal(top.cpu.value, 93);
  assert.equal(top.cpu.machine.id, mini.id);
  assert.equal(top.memory.machine.id, 'self');
  assert.equal(top.gpu.value, 22);
  const html = menuHTML({ machines: [host, self, mini, studio], layout: 'peak' });
  assert.match(text(html), /Busiest 3 of 4 reporting 93% CPU on M1 mini 71% Memory on MacBook Pro 22% GPU on MacBook Pro/);
  // Busiest of one computer is that computer's rings.
  assert.match(menuHTML({ machines: [host], layout: 'peak' }), /data-machine="host"/);
});

test('names, tags and why a computer has no reading', () => {
  assert.equal(nameOf({ id: 'self' }), 'This computer');
  assert.equal(nameOf({ id: 'host', role: 'host' }), 'Host');
  assert.equal(tagOf(self), 'this');
  assert.equal(tagOf({ id: 'self', role: 'host' }), 'this · host');
  assert.equal(tagOf(host), 'host');
  assert.equal(tagOf(mini), '');
  assert.equal(offText({ reason: 'waiting' }), 'Waiting for its first reading');
  assert.equal(offText({ reason: 'unreachable' }), 'Not answering');
  assert.equal(offText({ reason: 'offline', seen_at: 0 }), 'Offline');
  assert.equal(offText({ reason: 'offline', seen_at: 100 }, 100 + 3 * 3600), 'Offline · seen 3 h ago');
});

test('a new reading of the same computers keeps the shape; another computer changes it', () => {
  const a = { machines: [host, self], layout: 'rows' };
  assert.equal(shape(a), shape({ machines: [{ ...host, cpu: 80 }, { ...self, memory: 2 }], layout: 'rows' }));
  assert.notEqual(shape(a), shape({ machines: [host, { ...self, menu: false }], layout: 'rows' }));
  assert.notEqual(shape(a), shape({ machines: [host, { ...self, available: false, reason: 'offline' }], layout: 'rows' }));
});

test('names are escaped', () => {
  const html = menuHTML({ machines: [{ ...mini, machine: '<img src=x onerror=alert(1)>' }], layout: 'rows' });
  assert.doesNotMatch(html, /<img/);
});

test('settings: turning a computer on or off keeps the others, in the fleet order', () => {
  const fleet = { machines: [host, { ...self, menu: false }, mini], layout: 'auto', auto: false };
  assert.deepEqual(chosenIDs(fleet), ['host', mini.id]);
  assert.deepEqual(toggled(fleet, 'self', true), ['host', 'self', mini.id]);
  assert.deepEqual(toggled(fleet, 'host', false), [mini.id]);
});

test('settings: the card says whether the menu follows the work, and previews it', () => {
  const auto = cardHTML({ machines: [host, { ...self, menu: false }], layout: 'auto', auto: true });
  assert.match(text(auto), /Load in the menu bar/);
  assert.match(text(auto), /Automatic Showing the computer doing the work: k12/);
  assert.match(auto, /data-menu-machine="host"[^>]*checked/);
  assert.match(auto, /data-menu-layout="auto"/);
  assert.match(auto, /aria-checked="true" data-menu-layout="auto"/);
  const chosen = cardHTML({ machines: [host, self], layout: 'rows', auto: false }, { platform: 'linux' });
  assert.match(text(chosen), /Load in the tray panel/);
  assert.match(chosen, /data-menu-auto/);
  assert.match(chosen, /aria-checked="true" data-menu-layout="rows"/);
  const none = cardHTML({ machines: [{ ...host, menu: false }], layout: 'auto', auto: false });
  assert.match(text(none), /No computers chosen/);
});
