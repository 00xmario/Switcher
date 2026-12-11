// The load page: every computer's load, and for the one picked, how busy it
// has been over the last two minutes and what is using it, by application.
// The computers are this one, the host whose accounts it uses, and the
// others paired with that host; each sends its load to the host. It reads
// GET /api/system/fleet and the picked computer's apps every two seconds,
// only while it is open. An older Switcher gives one computer, from
// GET /api/system/apps.
import { level, gigabytes } from './load-card.js';
import { esc } from './account-cards.js';
import { nameOf, tagOf, iconOf, offText, offTip, valueOf } from './fleet.js';

const POLL_MS = 2000;
const HISTORY = 60; // two minutes of readings
const ROWS = 12;

const METRICS = [
  { id: 'cpu', label: 'CPU', sort: 'Processor' },
  { id: 'memory', label: 'Memory', sort: 'Memory' },
  { id: 'gpu', label: 'GPU', sort: 'Graphics' },
];

// bytes says a size in the unit that reads best.
export function bytes(n) {
  if (!(n > 0)) return '0 MB';
  if (n >= 2 ** 30) return `${gigabytes(n)} GB`;
  return `${Math.max(1, Math.round(n / 2 ** 20))} MB`;
}

// share says a percentage, with a decimal below ten.
export function share(v) {
  if (!Number.isFinite(v)) return '–';
  return v < 10 ? `${(Math.round(v * 10) / 10).toFixed(1)}%` : `${Math.round(v)}%`;
}

// value is one metric of the reading, or NaN without one.
function value(view, id) {
  if (!view?.available) return NaN;
  if (id === 'gpu') return Number.isFinite(view.gpu) ? view.gpu : NaN;
  return view[id];
}

function detail(view, id) {
  if (!view?.available) return '';
  if (id === 'cpu') return view.cores > 0 ? `${view.cores} cores` : '';
  if (id === 'memory') return view.memory_total > 0 ? `${gigabytes(view.memory_used)} of ${gigabytes(view.memory_total)} GB` : '';
  if (!Number.isFinite(view.gpu)) return 'No reading';
  const vram = (view.apps || []).reduce((sum, a) => sum + (a.gpu_memory || 0), 0);
  return vram > 0 ? `${bytes(vram)} graphics memory in use` : '';
}

// sparkPath draws the history as a line and the area under it, newest on
// the right, in a 120 by 40 box. A missed reading breaks the line.
export function sparkPath(points) {
  const x = i => (120 * (i + HISTORY - points.length)) / (HISTORY - 1);
  const y = p => 38 - (Math.max(0, Math.min(100, p)) / 100) * 34;
  const runs = [];
  let run = [];
  points.forEach((p, i) => {
    if (Number.isFinite(p)) run.push([i, p]);
    else if (run.length) { runs.push(run); run = []; }
  });
  if (run.length) runs.push(run);
  let line = '', area = '';
  for (const r of runs.filter(r => r.length > 1)) {
    const path = r.map(([i, p], n) => `${n ? 'L' : 'M'}${x(i).toFixed(2)} ${y(p).toFixed(2)}`).join('');
    line += path;
    area += `${path}L${x(r[r.length - 1][0]).toFixed(2)} 40L${x(r[0][0]).toFixed(2)} 40Z`;
  }
  return { line, area };
}

function metricHTML(m) {
  return `<article class="load-metric" data-metric="${m.id}">
      <div class="load-metric-head">
        <span class="load-metric-label">${m.label}</span>
        <span class="load-ring" aria-hidden="true"><svg viewBox="0 0 48 48"><circle class="ring-track" cx="24" cy="24" r="19" pathLength="100"/><circle class="ring-arc" cx="24" cy="24" r="19" pathLength="100" style="stroke-dasharray:0 100"/></svg></span>
      </div>
      <p class="load-metric-value" role="meter" aria-label="${m.label}" aria-valuemin="0" aria-valuemax="100">–</p>
      <p class="load-metric-detail"></p>
      <svg class="load-spark" viewBox="0 0 120 40" preserveAspectRatio="none" aria-hidden="true">
        <defs><linearGradient id="spark-${m.id}" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="currentColor" stop-opacity=".22"/><stop offset="1" stop-color="currentColor" stop-opacity="0"/></linearGradient></defs>
        <path class="load-spark-base" d="M0 39.5H120" vector-effect="non-scaling-stroke"/>
        <path class="load-spark-area" fill="url(#spark-${m.id})" d=""/>
        <path class="load-spark-line" d="" vector-effect="non-scaling-stroke"/>
      </svg>
    </article>`;
}

function shellHTML() {
  return `<div class="usage-head load-head-row">
      <p class="usage-crumb">Load <span class="crumb-sep">/</span> <span data-load-machine>This computer</span> <span class="load-host-chip" data-load-host hidden>host</span></p>
      <p class="load-live-note"><span class="load-live-dot" aria-hidden="true"></span><span data-load-status>Connecting…</span></p>
    </div>
    <div class="load-fleet" data-load-fleet role="tablist" aria-label="Computers" hidden></div>
    <p class="load-off-note" data-load-off hidden></p>
    <div class="load-metrics">${METRICS.map(metricHTML).join('')}</div>
    <div class="usage-breakdown load-apps">
      <div class="usage-breakdown-head">
        <h2>What's using it</h2>
        <div class="usage-mode" role="radiogroup" aria-label="Sort by">
          ${METRICS.map((m, i) => `<button type="button" role="radio" data-load-sort="${m.id}" class="${i ? '' : 'active'}" aria-checked="${i ? 'false' : 'true'}">${m.sort}</button>`).join('')}
        </div>
      </div>
      <p class="load-apps-note" data-load-apps-note></p>
      <ol class="load-app-list" data-load-list></ol>
      <button type="button" class="load-more" data-load-more hidden>Show more</button>
    </div>
    <p class="load-foot">Grouped by app, named after the program: no arguments, files or users. Live while this page is open.</p>`;
}

// rank orders the apps by the chosen metric, and says each one's share of
// the machine and the value to show.
export function rank(view, sort) {
  const apps = [...(view?.apps || [])];
  const total = view?.memory_total || 0;
  const pick = {
    cpu: a => ({ n: a.cpu || 0, bar: a.cpu || 0, text: share(a.cpu || 0) }),
    memory: a => ({ n: a.memory || 0, bar: total > 0 ? (100 * (a.memory || 0)) / total : 0, text: bytes(a.memory) }),
    gpu: a => ({ n: (a.gpu || 0) * 1e15 + (a.gpu_memory || 0), bar: a.gpu || 0, text: share(a.gpu || 0) }),
  }[sort];
  return apps.map(a => ({ app: a, ...pick(a) })).sort((x, y) => y.n - x.n || x.app.name.localeCompare(y.app.name));
}

function metaText(app, sort) {
  const parts = [`${app.processes} process${app.processes === 1 ? '' : 'es'}`];
  if (sort !== 'cpu') parts.push(`${share(app.cpu || 0)} CPU`);
  if (sort !== 'memory') parts.push(bytes(app.memory));
  if (sort === 'gpu' && app.gpu_memory > 0) parts.push(`${bytes(app.gpu_memory)} graphics memory`);
  return parts.join(' · ');
}

function monogram(name) {
  const letter = [...String(name).replace(/^[^\p{L}\p{N}]+/u, '')][0] || '?';
  return letter.toUpperCase();
}

// tileHTML is one computer in the row at the top: its name, and its three
// readings as small bars, with how its processor moved behind them.
function tileHTML(m, picked, points, now) {
  // A computer without a graphics reading shows two, not an empty third.
  const shownMetrics = METRICS.filter(x => x.id !== 'gpu' || Number.isFinite(valueOf(m, 'gpu')));
  const cells = m.available ? shownMetrics.map(x => {
    const v = valueOf(m, x.id);
    const known = Number.isFinite(v);
    return `<span class="lf-cell is-${known ? level(v) : 'unknown'}"><span class="lf-cell-label">${x.label}</span><b>${known ? `${v}<small>%</small>` : '–'}</b><i><s style="width:${known ? v : 0}%"></s></i></span>`;
  }).join('') : `<span class="lf-off" title="${esc(offTip(m))}">${esc(offText(m, now))}</span>`;
  const { line, area } = sparkPath(points || []);
  const tag = tagOf(m);
  return `<button type="button" class="lf-tile${picked ? ' is-picked' : ''}${m.available ? '' : ' is-off'}" role="tab" aria-selected="${picked}" data-load-pick="${esc(m.id)}">
      <svg class="lf-spark" viewBox="0 0 120 40" preserveAspectRatio="none" aria-hidden="true"><path class="lf-spark-area" d="${area}"/><path class="lf-spark-line" d="${line}" vector-effect="non-scaling-stroke"/></svg>
      <span class="lf-head"><span class="lf-icon" aria-hidden="true">${iconOf(m)}</span><span class="lf-name">${esc(nameOf(m))}</span>${tag ? `<span class="lf-tag">${esc(tag)}</span>` : ''}<span class="lf-dot${m.available ? '' : ' is-off'}" aria-hidden="true"></span></span>
      <span class="lf-cells" style="--cols:${m.available ? shownMetrics.length : 1}">${cells}</span>
    </button>`;
}

// pickFrom chooses the computer to show: the one asked for, if listed, or
// the first the menu shows, or this one.
export function pickFrom(fleet, wanted) {
  const machines = fleet?.machines || [];
  if (wanted && machines.some(m => m.id === wanted)) return wanted;
  return (machines.find(m => m.menu) || machines.find(m => m.id === 'self') || machines[0])?.id || 'self';
}

export function createLoadPage({ api, root, onVisible = () => {}, onPick = () => {} }) {
  let active = false, timer = null, inFlight = false, view = null, machine = null, lastAt = 0;
  let sort = 'cpu', expanded = false, failures = 0;
  // Every computer's readings, by id, and the computer picked.
  let fleet = null, legacy = false, picked = null, wanted = null;
  const histories = new Map();
  const historyOf = id => {
    if (!histories.has(id)) histories.set(id, { cpu: [], memory: [], gpu: [] });
    return histories.get(id);
  };
  root.innerHTML = shellHTML();
  const $ = sel => root.querySelector(sel);

  function bindControls() {
    sort = 'cpu';
    expanded = false;
    root.querySelectorAll('[data-load-sort]').forEach(button => button.addEventListener('click', () => {
      if (button.disabled) return;
      sort = button.dataset.loadSort;
      root.querySelectorAll('[data-load-sort]').forEach(b => {
        b.classList.toggle('active', b === button);
        b.setAttribute('aria-checked', String(b === button));
      });
      renderApps(true);
    }));
    $('[data-load-more]').addEventListener('click', () => { expanded = !expanded; renderApps(true); });
    $('[data-load-fleet]').addEventListener('click', event => {
      const tile = event.target.closest('[data-load-pick]');
      if (tile) pick(tile.dataset.loadPick);
    });
  }
  bindControls();

  // pick shows another computer: its history is kept, its apps are asked
  // for at once.
  function pick(id) {
    if (id === picked) return;
    wanted = id;
    picked = id;
    view = null;
    expanded = false;
    $('[data-load-list]').innerHTML = '';
    onPick(id);
    renderFleet();
    renderHead();
    renderMetrics();
    renderApps(true);
    clearTimeout(timer);
    poll();
  }

  const pickedMachine = () => fleet?.machines?.find(m => m.id === picked) || null;

  function renderFleet() {
    const strip = $('[data-load-fleet]');
    const machines = fleet?.machines || [];
    strip.hidden = legacy || machines.length < 2;
    if (strip.hidden) return;
    const now = Date.now() / 1000;
    // Tiles are kept by computer, so their bars ease.
    const existing = new Map([...strip.children].map(el => [el.dataset.loadPick, el]));
    machines.forEach((m, index) => {
      const fresh = document.createElement('div');
      fresh.innerHTML = tileHTML(m, m.id === picked, historyOf(m.id).cpu, now);
      const next = fresh.firstElementChild;
      let tile = existing.get(m.id);
      existing.delete(m.id);
      if (tile && tile.querySelectorAll('.lf-cell').length === next.querySelectorAll('.lf-cell').length && tile.classList.contains('is-off') === next.classList.contains('is-off')) {
        tile.className = next.className;
        tile.setAttribute('aria-selected', next.getAttribute('aria-selected'));
        tile.querySelector('.lf-head').innerHTML = next.querySelector('.lf-head').innerHTML;
        tile.querySelector('.lf-spark').innerHTML = next.querySelector('.lf-spark').innerHTML;
        const cells = tile.querySelectorAll('.lf-cell'), nextCells = next.querySelectorAll('.lf-cell');
        cells.forEach((cell, i) => {
          cell.className = nextCells[i].className;
          cell.querySelector('b').innerHTML = nextCells[i].querySelector('b').innerHTML;
          cell.querySelector('s').style.width = nextCells[i].querySelector('s').style.width;
        });
        const off = tile.querySelector('.lf-off'), nextOff = next.querySelector('.lf-off');
        if (off && nextOff) { off.textContent = nextOff.textContent; off.title = nextOff.title; }
      } else {
        tile?.remove();
        tile = next;
      }
      if (strip.children[index] !== tile) strip.insertBefore(tile, strip.children[index] || null);
    });
    for (const el of existing.values()) el.remove();
  }

  function renderMetrics() {
    const history = historyOf(legacy ? 'legacy' : picked);
    for (const m of METRICS) {
      const card = root.querySelector(`[data-metric="${m.id}"]`);
      const v = value(view, m.id);
      const known = Number.isFinite(v);
      card.className = `load-metric is-${known ? level(v) : 'unknown'}`;
      const out = card.querySelector('.load-metric-value');
      out.innerHTML = known ? `${Math.round(v)}<small>%</small>` : '–';
      if (known) out.setAttribute('aria-valuenow', String(Math.round(v)));
      else out.removeAttribute('aria-valuenow');
      card.querySelector('.load-metric-detail').textContent = known ? detail(view, m.id) : (view?.available ? 'No reading' : '');
      card.querySelector('.ring-arc').style.strokeDasharray = `${known ? Math.max(0, Math.min(100, v)) : 0} 100`;
      const { line, area } = sparkPath(history[m.id]);
      card.querySelector('.load-spark-line').setAttribute('d', line);
      card.querySelector('.load-spark-area').setAttribute('d', area);
    }
  }

  function renderApps(fromClick = false) {
    const list = $('[data-load-list]');
    const note = $('[data-load-apps-note]');
    const gpuButton = root.querySelector('[data-load-sort="gpu"]');
    const gpuApps = !!view?.gpu_apps;
    gpuButton.disabled = !gpuApps;
    gpuButton.title = gpuApps ? '' : `${titleOf()} does not report graphics use per app`;
    if (sort === 'gpu' && !gpuApps) {
      sort = 'cpu';
      root.querySelectorAll('[data-load-sort]').forEach(b => { b.classList.toggle('active', b.dataset.loadSort === 'cpu'); b.setAttribute('aria-checked', String(b.dataset.loadSort === 'cpu')); });
    }
    const ranked = view?.available ? rank(view, sort) : [];
    note.textContent = !view?.available ? ''
      : view.reason === 'pending' ? `Asking ${titleOf()} for its apps…`
      : view.apps_unavailable ? 'Could not list the apps this time; trying again.'
      : ranked.length === 0 ? 'No apps to show yet.'
      : `${view.processes} processes running${view.remote ? ` on ${titleOf()}` : ''}`;
    const shown = expanded ? ranked : ranked.slice(0, ROWS);
    const more = $('[data-load-more]');
    more.hidden = ranked.length <= ROWS;
    more.textContent = expanded ? 'Show fewer' : `Show ${ranked.length - ROWS} more`;
    // Rows are kept by app and moved, so their bars ease to new values.
    const existing = new Map([...list.children].map(li => [li.dataset.app, li]));
    const keep = new Set();
    const top = Math.max(1, ...shown.map(r => r.bar));
    shown.forEach((row, index) => {
      const name = row.app.name;
      keep.add(name);
      let li = existing.get(name);
      if (!li) {
        li = document.createElement('li');
        li.className = 'load-app';
        li.dataset.app = name;
        li.innerHTML = `<span class="load-app-mark" aria-hidden="true"></span>
          <span class="load-app-main"><span class="load-app-name"></span><span class="load-app-meta"></span></span>
          <span class="load-app-bar" aria-hidden="true"><i></i></span>
          <span class="load-app-value"></span>`;
        li.querySelector('.load-app-mark').textContent = monogram(name);
        li.querySelector('.load-app-name').textContent = name;
        li.querySelector('.load-app-bar i').style.width = '0%';
      }
      li.querySelector('.load-app-meta').textContent = metaText(row.app, sort);
      li.querySelector('.load-app-value').textContent = row.text;
      // Bars are drawn against the leader, so small shares stay readable;
      // the value says the share itself.
      const width = Math.max(row.bar > 0 ? 1.5 : 0, (100 * row.bar) / top);
      li.style.setProperty('--app-tone', `var(--load-${level(row.bar)})`);
      li.setAttribute('aria-label', `${name}: ${row.text}, ${metaText(row.app, sort)}`);
      if (list.children[index] !== li) list.insertBefore(li, list.children[index] || null);
      requestAnimationFrame(() => { li.querySelector('.load-app-bar i').style.width = `${width}%`; });
    });
    for (const [name, li] of existing) if (!keep.has(name)) li.remove();
    if (fromClick) list.scrollTop = 0;
  }

  // titleOf names the computer shown.
  function titleOf() {
    const m = pickedMachine();
    if (m) return nameOf(m);
    return view?.remote ? (view.machine || 'Host') : (view?.machine || 'This computer');
  }

  function renderHead() {
    const m = pickedMachine();
    const name = titleOf();
    $('[data-load-machine]').textContent = name;
    const chip = $('[data-load-host]');
    const tag = m ? tagOf(m) : view?.remote ? 'host' : '';
    chip.hidden = !tag;
    chip.textContent = tag;
    const status = $('[data-load-status]');
    const off = $('[data-load-off]');
    const available = m ? m.available : view?.available;
    root.classList.toggle('is-offline', !available);
    if (!view && !m) { status.textContent = failures ? 'Not reachable' : 'Connecting…'; off.hidden = true; return; }
    if (available) {
      status.textContent = m ? (m.id === 'self' ? 'Live' : `Live from ${name}`) : view.remote ? `Live from ${name}` : 'Live';
      off.hidden = true;
      return;
    }
    status.textContent = 'No reading';
    off.hidden = false;
    const reason = m ? m.reason : view.reason;
    off.textContent = reason === 'unreachable' ? `Can't reach ${name} right now. Readings return when it answers.`
      : reason === 'update' ? `Update ${name} to see what is using it.`
      : m && (reason === 'offline' || reason === 'waiting') ? `${offTip(m)} Its readings return when it sends them again.`
      : 'Load readings are not available on this computer.';
  }

  // record adds a step to every computer's history: the history is two
  // minutes of time, one slot per two-second step; steps with no reading
  // (a failure, a hidden tab, a slow answer) are gaps, and after a gap
  // longer than the history it starts again.
  function record(readings) {
    const now = Date.now();
    // A late answer is not a missed step; two steps with none is.
    const missed = lastAt ? Math.max(0, Math.floor((now - lastAt) / POLL_MS) - 1) : 0;
    lastAt = now;
    const ids = new Set([...histories.keys(), ...readings.keys()]);
    for (const id of ids) {
      const history = historyOf(id);
      const reading = readings.get(id);
      for (const m of METRICS) {
        if (missed >= HISTORY) history[m.id] = [];
        else for (let i = 0; i < missed; i++) history[m.id].push(NaN);
        history[m.id].push(reading ? value(reading, m.id) : NaN);
        history[m.id].splice(0, Math.max(0, history[m.id].length - HISTORY));
      }
    }
  }

  async function readFleet() {
    if (legacy) return null;
    try {
      return await api('/api/system/fleet');
    } catch (error) {
      if (error?.status === 404) legacy = true;
      if (legacy) return null;
      throw error;
    }
  }

  async function poll() {
    if (!active || inFlight) return;
    inFlight = true;
    const startedAt = Date.now();
    try {
      const nextFleet = await readFleet();
      if (!active) return;
      if (nextFleet) {
        fleet = nextFleet;
        const before = picked;
        picked = pickFrom(fleet, wanted || picked);
        if (before !== picked) view = null;
        const asked = picked;
        const apps = await api(`/api/system/fleet/apps?id=${encodeURIComponent(asked)}`).catch(() => null);
        if (!active) return;
        if (asked === picked) view = apps || view;
        record(new Map(fleet.machines.map(m => [m.id, m.available ? m : null])));
      } else {
        // An older Switcher: one computer, the one doing the work.
        const next = await api('/api/system/apps');
        if (!active) return;
        // Another computer's history is not this one's.
        const id = `${next.remote ? 'host' : 'here'}:${next.machine}`;
        if (id !== machine) {
          machine = id;
          histories.delete('legacy');
        }
        view = next;
        record(new Map([['legacy', view]]));
      }
      failures = 0;
    } catch {
      if (!active) return;
      failures++;
      record(new Map());
      if (failures > 2) { view = null; fleet = null; }
    } finally {
      inFlight = false;
    }
    if (!active || document.hidden) return;
    renderFleet();
    renderHead();
    renderMetrics();
    renderApps();
    clearTimeout(timer);
    // Every two seconds from the start of this reading, so a slow answer
    // does not stretch the steps.
    timer = setTimeout(poll, failures ? Math.min(POLL_MS * 2 ** failures, 15000) : Math.max(0, POLL_MS - (Date.now() - startedAt)));
  }

  function setActive(on) {
    if (on === active) return;
    active = on;
    clearTimeout(timer);
    if (on) {
      onVisible();
      poll();
    }
  }

  // A hidden tab stops reading; showing it again picks up at once.
  document.addEventListener('visibilitychange', () => {
    if (!active) return;
    clearTimeout(timer);
    if (!document.hidden) poll();
  });

  // reset forgets every reading, as on logout.
  function reset() {
    setActive(false);
    view = null;
    machine = null;
    fleet = null;
    legacy = false;
    picked = null;
    wanted = null;
    lastAt = 0;
    failures = 0;
    histories.clear();
    root.innerHTML = shellHTML();
    bindControls();
  }

  // show asks for a computer by id, as a link to #load/<id> does.
  function show(id) {
    wanted = id || null;
    if (fleet && id) pick(pickFrom(fleet, id));
  }

  return { setActive, reset, show, get active() { return active; } };
}
