// Settings navigation and the small illustrations that explain each section.
// Pure markup: app.js wires the controls.
import { switcherMark } from './brand.js';

const icon = body => `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">${body}</svg>`;

export const ICONS = {
  sliders: icon('<path d="M4 7h10M18 7h2M4 17h4M12 17h8"/><circle cx="16" cy="7" r="2.2"/><circle cx="10" cy="17" r="2.2"/>'),
  desktop: icon('<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/><path d="M12 7.2v5.6M9.6 8.6l4.8 2.8M14.4 8.6l-4.8 2.8"/>'),
  phone: icon('<rect x="6.5" y="2.5" width="11" height="19" rx="2.6"/><path d="M10.5 18.5h3"/>'),
  macs: icon('<rect x="2.5" y="5" width="9" height="7" rx="1.4"/><path d="M1.5 15h11"/><rect x="12.5" y="9" width="9" height="7" rx="1.4"/><path d="M11.5 19h11"/>'),
  terminal: icon('<rect x="3" y="4" width="18" height="16" rx="2.5"/><path d="M7 10l3 2.5L7 15M12.5 15H17"/>'),
  lock: icon('<rect x="5" y="10.5" width="14" height="10" rx="2.2"/><path d="M8.5 10.5V8a3.5 3.5 0 0 1 7 0v2.5"/><path d="M12 14.5v2.5"/>'),
  shield: icon('<path d="M12 3l7 3v5.5c0 4.3-2.9 7.7-7 9.5-4.1-1.8-7-5.2-7-9.5V6z"/><path d="M9 12l2.2 2.2L15.5 10"/>'),
  globe: icon('<circle cx="12" cy="12" r="8.5"/><path d="M3.5 12h17M12 3.5c2.4 2.6 3.5 5.5 3.5 8.5s-1.1 5.9-3.5 8.5c-2.4-2.6-3.5-5.5-3.5-8.5s1.1-5.9 3.5-8.5z"/>'),
  eye: icon('<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z"/><circle cx="12" cy="12" r="2.8"/><path d="M4 20L20 4"/>'),
  key: icon('<circle cx="8" cy="15" r="4"/><path d="M11 12l8.5-8.5M16 7l2.5 2.5M14 9l2 2"/>'),
  empty: icon('<circle cx="12" cy="12" r="8.5"/><path d="M8 12h8"/>'),
  bolt: icon('<path d="M13 2.5L5 13.5h6.5L10.5 21.5 19 10h-6.5z"/>'),
  pass: icon('<path d="M4 12h12M12 6l6 6-6 6"/>'),
  check: icon('<path d="M5 12.5l4.5 4.5L19 7.5"/>'),
  pause: icon('<path d="M9 6v12M15 6v12"/>'),
  calendar: icon('<rect x="3.5" y="5" width="17" height="15.5" rx="2.5"/><path d="M8 3v4M16 3v4M3.5 10h17"/>'),
  antigravity: icon('<path d="M4.5 19.5C7 15 9 6 12 4.5c3 1.5 5 10.5 7.5 15"/><path d="M8.6 13.5c1.2-.9 2.3-1.3 3.4-1.3s2.2.4 3.4 1.3"/>'),
  clock: icon('<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5V12l3 2"/>'),
  swap: icon('<path d="M4 8h13l-3.5-3.5M20 16H7l3.5 3.5"/>'),
  bell: icon('<path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9"/><path d="M13.7 21a2 2 0 0 1-3.4 0"/>'),
};

// tone tints each section's header glow and hero; group heads the nav.
export const SECTIONS = [
  { id: 'general', group: 'App', title: 'General', sub: 'Theme, account layout, startup and the menu bar.', tile: 'slate', icon: 'sliders', tone: '#8d97a8' },
  { id: 'switching', group: 'App', title: 'Switching', sub: 'Automatic failover, banked resets, usage reserves and Claude Code.', tile: 'brand', icon: 'swap', tone: '#43dc8d' },
  { id: 'desktop', group: 'Connect', title: 'Claude Desktop', sub: 'An account per Desktop conversation.', tile: 'clay', icon: 'desktop', tone: '#e8916f' },
  { id: 'sharing', group: 'Connect', title: 'Share between Macs', sub: 'One Mac keeps the accounts; your other Macs use them.', tile: 'blue', icon: 'macs', tone: '#55a0ff' },
  { id: 'phone', group: 'Connect', title: 'Phone', sub: 'Usage, credits, limits, every computer\'s load, switching and banked resets in your pocket.', tile: 'teal', icon: 'phone', tone: '#34c9a6' },
  { id: 'antigravity', group: 'Connect', title: 'Antigravity', sub: 'Where its quota comes from, and its Claude & GPT rows.', tile: 'ink', icon: 'antigravity', tone: '#a7a2f2' },
  { id: 'tools', group: 'System', title: 'Command line & tools', sub: 'The switcher command, the skill for AI agents, CLI setup and the T3 Code hub.', tile: 'graphite', icon: 'terminal', tone: '#7d8696' },
  { id: 'security', group: 'System', title: 'Privacy & security', sub: 'Who can reach this Switcher, and with what.', tile: 'indigo', icon: 'lock', tone: '#8582f5' },
  { id: 'about', group: 'System', title: 'About', sub: 'Version, updates and links.', tile: 'app', icon: 'app', tone: '#43dc8d' },
];

// antigravityLogo is Antigravity's arch in its own colours. A filter-free
// copy (the dashboard's has blur filters), with a fresh gradient id each
// time so several on one page never share one.
let agLogoCount = 0;
export function antigravityLogo() {
  const id = `ag-logo-${++agLogoCount}`;
  return `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><defs><linearGradient id="${id}" x1="12" y1="1" x2="12" y2="23" gradientUnits="userSpaceOnUse"><stop offset="0" stop-color="#FC413D"/><stop offset=".16" stop-color="#FFB000"/><stop offset=".3" stop-color="#00B95C"/><stop offset=".5" stop-color="#3186FF"/><stop offset="1" stop-color="#3186FF"/></linearGradient></defs><path d="M21.751 22.607c1.34 1.005 3.35.335 1.508-1.508C17.73 15.74 18.904 1 12.037 1 5.17 1 6.342 15.74.815 21.1c-2.01 2.009.167 2.511 1.507 1.506 5.192-3.517 4.857-9.714 9.715-9.714 4.857 0 4.522 6.197 9.714 9.715z" fill="url(#${id})"/></svg>`;
}

export function sectionTile(section, size = 'small') {
  if (section.icon === 'antigravity') return `<span class="set-tile tile-${section.tile} is-${size}">${antigravityLogo()}</span>`;
  if (section.icon === 'app') return `<span class="set-tile tile-app is-${size}">${switcherMark({ tile: true, size: size === 'large' ? 44 : 26 })}</span>`;
  const glyph = section.icon === 'mark' ? switcherMark({ size: size === 'large' ? 28 : 17 }) : ICONS[section.icon];
  return `<span class="set-tile tile-${section.tile} is-${size}">${glyph}</span>`;
}

// navHTML lists the sections under their groups. The glider is the sliding
// highlight behind the current item; app.js moves it.
export function navHTML(current) {
  let group = '';
  return `<nav class="set-nav" aria-label="Settings sections">
    <span class="set-nav-glider" aria-hidden="true"></span>
    ${SECTIONS.map(s => {
      const head = s.group !== group ? `<span class="set-nav-group">${s.group}</span>` : '';
      group = s.group;
      return `${head}<button type="button" class="set-nav-item" data-section="${s.id}" ${s.id === current ? 'aria-current="page"' : ''}>
      ${sectionTile(s)}<span>${s.title}</span></button>`;
    }).join('')}
  </nav>`;
}

export function sectionHeadHTML(section, extra = '') {
  return `<header class="set-head"><span class="set-head-tile">${sectionTile(section, 'large')}</span>
    <div><h2 id="set-title-${section.id}">${section.title}</h2><p>${section.sub}</p></div>${extra}</header>`;
}

// accountLayout maps the two stored flags to the three layouts.
export function accountLayout(state) {
  if (state?.merge_accounts) return 'merged';
  return state?.compact_accounts ? 'compact' : 'expanded';
}

export const LAYOUTS = {
  expanded: { compact_accounts: false, merge_accounts: false },
  compact: { compact_accounts: true, merge_accounts: false },
  merged: { compact_accounts: false, merge_accounts: true },
};

export function layoutChooserHTML(layout) {
  const bars = n => Array.from({ length: n }, (_, i) => `<i style="--w:${[78, 52, 64][i % 3]}%"></i>`).join('');
  const options = [
    { id: 'expanded', title: 'Expanded', sub: 'One account per card, every window in full', art: `<div class="lay-card">${bars(3)}</div>` },
    { id: 'compact', title: 'Side by side', sub: 'Compact cards next to each other', art: `<div class="lay-pair"><div class="lay-card">${bars(2)}</div><div class="lay-card">${bars(2)}</div></div>` },
    { id: 'merged', title: 'Merged', sub: 'One card per window, every account in it', art: `<div class="lay-card lay-merged">${[0, 1, 2].map(i => `<b><i style="--w:${[70, 45, 58][i]}%"></i><i style="--w:${[30, 62, 20][i]}%"></i></b>`).join('')}</div>` },
  ];
  return `<div class="lay-options" role="radiogroup" aria-label="Account layout">
    ${options.map(o => `<button type="button" class="lay-option" role="radio" aria-checked="${o.id === layout}" data-account-layout="${o.id}">
      <span class="lay-art" aria-hidden="true">${o.art}</span>
      <span class="lay-text"><strong>${o.title}</strong><span>${o.sub}</span></span>
    </button>`).join('')}
  </div>`;
}

// menuPreviewHTML sketches the menu bar dropdown with or without usage bars,
// and shows a gentle reset-alert toast when reset notifications are enabled.
export function menuPreviewHTML(bars, alerts = false) {
  const row = (label, left) => `<div class="mp-row"><span class="mp-label">${label}</span><span class="mp-bar"><i style="--w:${left}%"></i></span><span class="mp-left">${left}% left</span></div>`;
  return `<div class="menu-preview ${bars ? '' : 'no-bars'} ${alerts ? 'has-alerts' : ''}" aria-hidden="true">
    <div class="mp-strip"><span class="mp-icon">${switcherMark({ mono: true, size: 13 })}</span><span>9:41</span></div>
    <div class="mp-alert">${ICONS.bell}<span>Weekly quota reset · 100%</span></div>
    <div class="mp-menu">
      <div class="mp-account"><span class="mp-email"></span><b>Ultra</b></div>
      ${row('Weekly', 66)}${row('Fable', 39)}
    </div>
  </div>`;
}

// ladderHTML shows what happens, in order, when the active account runs out:
// a track with a request travelling along it, one stop per step.
export function ladderHTML(autoReset) {
  const steps = [
    { icon: ICONS.empty, title: 'Hits limit', sub: 'Out, or at its reserve' },
    { icon: switcherMark({ size: 20, id: 'ladder-mark' }), title: 'Next paid account', sub: 'Most left wins', key: 'move' },
    { icon: ICONS.bolt, title: 'Banked reset', sub: 'Spends a banked reset', key: 'reset', off: !autoReset },
    { icon: ICONS.pass, title: 'Free, then stop', sub: 'Free account, or stop' },
  ];
  return `<ol class="ladder ${autoReset ? '' : 'skips-reset'}">${steps.map((s, i) => `<li class="ladder-step ${s.key ? `is-${s.key}` : ''} ${s.off ? 'is-off' : ''}" ${s.key === 'reset' ? 'data-ladder-reset' : ''} style="--i:${i}">
    <span class="ladder-icon">${s.icon}</span>
    <strong>${s.title}</strong><span>${s.sub}</span>
    ${s.key === 'reset' ? `<em class="ladder-state">${autoReset ? 'On' : 'Off'}</em>` : ''}
  </li>`).join('')}<li class="ladder-runner" aria-hidden="true"></li></ol>`;
}

// bankedResetsRulesHTML clearly separates how automatic banked resets behave
// for Codex (follows the global toggle, overridable per account) versus Claude
// (always opt-in per account, with separate weekly and Fable reset controls).
export function bankedResetsRulesHTML(autoReset, logos = {}) {
  // Each card plays its rule: a bar drains; with auto-spend on, a bolt
  // refills it, and off, it waits empty for the reset.
  const demo = (label, kind) => `<div class="br-demo ${kind}" aria-hidden="true">
      <span class="br-demo-label">${label}</span>
      <span class="br-demo-track"><span class="br-demo-fill"></span><span class="br-demo-bolt">${ICONS.bolt}</span><span class="br-demo-wait">${ICONS.clock}</span></span>
    </div>`;
  return `<div class="br-rules" data-banked-rules>
    <div class="br-rule ${autoReset ? 'is-on' : 'is-off'}" data-br-codex>
      <div class="br-rule-head">
        <span class="br-logo">${logos.codex || ICONS.bolt}</span>
        <strong>Codex</strong>
        <span class="br-badge" data-br-codex-badge>${autoReset ? 'Auto: On' : 'Auto: Off'}</span>
      </div>
      ${demo('Weekly', 'is-codex')}
      <p class="br-caption"><span class="br-when-on">Out of usage → a banked reset refills it</span><span class="br-when-off">Out of usage → waits for the reset</span></p>
    </div>
    <div class="br-rule is-manual">
      <div class="br-rule-head">
        <span class="br-logo is-claude">${logos.claude || ICONS.bolt}</span>
        <strong>Claude</strong>
        <span class="br-badge">Per account</span>
      </div>
      ${demo('Fable', 'is-fable')}
      ${demo('Weekly', 'is-weekly')}
      <p class="br-caption">Pick Fable, Weekly or both in an account’s <b>⋯</b> menu</p>
    </div>
  </div>`;
}

// reserveVisualHTML animates how a usage reserve protects part of an account's
// weekly quota (for web chats) and hands off automatically to another account.
export function reserveVisualHTML() {
  return `<div class="reserve-stage" aria-hidden="true">
    <div class="rv-card rv-from">
      <div class="rv-top">
        <span class="rv-name">Account A</span>
        <span class="rv-tag rv-tag-a"><i class="rv-t1">Active</i><i class="rv-t2">At limit</i></span>
      </div>
      <div class="rv-track">
        <span class="rv-reserve-zone"></span>
        <span class="rv-fill rv-fill-a"></span>
        <span class="rv-tick"></span>
      </div>
      <div class="rv-foot">
        <span class="rv-shield">${ICONS.shield} 10% kept for web chat</span>
      </div>
    </div>
    <div class="rv-bridge">
      <span class="rv-pulse"></span>
      <span class="rv-arrow">${ICONS.pass}</span>
      <span class="rv-bridge-label">Auto-switch</span>
    </div>
    <div class="rv-card rv-to">
      <div class="rv-top">
        <span class="rv-name">Account B</span>
        <span class="rv-tag rv-tag-b"><i class="rv-t1">Standby</i><i class="rv-t2">Active</i></span>
      </div>
      <div class="rv-track">
        <span class="rv-fill rv-fill-b"></span>
      </div>
      <div class="rv-foot">
        <span>84% left · takes over</span>
      </div>
    </div>
  </div>`;
}

// accountModesVisualHTML highlights per-account lifecycle controls (ending
// soon priority and inactive/parked accounts) in two scannable animated tiles.
export function accountModesVisualHTML() {
  // Ending soon: the account that ends first rises to the top of the list.
  // Inactive: an account dims and pauses, then wakes on Make active.
  const row = (cls, name, extra = '') => `<span class="am-row ${cls}"><i class="am-dot"></i><span class="am-name">${name}</span><span class="am-bar"><i></i></span>${extra}</span>`;
  return `<div class="set-modes-grid">
    <div class="set-mode-tile is-ending">
      <div class="set-mode-head">
        <span class="set-mode-icon">${ICONS.calendar}</span>
        <strong>Ending soon</strong>
        <span class="set-mode-pill">Used first</span>
      </div>
      <div class="am-stage am-ending" aria-hidden="true">
        ${row('am-a', 'Max')}
        ${row('am-b', 'Pro', '<span class="am-tag">ends in 3d</span>')}
      </div>
      <p>Set its end date: Switcher uses it first, so no paid day is wasted.</p>
    </div>
    <div class="set-mode-tile is-paused">
      <div class="set-mode-head">
        <span class="set-mode-icon">${ICONS.pause}</span>
        <strong>Inactive accounts</strong>
        <span class="set-mode-pill">Parked</span>
      </div>
      <div class="am-stage am-parking" aria-hidden="true">
        ${row('am-p', 'Plus', '<span class="am-wake">Make active</span>')}
      </div>
      <p>Never checked, used or shown until you click <b>Make active</b>.</p>
    </div>
  </div>`;
}

const escHTML = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);

// antigravityModeHTML explains Safe local (agy statusLine) vs Direct OAuth
// clearly, lets the user switch between them, and shows the local agy hook
// status.
export function antigravityModeHTML(agLocal = {}, oauthCount = 0, logo = '', hostName = '') {
  const mode = agLocal?.mode === 'oauth' ? 'oauth' : 'local';
  const safeOAuthCount = Math.max(0, Math.trunc(Number(oauthCount) || 0));
  const where = hostName ? `on ${escHTML(hostName)}` : 'on this machine';
  const enabled = agLocal?.enabled === true;
  const detected = agLocal?.detected_email || '';
  const hookInstalled = agLocal?.hook_installed === true;
  const customHook = agLocal?.existing_statusline === true;
  const lastSync = Number(agLocal?.updated_at) || 0;
  let syncText = '';
  if (lastSync > 0) {
    const mins = Math.max(0, Math.floor((Date.now() / 1000 - lastSync) / 60));
    syncText = mins < 1 ? 'Synced just now' : mins < 60 ? `Synced ${mins}m ago` : `Synced ${Math.floor(mins / 60)}h ago`;
  }
  const hookLabel = hookInstalled
    ? 'agy status line connected'
    : customHook
      ? 'Custom statusLine kept intact'
      : enabled
        ? 'Waiting for agy statusLine'
        : 'Not connected';
  const hookOK = hookInstalled || (enabled && lastSync > 0);
  const statusDetail = mode === 'local'
    ? `<div class="ag-status-box ${hookOK ? 'is-ok' : ''}">
        <div class="ag-status-info">
          <span class="ag-status-logo" aria-hidden="true">${antigravityLogo()}</span>
          <div>
            <strong>${detected ? `<span class="set-email" tabindex="0" title="Hover to show">${escHTML(detected)}</span>` : agLocal?.agy_installed ? `Antigravity CLI (agy) installed ${where}` : `Antigravity CLI (agy) not detected ${where}`}</strong>
            <span class="dim">${escHTML(hookLabel)}${syncText ? ` · ${escHTML(syncText)}` : ''}</span>
          </div>
        </div>
        <div class="ag-status-actions">
          <button type="button" class="${enabled ? 'ag-btn-secondary' : 'ag-btn-primary'}" data-ag-local-toggle="${enabled ? 'off' : 'on'}">${enabled ? 'Disconnect' : 'Enable local agy'}</button>
        </div>
      </div>`
    : `<div class="ag-status-box is-warn">
        <div class="ag-status-info">
          <span class="ag-status-logo" aria-hidden="true">${logo || ICONS.key}</span>
          <div>
            <strong>Direct OAuth active</strong>
            <span class="dim">${safeOAuthCount > 0 ? `${safeOAuthCount} saved Antigravity account${safeOAuthCount === 1 ? '' : 's'}` : 'No Antigravity OAuth accounts added yet'} · polls Google directly</span>
          </div>
        </div>
      </div>`;
  const pausedNote = mode === 'local' && safeOAuthCount > 0
    ? `<p class="set-foot ag-paused-note">${ICONS.pause}<span>${safeOAuthCount} saved Direct OAuth account${safeOAuthCount === 1 ? ' is' : 's are'} paused: Switcher doesn’t refresh or poll ${safeOAuthCount === 1 ? 'it' : 'them'}.</span></p>`
    : '';
  const customNote = mode === 'local' && customHook
    ? `<p class="set-foot">Your existing <code>agy</code> <code>statusLine</code> command ${where} was preserved. To feed Switcher from it, pipe its stdin into <code>switcher antigravity-statusline</code>.</p>`
    : '';
  return `
    <div class="ag-mode-grid ag-mode-segmented" role="radiogroup" aria-label="Antigravity quota mode">
      <button type="button" class="ag-mode-option is-safe" role="radio" aria-checked="${mode === 'local'}" data-ag-mode="local">
        <span class="ag-mode-head">
          <span class="ag-mode-icon">${ICONS.shield}</span>
          <strong>Safe local</strong>
        </span>
        <span class="ag-mode-pill is-safe">Recommended · Zero OAuth</span>
        <span class="ag-flow is-safe" aria-hidden="true"><span class="ag-node">agy</span><span class="ag-wire"><i></i></span><span class="ag-node is-app">S</span><span class="ag-node is-google is-off">${ICONS.globe}</span></span>
        <span class="ag-mode-copy">Reads <code>agy</code> ${where}. Never calls Google.</span>
      </button>
      <button type="button" class="ag-mode-option is-oauth" role="radio" aria-checked="${mode === 'oauth'}" data-ag-mode="oauth">
        <span class="ag-mode-head">
          <span class="ag-mode-icon">${ICONS.key}</span>
          <strong>Direct OAuth</strong>
        </span>
        <span class="ag-mode-pill is-warn">ToS risk · Multi-account</span>
        <span class="ag-flow is-oauth" aria-hidden="true"><span class="ag-node is-app">S</span><span class="ag-wire is-both"><i></i></span><span class="ag-node is-google">${ICONS.globe}</span></span>
        <span class="ag-mode-copy">Several accounts, polled through Google.</span>
      </button>
    </div>
    <details class="ag-mode-details">
      <summary>How the two modes differ</summary>
      <div class="ag-mode-detail-grid">
        <p><b>Safe local</b> reads quota from <code>agy</code>’s own <code>statusLine</code> and refreshes it with the official <code>agy</code> CLI every few minutes. Switcher never stores Google tokens or calls Google. It shows only the account signed in to <code>agy</code> ${where}.</p>
        <p><b>Direct OAuth</b> signs in with Antigravity’s OAuth client and polls Google for quota, so you can track several accounts and switch between them. Unofficial clients and background polling go against Google’s terms and have led to account bans: opt in only if you accept that risk.</p>
      </div>
    </details>
    ${statusDetail}
    ${customNote}
    ${pausedNote}`;
}

// securityHeroHTML summarizes who can reach this Switcher. Browsers on
// another device get a reduced status and no summary.
export function securityHeroHTML(status, sharing = false) {
  if (!('lan_active' in status)) return '';
  const lan = !!status.lan_active;
  const password = !!status.auth_enabled;
  const reach = lan ? { icon: ICONS.globe, title: 'Your network', sub: 'The dashboard is on the LAN, over TLS' }
    : sharing ? { icon: ICONS.shield, title: 'This Mac and paired Macs', sub: 'Sharing accepts only Macs you paired' }
      : { icon: ICONS.shield, title: 'This Mac only', sub: 'The dashboard listens on localhost' };
  const tiles = [
    { ...reach, ok: !lan || password },
    { icon: ICONS.lock, title: password ? 'Password on' : 'No password', sub: password ? `${status.sessions || 0} signed-in browser${status.sessions === 1 ? '' : 's'}` : 'Fine while only this Mac reaches the dashboard', ok: password || !lan },
    { icon: ICONS.eye, title: 'Prompts stay private', sub: 'Switcher never inspects prompts', ok: true },
  ];
  return `<div class="sec-hero">${tiles.map(t => `<div class="sec-tile ${t.ok ? 'is-ok' : 'is-warn'}"><span class="sec-icon">${t.icon}</span><strong>${t.title}</strong><span>${t.sub}</span></div>`).join('')}</div>`;
}
