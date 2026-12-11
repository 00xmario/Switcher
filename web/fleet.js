// Every computer's load, as GET /api/system/fleet answers it: this one, the
// host it uses, and the other computers paired with that host. The menu bar
// shows the ones chosen in Settings, in one of four layouts; this module
// decides what that looks like, and draws it for the Linux tray's panel and
// the Settings preview. The Mac menu draws the same thing natively.
import { esc } from './account-cards.js';
import { level, gigabytes } from './load-card.js';

export const LAYOUTS = [
  { id: 'auto', title: 'Automatic', sub: 'Rings for one computer, rows for more' },
  { id: 'rings', title: 'Rings', sub: 'A set of rings for each computer' },
  { id: 'rows', title: 'Rows', sub: 'One line each: the most in the least room' },
  { id: 'peak', title: 'Busiest', sub: 'One set of rings: the highest reading, and where' },
];

// shown is what the menu shows: the chosen computers, in the fleet's order.
export function shown(fleet) {
  return (fleet?.machines || []).filter(m => m.menu);
}

// layoutFor resolves the automatic layout for a number of computers.
export function layoutFor(layout, count) {
  if (layout === 'rings' || layout === 'rows' || layout === 'peak') return layout;
  return count > 1 ? 'rows' : 'rings';
}

// withGPU says whether any of the computers reads its graphics processor:
// without one, the GPU column is left out rather than shown empty.
export function withGPU(machines) {
  return machines.some(m => m.available && Number.isFinite(m.gpu));
}

// metrics are the columns to show for these computers.
export function metrics(machines) {
  const out = [{ id: 'cpu', label: 'CPU' }, { id: 'memory', label: 'Memory' }];
  if (withGPU(machines)) out.push({ id: 'gpu', label: 'GPU' });
  return out;
}

export function valueOf(m, id) {
  if (!m?.available) return NaN;
  const v = id === 'gpu' ? m.gpu : m[id];
  return Number.isFinite(v) ? Math.max(0, Math.min(100, Math.round(v))) : NaN;
}

// nameOf names a computer for the menu.
export function nameOf(m) {
  if (m.id === 'self') return m.machine || 'This computer';
  return m.machine || (m.role === 'host' ? 'Host' : 'Computer');
}

// tagOf is the small word after a computer's name: which one is the host,
// and which one is this.
export function tagOf(m) {
  if (m.id === 'self') return m.role === 'host' ? 'this · host' : 'this';
  return m.role === 'host' ? 'host' : '';
}

// ago says how long ago a time was, shortly.
export function ago(unix, now = Date.now() / 1000) {
  const s = Math.max(0, now - unix);
  if (s < 90) return 'just now';
  if (s < 3600) return `${Math.round(s / 60)} min ago`;
  if (s < 86400) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} d ago`;
}

// offText says why a computer has no reading, in a few words.
export function offText(m, now) {
  switch (m.reason) {
    case 'offline': return m.seen_at ? `Offline · seen ${ago(m.seen_at, now)}` : 'Offline';
    case 'waiting': return 'Waiting for its first reading';
    case 'unreachable': return 'Not answering';
    case 'update': return 'Needs a newer Switcher';
    default: return 'No readings here';
  }
}

// offTip explains it in full.
export function offTip(m) {
  const name = nameOf(m);
  switch (m.reason) {
    case 'offline': return `${name} stopped sending its load: it may be asleep, offline or quit.`;
    case 'waiting': return `${name} sends its load once it is on and runs Switcher 1.52 or later.`;
    case 'unreachable': return `Can't reach ${name} right now.`;
    case 'update': return `Update ${name} to see every computer's load.`;
    default: return `${name} has no load readings.`;
  }
}

// peak is the busiest reading of each metric across the computers, and
// which computer it is on.
export function peak(machines) {
  const out = {};
  for (const { id } of metrics(machines)) {
    let best = null;
    for (const m of machines) {
      const v = valueOf(m, id);
      if (Number.isFinite(v) && (!best || v > best.value)) best = { value: v, machine: m };
    }
    out[id] = best;
  }
  return out;
}

function detailOf(m, id) {
  if (id === 'cpu') return m.cores > 0 ? `${m.cores} cores` : '';
  if (id === 'memory') return m.memory_total > 0 ? `${gigabytes(m.memory_used)} of ${gigabytes(m.memory_total)} GB` : '';
  return '';
}

const ICONS = {
  laptop: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4.5" y="5" width="15" height="10.5" rx="1.6"/><path d="M2.5 18.5h19"/></svg>',
  server: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3.5" y="4" width="17" height="7" rx="2"/><rect x="3.5" y="13" width="17" height="7" rx="2"/><path d="M7.5 7.5h.01M7.5 16.5h.01M11 7.5h5M11 16.5h5"/></svg>',
  stack: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="7" width="12" height="9" rx="1.6"/><path d="M7 4h12.4c.9 0 1.6.7 1.6 1.6V13M3 19.5h12"/></svg>',
};

// iconOf: a Mac is a laptop, a Linux computer a server.
export function iconOf(m) {
  return m.platform === 'linux' ? ICONS.server : ICONS.laptop;
}

function ringHTML(label, value, detail) {
  const known = Number.isFinite(value);
  return `<div class="gauge is-${known ? level(value) : 'unknown'}" role="meter" aria-label="${esc(label)}" aria-valuemin="0" aria-valuemax="100" ${known ? `aria-valuenow="${value}"` : ''}>
      <span class="ring"><svg viewBox="0 0 48 48" aria-hidden="true"><circle class="ring-track" cx="24" cy="24" r="20" pathLength="100"/><circle class="ring-arc" cx="24" cy="24" r="20" pathLength="100" style="stroke-dasharray:${known ? value : 0} 100"/></svg>
      <span class="ring-value">${known ? `${value}<small>%</small>` : '–'}</span></span>
      <span class="gauge-label">${esc(label)}</span>
      <span class="gauge-detail">${esc(known ? detail : 'No reading')}</span>
    </div>`;
}

function headHTML(icon, name, tag, live, note = '') {
  return `<div class="fl-head"><span class="fl-icon" aria-hidden="true">${icon}</span><strong class="fl-name">${esc(name)}</strong>${tag ? `<span class="fl-tag">${esc(tag)}</span>` : ''}
    ${note ? `<span class="fl-note">${esc(note)}</span>` : ''}<span class="fl-live${live ? '' : ' is-off'}" aria-hidden="true"></span></div>`;
}

function ringsHTML(machines, href, now) {
  return machines.map(m => {
    // Each computer its own rings: one without a graphics reading shows
    // two, not an empty third.
    const cols = metrics([m]);
    const body = m.available
      ? `<div class="gauges" style="--cols:${cols.length}">${cols.map(c => ringHTML(c.label, valueOf(m, c.id), detailOf(m, c.id))).join('')}</div>`
      : `<p class="fl-off" title="${esc(offTip(m))}">${esc(offText(m, now))}</p>`;
    const link = href && m.available ? href(m) : '';
    const card = link ? `<a class="card fl-card is-link" href="${esc(link)}" target="_blank" rel="noopener" title="See what is using ${esc(nameOf(m))}">${body}</a>`
      : `<div class="card fl-card">${body}</div>`;
    return `<section class="fl-machine" data-machine="${esc(m.id)}" aria-label="Load on ${esc(nameOf(m))}">${headHTML(iconOf(m), nameOf(m), tagOf(m), m.available)}${card}</section>`;
  }).join('');
}

function cellHTML(m, id) {
  const v = valueOf(m, id);
  if (!Number.isFinite(v)) return `<span class="fl-cell is-unknown"><b>–</b><i><s style="width:0"></s></i></span>`;
  return `<span class="fl-cell is-${level(v)}"><b>${v}<small>%</small></b><i><s style="width:${v}%"></s></i></span>`;
}

function rowsHTML(machines, href, now) {
  const cols = metrics(machines);
  const live = machines.some(m => m.available);
  const rows = machines.map(m => {
    // No tag pill here: the name needs the room. This computer's icon is
    // in the accent colour, and the tag is in the tooltip.
    const tip = tagOf(m) ? `${nameOf(m)} (${tagOf(m)})` : nameOf(m);
    const name = `<span class="fl-row-name${m.id === 'self' ? ' is-this' : ''}" title="${esc(tip)}"><span class="fl-icon" aria-hidden="true">${iconOf(m)}</span><span class="fl-row-text">${esc(nameOf(m))}</span></span>`;
    const cells = m.available ? cols.map(c => cellHTML(m, c.id)).join('')
      : `<span class="fl-row-off" title="${esc(offTip(m))}">${esc(offText(m, now))}</span>`;
    const link = href && m.available ? href(m) : '';
    const tag = link ? 'a' : 'div';
    const attrs = link ? ` href="${esc(link)}" target="_blank" rel="noopener" title="See what is using ${esc(nameOf(m))}"` : '';
    return `<${tag} class="fl-row${m.available ? '' : ' is-off'}${link ? ' is-link' : ''}" data-machine="${esc(m.id)}"${attrs}>${name}${cells}</${tag}>`;
  }).join('');
  const count = machines.length;
  return `<section class="fl-machine fl-rows-wrap" aria-label="Load on ${count} computers">${headHTML(ICONS.stack, 'Computers', '', live, `${count}`)}
    <div class="card fl-table" style="--cols:${cols.length}">
      <div class="fl-cols" aria-hidden="true"><span></span>${cols.map(c => `<span>${c.label}</span>`).join('')}</div>
      ${rows}
    </div></section>`;
}

function peakHTML(machines, href, now) {
  const cols = metrics(machines);
  const top = peak(machines);
  const reporting = machines.filter(m => m.available).length;
  const note = reporting === machines.length ? `${machines.length} computers` : `${reporting} of ${machines.length} reporting`;
  const rings = cols.map(c => {
    const best = top[c.id];
    return ringHTML(c.label, best ? best.value : NaN, best ? `on ${nameOf(best.machine)}` : '');
  }).join('');
  const body = reporting ? `<div class="gauges" style="--cols:${cols.length}">${rings}</div>`
    : `<p class="fl-off">${esc(machines.length ? offText(machines[0], now) : 'No computers')}</p>`;
  const link = href && reporting ? href(null) : '';
  const card = link ? `<a class="card fl-card is-link" href="${esc(link)}" target="_blank" rel="noopener" title="See every computer">${body}</a>`
    : `<div class="card fl-card">${body}</div>`;
  return `<section class="fl-machine" aria-label="Busiest of ${machines.length} computers">${headHTML(ICONS.stack, 'Busiest', '', reporting > 0, note)}${card}</section>`;
}

// menuHTML draws the menu's load section as the Mac menu bar shows it: the
// chosen computers in the chosen layout. href(machine) gives the link a
// computer opens, href(null) the one for all of them.
export function menuHTML(fleet, { href = null, now = Date.now() / 1000 } = {}) {
  const machines = shown(fleet);
  if (!machines.length) return '';
  const layout = layoutFor(fleet.layout, machines.length);
  const inner = layout === 'rows' ? rowsHTML(machines, href, now)
    : layout === 'peak' && machines.length > 1 ? peakHTML(machines, href, now)
    : ringsHTML(machines, href, now);
  return `<div class="fleet-menu is-${layout}">${inner}</div>`;
}

// shape is what decides a redraw: another set of computers, a reading
// gone or back. A new reading of the same shape only moves values.
export function shape(fleet) {
  const machines = shown(fleet);
  return JSON.stringify([fleet?.layout, withGPU(machines), machines.map(m => [m.id, m.machine, m.available, m.reason, m.role])]);
}

// update moves the values of a menu already drawn to a new reading of the
// same shape, so rings and bars ease instead of redrawing.
export function update(root, fleet) {
  const host = root?.querySelector?.('.fleet-menu');
  if (!host) return false;
  const fresh = document.createElement('div');
  fresh.innerHTML = menuHTML(fleet);
  const next = fresh.querySelector('.fleet-menu');
  if (!next) return false;
  const from = host.querySelectorAll('.gauge, .fl-cell');
  const to = next.querySelectorAll('.gauge, .fl-cell');
  if (from.length !== to.length) return false;
  from.forEach((el, i) => {
    const n = to[i];
    el.className = n.className;
    if (el.classList.contains('gauge')) {
      el.querySelector('.ring-arc').style.strokeDasharray = n.querySelector('.ring-arc').style.strokeDasharray;
      el.querySelector('.ring-value').innerHTML = n.querySelector('.ring-value').innerHTML;
      el.querySelector('.gauge-detail').textContent = n.querySelector('.gauge-detail').textContent;
      for (const a of ['aria-valuenow']) {
        if (n.hasAttribute(a)) el.setAttribute(a, n.getAttribute(a)); else el.removeAttribute(a);
      }
    } else {
      el.querySelector('b').innerHTML = n.querySelector('b').innerHTML;
      el.querySelector('s').style.width = n.querySelector('s').style.width;
    }
  });
  return true;
}
