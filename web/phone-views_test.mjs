import test from 'node:test';
import assert from 'node:assert/strict';
import { tabsHTML, usageHTML, loadViewHTML, fleetLoadHTML, limitsViewHTML, updateHTML, chartHTML, tokens, money } from './phone-views.js';

const text = html => html.replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ').trim()
  .replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, '&');

const summary = {
  total_cost_usd: 1234.5, total_tokens: 12_900_000_000, sessions: 42, unpriced_share: 0,
  cache_savings_usd: 88.1,
  totals: { uncached_input_tokens: 1e6, cached_input_tokens: 9e9, cache_creation_tokens: 0, output_tokens: 3e6 },
  providers: [
    { provider: 'claude', sessions: 30, cost_usd: 1000, tokens: 9e9, cost_share: 0.81, token_share: 0.7 },
    { provider: 'codex', sessions: 12, cost_usd: 234.5, tokens: 3.9e9, cost_share: 0.19, token_share: 0.3 },
  ],
  models: [{ provider: 'claude', model: 'claude-fable-5-2', cost_usd: 900, tokens: 8e9 }, { provider: 'codex', model: 'gpt-x<b>', cost_usd: 0, tokens: 1, unpriced: true }],
  days: [{ day: '2026-11-01', providers: { claude: { cost_usd: 10, tokens: 5 } } }, { day: '2026-11-14', providers: { claude: { cost_usd: 30, tokens: 9 }, codex: { cost_usd: 5, tokens: 1 } } }],
  devices: [{ name: 'k12', host: true, cost_usd: 1000, tokens: 9e9 }, { name: 'MacBook <Air>', this: true, cost_usd: 234.5, tokens: 3.9e9 }],
};

test('the tabs mark the open one', () => {
  const html = tabsHTML('usage');
  assert.match(html, /data-tab="usage" aria-selected="true"/);
  assert.match(html, /data-tab="load" aria-selected="false"/);
});

test('numbers read the way the dashboard writes them', () => {
  assert.equal(tokens(12_900_000_000), '12.9B');
  assert.equal(tokens(580_000_000), '580M');
  assert.equal(tokens(62_900), '62.9K');
  assert.equal(tokens(1_000_000), '1M');
  assert.equal(tokens(512), '512');
  assert.equal(money(1234.5), '$1,234.50');
});

test('usage shows the total, each tool, each computer and the top models', () => {
  const html = usageHTML({ summary }, { days: 30, metric: 'cost' });
  const t = text(html);
  assert.match(t, /\$1,234\.50/);
  assert.match(t, /42 sessions · across 2 computers/);
  assert.match(t, /Claude Code \$1,000\.00/);
  assert.match(t, /By computer/);
  assert.match(t, /claude-fable-5-2/);
  assert.match(html, /data-days="30" class="is-on"/);
  assert.match(html, /data-metric="cost" class="is-on"/);
  // Names from other computers and models are text, never markup.
  assert.doesNotMatch(html, /<Air>|gpt-x<b>/);
  assert.match(html, /MacBook &lt;Air&gt;/);
  const byTokens = text(usageHTML({ summary }, { days: 30, metric: 'tokens' }));
  assert.match(byTokens, /12\.9B/);
});

test('usage says when it is still reading, or what went wrong', () => {
  assert.match(text(usageHTML({ scanning: true })), /Reading the coding tools' sessions/);
  assert.match(text(usageHTML(null)), /Loading usage/);
  assert.match(text(usageHTML({ error: 'Switcher <did> not answer' })), /Switcher <did> not answer/);
  assert.doesNotMatch(usageHTML({ error: '<img>' }), /<img>/);
});

test('the chart draws a bar per day and needs at least two days', () => {
  assert.equal(chartHTML(summary.days.slice(0, 1), true), '');
  const html = chartHTML(summary.days, true);
  assert.equal((html.match(/<rect /g) || []).length, 3);
  assert.match(text(html), /peak \$35\.00/);
  assert.match(text(html), /1 Nov 14 Nov/);
});

test('load shows the rings and the apps using the most processor', () => {
  const view = {
    available: true, machine: 'k12', cpu: 23, memory: 61, cores: 12, memory_used: 2 ** 33, memory_total: 2 ** 34, processes: 200,
    apps: [{ name: 'node', processes: 3, cpu: 12.5, memory: 2 ** 30 }, { name: '<evil>', processes: 1, cpu: 40, memory: 2 ** 20 }],
  };
  const html = loadViewHTML(view, 'k12');
  assert.match(html, /data-gauge="cpu"/);
  const t = text(html);
  assert.ok(t.indexOf('<evil>') < t.indexOf('node'), 'apps are ordered by processor');
  assert.match(t, /200 processes/);
  assert.doesNotMatch(html, /<evil>/);
  assert.match(text(loadViewHTML({ available: false, reason: 'unreachable', machine: 'k12', remote: true })), /Can't reach k12/);
  assert.match(text(loadViewHTML(null)), /Reading the load/);
});

test('the update bar names the new version and escapes it', () => {
  const html = updateHTML('1.34.0');
  assert.match(text(html), /Switcher 1\.34\.0 is ready/);
  assert.match(html, /id="update-page"/);
  assert.doesNotMatch(updateHTML('<x>'), /<x>/);
});

test('the phone has the dashboard\'s tabs: accounts, usage, limits and load', () => {
  assert.deepEqual([...tabsHTML('limits').matchAll(/data-tab="([a-z]+)"/g)].map(m => m[1]), ['accounts', 'usage', 'limits', 'load']);
  assert.match(tabsHTML('limits'), /data-tab="limits" aria-selected="true"/);
});

const now = 1_800_000_000;
const fleet = { auto: false, machines: [
  { id: 'self', machine: 'k12', role: 'host', platform: 'linux', available: true, cpu: 23, memory: 61, gpu: 0, cores: 16, memory_used: 2 ** 34, memory_total: 2 ** 36 },
  { id: 'a1b2c3d4', machine: 'MacBook <Air>', platform: 'darwin', available: true, cpu: 91, memory: 82 },
  { id: 'e5f6a7b8', machine: 'Mac mini', platform: 'darwin', available: false, reason: 'offline', seen_at: now - 7200 },
] };

test('load lists every computer to pick, then the picked one\'s rings and apps', () => {
  const html = fleetLoadHTML(fleet, 'a1b2c3d4', { available: true, cpu: 91, memory: 82, processes: 300, apps: [{ name: 'Chrome', cpu: 60, memory: 2 ** 31, processes: 20 }] }, now);
  assert.match(html, /data-machine="self" role="radio" aria-checked="false"/);
  assert.match(html, /class="fleet-row is-on" data-machine="a1b2c3d4" role="radio" aria-checked="true"/);
  assert.match(text(html), /k12 this · host 23% CPU 61% Memory 0% GPU/);
  assert.match(html, /is-strained"><b>91%<\/b>CPU/);
  assert.match(text(html), /Mac mini Offline · seen 2 h ago/);
  assert.match(text(html), /MacBook <Air>/);
  assert.doesNotMatch(html, /MacBook <Air>/, 'names are escaped');
  assert.match(html, /aria-label="Load on MacBook &lt;Air&gt;"/);
  assert.match(text(html), /Using the most processor 300 processes/);
  assert.match(text(html), /Chrome/);
  // While the host asks a paired computer for its apps.
  assert.match(text(fleetLoadHTML(fleet, 'a1b2c3d4', { reason: 'pending' }, now)), /Asking MacBook <Air> what is using it/);
  // An offline computer: why there is no reading, no apps.
  assert.doesNotMatch(fleetLoadHTML(fleet, 'e5f6a7b8', null, now), /Asking|Using the most/);
  // One computer: no list to pick from.
  assert.doesNotMatch(fleetLoadHTML({ machines: [fleet.machines[0]] }, 'self', { available: true, apps: [] }, now), /fleet-row/);
});

const report = {
  now, since: now - 7 * 86400, days: 7, burn_hours: 3, recording_since: now - 30 * 86400,
  pools: [
    { provider: 'codex', window: 'Weekly', accounts: 2, capacity: 200, remaining: 120, empty_now: 0, burn: { '3h': 2.5 },
      first_empty: { t: now + 3600 * 5, name: 'a@example.com' }, pool_empty: now + 86400 * 2, next_reset: { t: now + 3600, name: 'b@example.com', gain: 40 }, limit_hits: 1 },
    { provider: 'codex', window: 'Session', accounts: 2, capacity: 200, remaining: 200, empty_now: 0, burn: { '3h': 0 } },
  ],
  accounts: [
    { id: 'codex-a', provider: 'codex', name: 'a@example.com', active: true, limit_hits: 2,
      windows: [{ label: 'Weekly', used: 40, known: true, burn: 1.5, empty_in: 7200, resets_at: now + 86400 }] },
    { id: 'codex-gone', provider: 'codex', name: 'gone@example.com', removed: true, windows: [] },
  ],
  events: [{ t: now - 600, kind: 'switch', provider: 'codex', name: 'a@example.com', to_name: 'b@<example>.com' },
    { t: now - 7200, kind: 'limit', window: 'Weekly', name: 'b@example.com' }],
};

test('limits add up each provider\'s accounts and say when they run out', () => {
  const html = limitsViewHTML(report, { days: 7 });
  const t = text(html);
  assert.match(html, /data-limit-days="7" class="is-on"/);
  assert.match(t, /Codex 2 accounts/);
  assert.match(t, /Weekly 120% of 200% left/);
  assert.match(t, /Every account out in 2d/);
  assert.match(t, /First out in 5h a@example\.com/);
  assert.match(t, /Next reset \+40% in 1h b@example\.com/);
  assert.match(t, /Burn, last 3h 2\.5%\/h/);
  assert.match(t, /Session 200% of 200% left .*Not at this pace/);
  assert.match(t, /a@example\.com in use Weekly 60% left burn 1\.5%\/h · out in 2h · resets in 24h · 2 limits hit/);
  assert.doesNotMatch(t, /gone@example/, 'removed accounts are left out');
  assert.match(t, /Switched Codex 10m ago a@example\.com → b@<example>\.com/);
  assert.match(t, /Reached its Weekly limit 2h ago b@example\.com/);
  assert.doesNotMatch(html, /b@<example>/, 'names are escaped');
  assert.match(text(limitsViewHTML(null)), /Loading limits/);
  assert.match(text(limitsViewHTML({ error: 'Switcher did not answer' })), /Switcher did not answer/);
  assert.match(text(limitsViewHTML({ now, pools: [], accounts: [], events: [] })), /No usage readings yet/);
});
