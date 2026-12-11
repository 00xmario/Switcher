// Settings › General › Load in the menu bar: which computers' load the menu
// bar shows, and how, with a live preview drawn from the real readings as
// the menu draws them. Saved per computer (PATCH /api/settings menu_load).
import { esc } from './account-cards.js';
import { LAYOUTS, menuHTML, nameOf, tagOf, iconOf, offText, valueOf, layoutFor, shown } from './fleet.js';

const POLL_MS = 2000;

// LAYOUT_ART sketches each layout in a few strokes.
const ring = (x, v) => `<circle cx="${x}" cy="12" r="6.5" fill="none" stroke="var(--track-art)" stroke-width="2.4"/><circle cx="${x}" cy="12" r="6.5" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" pathLength="100" stroke-dasharray="${v} 100" transform="rotate(-90 ${x} 12)"/>`;
const row = (y, a, b) => `<rect x="3" y="${y}" width="14" height="3" rx="1.5" fill="var(--track-art)"/><rect x="22" y="${y}" width="16" height="3" rx="1.5" fill="var(--track-art)"/><rect x="22" y="${y}" width="${a}" height="3" rx="1.5" fill="currentColor"/><rect x="42" y="${y}" width="16" height="3" rx="1.5" fill="var(--track-art)"/><rect x="42" y="${y}" width="${b}" height="3" rx="1.5" fill="currentColor"/>`;
export const LAYOUT_ART = {
  auto: `<svg viewBox="0 0 60 24">${ring(10, 60)}${ring(29, 35)}<path d="M42 8l5 4-5 4" fill="none" stroke="var(--track-art)" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/><rect x="51" y="6" width="7" height="2.4" rx="1.2" fill="currentColor"/><rect x="51" y="11" width="7" height="2.4" rx="1.2" fill="currentColor"/><rect x="51" y="16" width="7" height="2.4" rx="1.2" fill="currentColor"/></svg>`,
  rings: `<svg viewBox="0 0 60 24">${ring(12, 70)}${ring(30, 40)}${ring(48, 20)}</svg>`,
  rows: `<svg viewBox="0 0 60 24">${row(4, 9, 5)}${row(10.5, 4, 12)}${row(17, 13, 7)}</svg>`,
  peak: `<svg viewBox="0 0 60 24">${ring(18, 85)}${ring(42, 55)}<path d="M18 2.2v2.4M42 2.2v2.4" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"/></svg>`,
};

// chosenIDs is the menu's computers as they stand, to change one of them.
export function chosenIDs(fleet) {
  return shown(fleet).map(m => m.id);
}

// toggled is the list after turning one computer on or off.
export function toggled(fleet, id, on) {
  const ids = new Set(chosenIDs(fleet));
  if (on) ids.add(id); else ids.delete(id);
  return (fleet?.machines || []).map(m => m.id).filter(x => ids.has(x));
}

function machineRowHTML(m, now) {
  const tag = tagOf(m);
  const reading = m.available
    ? ['cpu', 'memory', 'gpu'].map(id => [id, valueOf(m, id)]).filter(([, v]) => Number.isFinite(v))
      .map(([id, v]) => `${v}% ${id === 'cpu' ? 'CPU' : id === 'memory' ? 'memory' : 'GPU'}`).join(' · ')
    : offText(m, now);
  return `<label class="settings-row ml-machine${m.available ? '' : ' is-off'}">
      <span class="ml-machine-icon" aria-hidden="true">${iconOf(m)}</span>
      <div><strong>${esc(nameOf(m))}${tag ? ` <span class="ml-tag">${esc(tag)}</span>` : ''}</strong><span class="dim">${esc(reading)}</span></div>
      <span class="switch-wrap"><input type="checkbox" data-menu-machine="${esc(m.id)}" aria-label="Show ${esc(nameOf(m))} in the menu bar" ${m.menu ? 'checked' : ''}><span class="switch-visual"></span></span>
    </label>`;
}

function layoutsHTML(fleet) {
  const count = shown(fleet).length;
  return `<div class="ml-layouts" role="radiogroup" aria-label="Menu bar load layout">${LAYOUTS.map(l => {
    const on = (fleet.layout || 'auto') === l.id;
    const sub = l.id === 'auto' && count ? `${l.sub} · now ${LAYOUTS.find(x => x.id === layoutFor('auto', count)).title.toLowerCase()}` : l.sub;
    return `<button type="button" class="ml-layout" role="radio" aria-checked="${on}" data-menu-layout="${l.id}">
      <span class="ml-layout-art" aria-hidden="true">${LAYOUT_ART[l.id]}</span>
      <span class="ml-layout-text"><strong>${l.title}</strong><span>${esc(sub)}</span></span>
    </button>`;
  }).join('')}</div>`;
}

// cardHTML is the whole card for a fleet answer.
export function cardHTML(fleet, { platform = 'darwin', now = Date.now() / 1000 } = {}) {
  const where = platform === 'linux' ? 'tray panel' : 'menu bar';
  const machines = fleet?.machines || [];
  const preview = menuHTML(fleet, { now });
  const working = machines.find(m => m.menu);
  const autoNote = fleet.auto
    ? `<p class="ml-auto"><span class="ml-auto-chip">Automatic</span> Showing the computer doing the work${working ? `: ${esc(nameOf(working))}` : ''}. Turn computers on to choose your own.</p>`
    : `<p class="ml-auto">Your choice. <button type="button" class="link-button" data-menu-auto>Back to automatic</button></p>`;
  return `<div class="set-card-head"><h3>Load in the ${where}</h3><p class="settings-sub">How busy your computers are: each one paired with the same host sends its load, so any of them can show all of them.</p></div>
    <div class="set-split ml-split">
      <div class="ml-preview-wrap" aria-hidden="true">
        <div class="ml-preview">${preview || `<p class="ml-empty">No computers chosen: the ${where} shows no load.</p>`}</div>
        <p class="ml-preview-note">Live preview</p>
      </div>
      <div class="set-rows ml-rows">
        <div class="ml-group-title">Computers</div>
        ${autoNote}
        ${machines.length > 1 ? '' : '<p class="ml-hint dim">Pair your other computers with this host, or this computer with one, and they show up here.</p>'}
        <div class="ml-machines">${machines.map(m => machineRowHTML(m, now)).join('')}</div>
      </div>
    </div>
    <div class="ml-layout-block">
      <div class="ml-group-title">Layout</div>
      ${layoutsHTML(fleet)}
    </div>`;
}

// mount draws the card into root and keeps it live while it is on screen.
// save(body) stores a change; toast(text) says what happened.
let generation = 0;
export function mount(root, { api, save, toast = () => {}, platform = 'darwin' }) {
  const mine = ++generation;
  const where = platform === 'linux' ? 'tray panel' : 'menu bar';
  let fleet = null, timer = null, busy = false;
  const alive = () => mine === generation && root.isConnected;

  function draw() {
    if (!fleet || !alive()) return;
    // A redraw keeps the focus where it was.
    const focused = document.activeElement && root.contains(document.activeElement)
      ? (document.activeElement.dataset.menuMachine && `[data-menu-machine="${document.activeElement.dataset.menuMachine}"]`)
        || (document.activeElement.dataset.menuLayout && `[data-menu-layout="${document.activeElement.dataset.menuLayout}"]`) : null;
    root.innerHTML = cardHTML(fleet, { platform });
    if (focused) root.querySelector(focused)?.focus();
  }

  // update moves the preview and the readings without redrawing the rest.
  function refresh(next) {
    const same = fleet && JSON.stringify(fleet.machines.map(m => [m.id, m.menu, m.available, m.machine])) === JSON.stringify(next.machines.map(m => [m.id, m.menu, m.available, m.machine]))
      && fleet.layout === next.layout && fleet.auto === next.auto;
    fleet = next;
    if (!same || !root.querySelector('.ml-preview')) { draw(); return; }
    const preview = root.querySelector('.ml-preview');
    const html = menuHTML(fleet);
    if (html) preview.innerHTML = html;
    const now = Date.now() / 1000;
    root.querySelectorAll('.ml-machine').forEach((row, i) => {
      const m = fleet.machines[i];
      const fresh = document.createElement('div');
      fresh.innerHTML = machineRowHTML(m, now);
      row.querySelector('.dim').textContent = fresh.querySelector('.dim').textContent;
    });
  }

  async function poll() {
    if (!alive()) return;
    if (!document.hidden && !busy) {
      try {
        refresh(await api('/api/system/fleet'));
      } catch (error) {
        if (error?.status === 404) { root.hidden = true; return; }
      }
    }
    clearTimeout(timer);
    if (alive()) timer = setTimeout(poll, POLL_MS);
  }

  async function change(body, done) {
    busy = true;
    try {
      await save({ menu_load: body });
      const next = await api('/api/system/fleet');
      fleet = next;
      draw();
      toast(done);
    } catch (error) {
      draw();
      toast(error.message || 'Could not save');
    } finally {
      busy = false;
    }
  }

  root.addEventListener('change', event => {
    const input = event.target.closest('[data-menu-machine]');
    if (!input || !fleet) return;
    const m = fleet.machines.find(x => x.id === input.dataset.menuMachine);
    change({ machines: toggled(fleet, input.dataset.menuMachine, input.checked) },
      `${m ? nameOf(m) : 'That computer'} ${input.checked ? 'shows' : 'no longer shows'} in the ${where}`);
  });
  root.addEventListener('click', event => {
    const layout = event.target.closest('[data-menu-layout]');
    if (layout && fleet && layout.dataset.menuLayout !== fleet.layout) {
      const title = LAYOUTS.find(l => l.id === layout.dataset.menuLayout)?.title || 'New';
      change({ layout: layout.dataset.menuLayout }, `${title} layout saved`);
      return;
    }
    if (event.target.closest('[data-menu-auto]')) change({ machines: null }, `The ${where} shows the computer doing the work`);
  });
  root.innerHTML = '<div class="set-card-head"><h3>Load</h3><p class="settings-sub">Reading your computers…</p></div>';
  poll();
}
