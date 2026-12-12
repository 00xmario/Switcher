import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';
import { creditsBalance, creditsDetail } from './account-cards.js';

// The dashboard's credits rows, run from app.js itself.
const source = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
const pick = (from, to) => {
  const start = source.indexOf(from);
  const end = source.indexOf(to, start);
  assert.ok(start >= 0 && end > start, `${from} must remain findable`);
  return source.slice(start, end);
};
const context = vm.createContext({
  creditsBalance, creditsDetail,
  PROVIDER_BAR_COLORS: { codex: '#10a37f' },
  escapeHTML: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;'),
});
vm.runInContext(pick('function creditsRowHTML(', '\n// quota becomes a grid') +
  pick('function compactCreditsRowHTML(', '\nfunction compactAccountHTML(') +
  '\nthis.row = creditsRowHTML; this.compact = compactCreditsRowHTML; this.notes = creditNotes;', context);

test('a Codex balance is a Credits row with whether it reloads where a reset would be', () => {
  const html = context.row({ provider: 'codex', usage: { credits: { balance: 58672, auto_reload: false } } });
  assert.match(html, /data-quota-window="Credits"/);
  assert.match(html, /<strong>58,672<\/strong><span>credits<\/span>/);
  assert.match(html, /<span class="reset-badge">auto-reload off<\/span>/);
  assert.match(html, /<div class="win-bar"><\/div>/, 'no cap, no bar');
  assert.match(context.compact({ usage: { credits: { balance: 58672, auto_reload: false } } }), /58,672 <span>credits<\/span>[\s\S]*auto-reload off/);
});

test('Claude usage credits show the money left and the month\'s cap as a bar', () => {
  const account = { provider: 'claude', usage: { credits: { balance: 197.86, currency: 'USD', auto_reload: true, month_spent: 12.4, month_limit: 50 } } };
  const html = context.row(account);
  assert.match(html, /<strong>\$197\.86<\/strong><span>left<\/span>/);
  assert.match(html, /<small class="win-money">\$12\.40 of \$50 this month<\/small>/);
  assert.match(html, /aria-valuenow="75"/);
  assert.equal(context.notes(account), '$12.40 of $50 this month');
  assert.equal(context.row({ provider: 'claude', usage: {} }), '');
});

test('the merged view carries the balance as a badge', () => {
  const ctx = vm.createContext({ creditsBalance, creditsDetail, escapeHTML: s => String(s) });
  vm.runInContext(pick('function creditsBadgeHTML(', '\n// mergedAccountHTML') + '\nthis.badge = creditsBadgeHTML;', ctx);
  assert.match(ctx.badge({ usage: { credits: { balance: 58672, auto_reload: false } } }), />58,672 credits<\/span>/);
  assert.match(ctx.badge({ usage: { credits: { balance: 197.86, currency: 'USD' } } }), />\$197\.86 credits<\/span>/);
  assert.equal(ctx.badge({ usage: {} }), '');
});
