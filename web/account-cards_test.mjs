import test from 'node:test';
import assert from 'node:assert/strict';
import { accountHTML, stateHTML, resetAsk, endingNote, windowHTML, moneyShort } from './account-cards.js';

const now = 1_800_000_000;
const claude = {
  id: 'claude-a', provider: 'claude', email: 'a@example.com', plan: 'claude_max_20x',
  active: true, native_switch_available: true, native_active: false,
  usage: { windows: [{ label: 'Weekly', used_percent: 69, resets_at: now + 2 * 86400 + 8 * 3600 }] },
};

test('without a view the cards are the phone\'s: Claude Code\'s login for Claude, your Mac, bars', () => {
  const html = accountHTML(claude, now);
  assert.doesNotMatch(html, /is-active/, 'the proxy alone does not make a Claude account the one in use');
  assert.match(accountHTML({ ...claude, native_active: true }, now), /class="account is-active"/);
  assert.match(html, /class="lines"/);
  assert.match(stateHTML({ accounts: [] }, now), /Add them in Switcher on your Mac\./);
});

test('a view picks the account in use, the place in hints and the bars', () => {
  const view = { place: 'this computer', selected: a => a.native_switch_available ? a.native_active : a.active, bars: false };
  const html = accountHTML(claude, now, view);
  assert.doesNotMatch(html, /is-active/);
  assert.match(html, /<button type="button" class="row-main" data-use="claude-a">/);
  assert.doesNotMatch(html, /also switches Claude Code/, 'no hint repeats what Use does');
  assert.match(html, /class="lines no-bars"/);
  assert.match(accountHTML({ ...claude, native_active: true }, now, view), /class="account is-active"/);
  assert.match(stateHTML({ accounts: [claude] }, now, view), /data-use="claude-a"/);
  assert.match(stateHTML({ accounts: [] }, now, view), /Add them in Switcher on this computer\./);
});

test('the menu bar\'s badges show as notes', () => {
  const relogin = accountHTML({ ...claude, health: { condition: 'needs_relogin' } }, now);
  assert.match(relogin, /<span class="note is-out">Sign in again<\/span>/);
  const stale = accountHTML({ ...claude, health: { condition: 'usage_stale' } }, now);
  assert.match(stale, /<span class="note">Usage stale<\/span>/);
  // With no numbers on screen there is nothing to call stale.
  assert.doesNotMatch(accountHTML({ ...claude, usage: { windows: [] }, health: { condition: 'usage_unavailable' } }, now), /Usage stale/);
  assert.doesNotMatch(accountHTML({ ...claude, health: { condition: 'usage_current' } }, now), /Sign in again|Usage stale/);
});

test('Claude\'s kinds of banked reset get a button each, and the question names the kind', () => {
  const a = { ...claude, reset_credits: { count: 3, next_id: '1-0011aabb-weekly', kinds: [
    { kind: 'Weekly reset', count: 1, next_id: '1-0011aabb-weekly' },
    { kind: 'Fable reset', count: 2, next_id: '2-0011aabb-fable', unusable: 'Usable once you reach a limit it refills' },
  ] } };
  const html = accountHTML(a, now);
  assert.match(html, /⚡ 3 banked/);
  assert.match(html, /title="1 × Weekly reset, 2 × Fable reset"/);
  assert.match(html, /data-credit="1-0011aabb-weekly"[^>]*>Use weekly reset · 1</);
  assert.match(html, /data-credit="2-0011aabb-fable"[^>]*title="Usable once you reach a limit it refills">Use Fable reset · 2</);
  const button = { dataset: { kind: 'Fable reset', credit: '2-0011aabb-fable', count: '2' } };
  const ask = resetAsk(a, button);
  assert.equal(ask.title, 'Use a Fable reset?');
  assert.equal(ask.credit, '2-0011aabb-fable');
  assert.match(ask.message, /^Usable once you reach a limit it refills\. a@example\.com has 2 left/);
});

test('a Codex account keeps its single banked reset button', () => {
  const a = { ...claude, provider: 'codex', reset_credits: { count: 2, next_id: 'credit-1' } };
  const html = accountHTML(a, now);
  assert.match(html, />Use banked reset</);
  const ask = resetAsk(a, { dataset: {} });
  assert.equal(ask.credit, 'credit-1');
  assert.equal(ask.title, 'Use a banked reset?');
});

test('an end date shows as a note with the days to go; a paid-through day without one', () => {
  const at = new Date(2026, 10, 22, 15).getTime() / 1000;
  assert.match(endingNote({ end_date: '2026-11-29', ending: true }, at), /<span class="note">Ends Nov 29 · in 7 days · used first<\/span>/);
  assert.match(endingNote({ end_date: '2026-11-24', ending: true }, at), /class="note is-out">Ends Nov 24 · in 2 days/);
  assert.match(endingNote({ end_date: '2026-11-22', ending: true }, at), />Ends today · used first</);
  assert.match(endingNote({ end_date: '2026-11-20' }, at), />Subscription ended Nov 20</);
  assert.equal(endingNote({ end_date: '"><img src=x>', ending: true }, at), '');
  assert.equal(endingNote({ end_date: '2026-02-30', ending: true }, at), '');
  assert.match(endingNote({ paid_through: new Date(2026, 11, 20).getTime() / 1000 }, at), />Paid through Dec 20</);
  assert.equal(endingNote({ paid_through: at - 60 }, at), '');
  assert.match(accountHTML({ ...claude, end_date: '2026-11-29', ending: true }, at), /Ends Nov 29/);
});

test('local_agy card renders as read-only without switch or limit controls', () => {
  const local = {
    id: 'antigravity-local', provider: 'antigravity', source: 'local_agy',
    email: 'agy@example.com', plan: 'google_ai_pro', active: true,
    usage: { windows: [{ label: 'Gemini weekly', used_percent: 30, resets_at: now + 3600 }] },
  };
  const html = accountHTML(local, now, { limits: true, selected: () => false });
  assert.match(html, /class="account is-active"/);
  assert.doesNotMatch(html, /Local via agy/);
  assert.doesNotMatch(html, /data-use=|data-limit=/);
});

test("Antigravity's Claude & GPT rows (C/G) show unless turned off", () => {
  const ag = {
    id: 'antigravity-a', provider: 'antigravity', email: 'g@example.com',
    usage: { windows: [
      { label: '5-hour', used_percent: 3 }, { label: 'Weekly', used_percent: 59 },
      { label: 'C/G 5-hour', used_percent: 0 }, { label: 'C/G weekly', used_percent: 50 },
    ] },
  };
  assert.match(stateHTML({ accounts: [ag] }, now), /C\/G weekly/);
  const hidden = stateHTML({ accounts: [ag], antigravity_other_models: false }, now);
  assert.doesNotMatch(hidden, /C\/G/);
  assert.match(hidden, /Weekly/);
});

test('money windows put the month\'s spend on the line', () => {
  const capped = windowHTML({ label: 'Monthly', used_percent: 84, spent: 8412.5, limit: 10000, currency: 'USD' }, 0);
  assert.match(capped, /16% left · \$8,413/);
  assert.match(capped, /title="\$8,412\.50 of \$10,000 this month"/);
  const open = windowHTML({ label: 'Monthly', used_percent: 0, spent: 12.5, currency: 'USD', uncapped: true }, 0);
  assert.match(open, /∞<\/span> \$12\.50 spent/);
  assert.match(open, /class="is-infinite" style="width:100%"/);
  assert.doesNotMatch(open, /% left/);
  assert.equal(moneyShort(0.22), '$0.22');
  assert.equal(moneyShort(300), '$300');
  assert.equal(moneyShort(undefined), '');
});

test('a prepaid balance is one more usage line: Codex credits, Claude usage credits in money', () => {
  const codex = { id: 'codex-a', provider: 'codex', email: 'c@example.com', active: true,
    usage: { windows: [{ label: 'Session', used_percent: 100, resets_at: now + 3600 }], credits: { balance: 58672.4, auto_reload: false } } };
  const html = accountHTML(codex, now);
  assert.match(html, /<span class="line-label">Credits:<\/span>/);
  assert.match(html, /<span class="line-value">58,672 left<\/span>/);
  assert.match(html, /<span class="line-reset">auto-reload off<\/span>/);
  assert.match(html, /class="bar is-blank"/, 'a balance with no cap has no bar to fill');
  const max = { ...claude, usage: { ...claude.usage, credits: { balance: 197.86, currency: 'USD', auto_reload: true, month_spent: 12.4, month_limit: 50 } } };
  const capped = accountHTML(max, now);
  assert.match(capped, /\$197\.86 left/);
  assert.match(capped, /<i style="width:75%"><\/i>/, 'the bar is what is left of the month\'s cap');
  assert.match(capped, /title="Credits: \$197\.86 · auto-reload on · \$12\.40 of \$50 this month"/);
  // Credits alone still show, instead of "No usage reported yet".
  assert.match(accountHTML({ ...codex, usage: { windows: [], credits: { unlimited: true } } }, now), /unlimited<\/span>/);
  assert.doesNotMatch(accountHTML(claude, now), /Credits:/);
});
