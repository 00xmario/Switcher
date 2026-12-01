import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';
import './app_flows_fixtures.mjs';

// Exercise the actual async state handler without a browser or extra deps.
const source = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
const start = source.indexOf('async function refreshState() {');
const end = source.indexOf('\nfunction statusOf(', start);
const settleStart = source.indexOf('function settleRechecks(accounts) {');
const settleEnd = source.indexOf('\nfunction healthText(', settleStart);
const healthStart = source.indexOf('function healthText(health) {', settleEnd);
const healthEnd = source.indexOf('\n// PROVIDER_BAR_COLORS', healthStart);
assert.ok(start >= 0 && end > start && settleStart >= 0 && settleEnd > settleStart &&
  healthStart >= 0 && healthEnd > healthStart,
  'state functions must remain findable');

const responses = [];
const pendingRechecks = new Map();
const accountStatusAnnouncer = { textContent: '' };
let renders = 0;
const context = vm.createContext({
  authState: { locked: false },
  data: null,
  lastRenderMinute: Math.floor(Date.now() / 60000),
  stateEpoch: 0,
  stateRequestId: 0,
  lastAppliedStateRequestId: 0,
  pendingRechecks,
  accountStatusAnnouncer,
  PROVIDER_NAMES: { fake: 'Fake' },
  api: () => new Promise(resolve => responses.push(resolve)),
  render: () => { renders++; },
  renderAddProviderMenu: () => {},
  resetFeedback: { observe: () => {} },
  toast: message => { throw new Error(message); },
});
vm.runInContext(source.slice(settleStart, settleEnd) + '\n' + source.slice(healthStart, healthEnd) +
  '\n' + source.slice(start, end) +
  '\nthis.refreshState = refreshState;', context);

const older = context.refreshState();
const newer = context.refreshState();
responses[1]({ value: 'new', accounts: [] });
await newer;
responses[0]({ value: 'old', accounts: [] });
await older;
assert.equal(context.data.value, 'new', 'late older GET must not replace newer state');
assert.equal(renders, 1);

pendingRechecks.set('a', { accepted: true });
const accountA = { id: 'a', provider: 'fake', email: 'a@example.com', health: { condition: 'usage_current' } };
context.data = { value: 'same', accounts: [accountA] };
const before = renders;
const same = context.refreshState();
responses[2]({ value: 'same', accounts: [accountA] });
await same;
assert.equal(pendingRechecks.has('a'), false, 'fast unchanged recheck must settle');
assert.equal(renders, before + 1, 'settled recheck must repaint even when JSON is unchanged');
assert.match(accountStatusAnnouncer.textContent, /Fake a@example.com: Usage current/);

const preRecheck = context.refreshState();
context.stateEpoch++;
pendingRechecks.set('a', { accepted: true });
const postRecheck = context.refreshState();
responses[3]({ value: 'old', accounts: [accountA] });
await preRecheck;
assert.equal(pendingRechecks.has('a'), true, 'pre-recheck response must not settle the new request');
responses[4]({ value: 'checking', accounts: [{ ...accountA, health: { condition: 'checking' } }] });
await postRecheck;
assert.equal(context.data.value, 'checking');
assert.equal(pendingRechecks.has('a'), true);

pendingRechecks.set('b', { accepted: true });
const both = context.refreshState();
responses[5]({ accounts: [accountA, {
  id: 'b', provider: 'fake', email: 'b@example.com', health: { condition: 'usage_unavailable' },
}] });
await both;
assert.match(accountStatusAnnouncer.textContent, /a@example.com.*b@example.com/,
  'simultaneous checks must announce both account outcomes');

pendingRechecks.set('removed', { accepted: true });
const afterDelete = context.refreshState();
responses[6]({ accounts: [accountA] });
await afterDelete;
assert.equal(pendingRechecks.has('removed'), false,
  'removing an account must discard its in-flight Recheck state');

const formatStart = source.indexOf('function resetTime(untilUnix, description = ');
const formatEnd = source.indexOf('\nfunction toast(', formatStart);
const limitStart = source.indexOf('// Usage limits: an account keeps');
const windowStart = source.indexOf('function windowHTML(win, providerID, limit = 0, label = win.label) {');
const windowEnd = source.indexOf('\nfunction accountHTML(', windowStart);
assert.ok(formatStart >= 0 && formatEnd > formatStart && limitStart >= 0 && windowStart > limitStart && windowEnd > windowStart);
const hover = vm.createContext({
  PROVIDER_NAMES: { fake: 'Fake' }, PROVIDER_BAR_COLORS: { fake: '#000' },
  fmtRemaining: seconds => seconds > Date.now() / 1000 ? '1h' : null,
  escapeHTML: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
  Date, Intl, Number, Math,
});
vm.runInContext(source.slice(formatStart, formatEnd) + '\n' + source.slice(limitStart, windowEnd) +
  '\nthis.windowHTML = windowHTML; this.windowsHTML = windowsHTML;', hover);
const reset = Math.floor(Date.now() / 1000) + 3600;
const markup = hover.windowHTML({ label: 'Session', used_percent: 20, resets_at: reset }, 'fake');
assert.match(markup, /<time class="reset-badge" datetime="\d{4}-\d\d-\d\dT[^\"]+Z" title="Provider-reported reset:/);
assert.equal(markup.match(/1h/g)?.length, 1, 'the time to the reset shows once');
assert.doesNotMatch(markup, /class="recover"|bar-name/, 'no repeated refill line or provider name in the bar');
for (const missing of [null, 0, reset - 7200]) {
  const html = hover.windowHTML({ label: 'Session', used_percent: 20, resets_at: missing }, 'fake');
  assert.doesNotMatch(html, /Provider-reported reset:|<time class="reset-badge"/);
  assert.doesNotMatch(html, /soon|a moment|\+20% in/);
}
assert.match(hover.windowHTML({ label: 'Session', used_percent: 100, resets_at: null }, 'fake'), /Reset time not reported/);
{
  // Antigravity with Claude & GPT quota: a Gemini column and a Claude & GPT
  // column, one row per window, never the menu bar's C/G shorthand.
  const ag = w => ({ label: w, used_percent: 30, resets_at: reset });
  const grid = hover.windowsHTML({ provider: 'antigravity', usage: { windows: [ag('5-hour'), ag('Weekly'), ag('C/G 5-hour'), ag('C/G weekly')] } });
  assert.match(grid, /quota-grid[\s\S]*>Gemini<[\s\S]*>Claude &amp; GPT<[\s\S]*qg-label">5-hour<[\s\S]*qg-label">Weekly</);
  assert.doesNotMatch(grid, />[^<]*C\/G/, "no visible C/G text");
  assert.equal(grid.match(/qg-label/g).length, 2, 'C/G weekly shares the Weekly row');
  const plain = hover.windowsHTML({ provider: 'antigravity', usage: { windows: [ag('5-hour'), ag('Weekly')] } });
  assert.doesNotMatch(plain, /quota-grid/, 'without Claude & GPT windows the rows stay a plain list');
}
assert.match(hover.windowHTML({ label: 'Session', used_percent: 100, resets_at: reset - 7200 }, 'fake'), /Reset time passed/);

const accountContext = vm.createContext({
  data: { active: { codex: 'active-id' } },
  pendingRechecks: new Map(),
  pendingActivations: new Set(),
  PLAN_NAMES: { pro: 'Pro 20x', prolite: 'Pro 5x', free: 'Free' },
  PROVIDER_NAMES: { codex: 'Codex', claude: 'Claude' },
  PROVIDER_BAR_COLORS: { codex: 'var(--bar-codex)' },
  resetTime: hover.resetTime || (() => null),
  unknownResetText: () => 'Reset time not reported',
  ADD_METHOD: { codex: 'browser', opencode: 'key' },
  LOGOS: { codex: '<svg aria-hidden="true"></svg>' },
  statusOf: account => ({ cls: account.id === 'active-id' ? 'active' : '', label: 'Idle' }),
  healthText: () => 'Usage current',
  escapeHTML: hover.escapeHTML,
  windowHTML: w => w.label,
  windowsHTML: account => account.usage.windows.map(w => w.label).join(''),
  fmtRemaining: seconds => seconds > Date.now() / 1000 ? '1h' : null,
});
vm.runInContext(source.slice(formatStart, formatEnd) + '\n' + source.slice(limitStart, windowStart) +
  source.slice(windowEnd, source.indexOf('\n// Update banner:', windowEnd)) +
  '\nthis.accountHTML = accountHTML; this.accountMenuHTML = accountMenuHTML; this.mergedWindowsHTML = mergedWindowsHTML; this.accountInitials = accountInitials; this.antigravityLocalEmptyHTML = antigravityLocalEmptyHTML;', accountContext);
const withoutCredit = accountContext.accountHTML({ id: 'active-id', provider: 'codex',
  email: 'active@example.com', plan: 'pro', health: { condition: 'usage_current' } });
const withCredit = accountContext.accountHTML({ id: 'banked-id', provider: 'codex',
  email: 'banked@example.com', plan: 'prolite', health: { condition: 'usage_current' },
  reset_credits: { count: 1 } });
assert.doesNotMatch(withoutCredit, /class="banked"|data-act="use-reset"/);
assert.match(withoutCredit, /class="account active"[\s\S]*class="identity-line"[\s\S]*class="email"/);
assert.doesNotMatch(withoutCredit, /account-badge/, "the edge marks the account in use, no pill");
assert.doesNotMatch(withoutCredit, /data-act="activate"/, 'active cards must not repeat Active in a disabled action');
assert.match(withCredit, /class="meta">[\s\S]*Pro 5x[\s\S]*<span class="banked"[^>]*>⚡ 1 banked<\/span>/);
assert.doesNotMatch(withCredit, /account-health/, 'current usage needs no status line');
{
  const fresh = accountContext.accountHTML({ id: 'fresh-id', provider: 'codex', email: 'f@example.test',
    health: { condition: 'usage_current', last_usage_success: Math.floor(Date.now() / 1000) - 180 } });
  assert.match(fresh, /data-act="recheck"[^>]*title="Updated 3m ago · Recheck usage"[\s\S]*<span class="recheck-age">3m ago<\/span>/,
    'the refresh button carries how old the usage is');
  const stale = accountContext.accountHTML({ id: 'stale-id', provider: 'codex', email: 's@example.test',
    health: { condition: 'needs_relogin' } });
  assert.match(stale, /class="account-health needs_relogin"/, 'a problem still gets its line');
  assert.doesNotMatch(stale, /recheck-age/);
}
assert.match(withCredit, /data-account-menu[^>]*aria-haspopup="menu"[^>]*aria-expanded="false"/);
assert.doesNotMatch(withCredit.match(/<div class="actions">([\s\S]*?)<\/div>/)?.[1] || '', /class="banked"|data-act="use-reset"|data-act="relogin"|data-act="delete"/);
const menu = accountContext.accountMenuHTML({ id: 'banked-id', provider: 'codex',
  reset_credits: { count: 1 } });
assert.match(menu, /role="menuitem" data-act="use-reset" data-account-id="banked-id"/);
assert.match(menu, /role="menuitem" data-act="relogin"/);
assert.match(menu, /role="menuitem" data-act="delete"/);
assert.doesNotMatch(accountContext.accountMenuHTML({ id: 'active-id', provider: 'codex' }), /use-reset/);
assert.doesNotMatch(accountContext.accountMenuHTML({ id: 'key-id', provider: 'opencode' }), /relogin/);
// A Mac using a host cannot remove the host's accounts: the menu says where
// they are removed instead.
accountContext.data.remote = { role: 'client', host: 'Studio & Mac' };
// An inactive account's menu makes it active again or removes it, nothing
// else; an active one's offers making it inactive.
const inactiveMenu = accountContext.accountMenuHTML({ id: 'gone-id', provider: 'claude', inactive: true });
assert.match(inactiveMenu, /data-act="inactive" data-mode="off"/);
assert.doesNotMatch(inactiveMenu, /data-act="(activate|relogin|auto-reset|fable-reset)"/);
assert.match(accountContext.accountMenuHTML({ id: 'active-id', provider: 'codex' }), /data-act="inactive" data-mode="on"/);
const clientMenu = accountContext.accountMenuHTML({ id: 'banked-id', provider: 'codex' });
assert.match(clientMenu, /data-act="relogin"/, 'paired client can relogin accounts kept on the host');
assert.doesNotMatch(clientMenu, /data-act="delete"/);
assert.match(clientMenu, /<p class="menu-note">To remove this account, use Switcher on Studio &amp; Mac<\/p>/);
delete accountContext.data.remote;

const compactCard = accountContext.compactAccountHTML({
  id: 'banked-id', provider: 'codex', email: 'banked@example.com', plan: 'prolite',
  health: { condition: 'usage_current' }, reset_credits: { count: 2, expires_at: [reset, reset + 86400] },
  usage: { available: true, windows: [
    { label: 'Weekly', used_percent: 25, resets_at: reset },
    { label: 'Session', used_percent: 100, resets_at: null },
  ] },
});
assert.match(compactCard, /class="compact-card-head"/);
assert.match(compactCard, /Plan<\/span><strong>Pro 5x<\/strong>/);
assert.match(compactCard, /⚡ 2 banked/);
assert.equal((compactCard.match(/class="compact-window"/g) || []).length, 2);
assert.match(compactCard, /Weekly[\s\S]*75% <span>left<\/span>[\s\S]*<time datetime="[^"]+" title="Provider-reported reset:/);
assert.match(compactCard, /Session[\s\S]*0% <span>left<\/span>/);
assert.match(compactCard, /Reset time not reported/);
assert.match(compactCard, /aria-valuenow="75"/);
assert.match(compactCard, /data-act="recheck"[\s\S]*Refresh quota[\s\S]*data-act="activate"/);
assert.match(compactCard, /data-account-menu/);
assert.equal((compactCard.match(/class="compact-credit"/g) || []).length, 2);
assert.match(compactCard, /Banked reset expiry[\s\S]*Reset 1[\s\S]*title="Banked reset expires:/);
const activeCompact = accountContext.compactAccountHTML({ id: 'active-id', provider: 'codex', email: 'active@example.com', plan: 'pro' });
assert.match(activeCompact, /class="account compact-card active"[\s\S]*class="identity-line"[\s\S]*class="email"/);
assert.doesNotMatch(activeCompact, /account-badge/);
assert.doesNotMatch(activeCompact, /data-act="activate"/);
const freeAccount = { id: 'free-id', provider: 'codex', email: 'free@example.test', plan: 'free',
  health: { condition: 'usage_current' }, usage: { available: true, windows: [
    { label: 'Monthly', used_percent: 0, resets_at: reset },
  ] } };
for (const html of [accountContext.accountHTML(freeAccount), accountContext.compactAccountHTML(freeAccount)]) {
  assert.match(html, />Free</);
  assert.match(html, /Monthly/);
  assert.doesNotMatch(html, /Pro 20x|Pro 5x/);
}
const nativeNotSelected = accountContext.compactAccountHTML({ id: 'active-id', provider: 'claude', email: 'fixture@example.test', native_switch_available: true, native_active: false });
assert.match(nativeNotSelected, /Use in Claude Code/);
assert.doesNotMatch(nativeNotSelected, /account-badge active-status/);
const nativeSelected = accountContext.compactAccountHTML({ id: 'native-claude', provider: 'claude', email: 'fixture@example.test', native_switch_available: true, native_active: true });
assert.doesNotMatch(nativeSelected, /account-badge|In Claude Code/, 'the card edge marks the account in use; no pill repeats it');
assert.doesNotMatch(nativeSelected, /data-act="activate"/);
accountContext.pendingActivations.add('switching-claude');
const switchingClaude = { id: 'switching-claude', provider: 'claude', email: 'fixture@example.test', native_switch_available: true, native_active: false };
for (const html of [accountContext.accountHTML(switchingClaude), accountContext.compactAccountHTML(switchingClaude), accountContext.accountMenuHTML(switchingClaude)]) {
  assert.match(html, /data-act="activate"[^>]*disabled aria-busy="true"[^>]*>Switching…/,
    'replacement card and menu controls must retain the pending activation');
}
accountContext.pendingActivations.clear();
accountContext.data.active.claude = 'proxy-claude';
const proxyClaude = { id: 'proxy-claude', provider: 'claude', email: 'proxy@example.test', native_switch_available: true, native_active: false };
const nativeClaude = { ...proxyClaude, id: 'native-claude', email: 'native@example.test', native_active: true };
for (const renderAccount of [accountContext.accountHTML, accountContext.compactAccountHTML]) {
  const proxyCard = renderAccount(proxyClaude), nativeCard = renderAccount(nativeClaude);
  assert.match(proxyCard, /proxy-status"[^>]*>Proxy</, 'the proxy on another account than Claude Code says so');
  assert.doesNotMatch(proxyCard, /account-state">Idle|In Claude Code/);
  assert.doesNotMatch(nativeCard, /Proxy|In Claude Code/);
  assert.doesNotMatch(renderAccount({ ...nativeClaude, id: 'proxy-claude' }), /Proxy|In Claude Code/,
    'one account with both Claude Code and the proxy needs no pill: its edge says it');
}

let compactPage = false;
const providersEl = { hidden: false, innerHTML: '', querySelectorAll: () => [], querySelector: () => null };
const renderContext = vm.createContext({
  authState: { locked: false },
  patchProviderList: (container, html) => { container.innerHTML = html; },
  resetFeedback: { repaint: () => {} },
  data: { active: {}, compact_accounts: true, accounts: [
    { id: 'a', provider: 'codex' }, { id: 'b', provider: 'codex' },
  ], order: ['codex'], hidden: [] },
  providersEl, activeAccountMenu: null,
  usagePage: { hidden: true }, settingsPage: { hidden: true },
  renderSettings: () => {},
  loadUsage: () => {},
  loadPage: { setActive: () => {} },
  insightsPage: { setActive: () => {} }, insightsRoot: { hidden: true },
  history: { replaceState: () => {} },
  location: { hash: '', pathname: '/', search: '' },
  document: {
    activeElement: null,
    body: { classList: { toggle: (_, enabled) => { compactPage = enabled; } } },
    getElementById: id => id === 'providers' ? providersEl : { innerHTML: '' },
    querySelector: selector => selector === 'footer.footnote' ? { hidden: false } : null,
    querySelectorAll: () => [],
  },
  closeAccountMenu: () => {}, updateBannerHTML: () => '', remoteBannerHTML: () => '',
  escapeHTML: hover.escapeHTML,
  LOGOS: { codex: '<svg></svg>' }, PROVIDER_NAMES: { codex: 'Codex' },
  accountHTML: account => `expanded-${account.id}`,
  compactAccountHTML: account => `compact-${account.id}`,
  inactiveListHTML: accounts => accounts.map(a => `inactive-${a.id}`).join(''),
  withShownWindows: account => account,
});
const renderStart = source.indexOf('function render() {');
const renderEnd = source.indexOf('\n/* ---------- usage ---------- */', renderStart);
vm.runInContext(source.slice(renderStart, renderEnd) + '\nthis.render = render;', renderContext);
renderContext.render();
assert.equal(compactPage, true);
assert.match(providersEl.innerHTML, /class="account-list compact-grid"[\s\S]*compact-a[\s\S]*compact-b/);
renderContext.data.compact_accounts = false;
renderContext.render();
assert.equal(compactPage, false);
assert.match(providersEl.innerHTML, /class="account-list "[\s\S]*expanded-a[\s\S]*expanded-b/);
// An inactive account leaves the list for the inactive one below it.
renderContext.data.accounts = [{ id: 'a', provider: 'codex' }, { id: 'b', provider: 'codex', inactive: true }];
renderContext.data.remote = { role: 'client', host: 'k12' };
renderContext.render();
assert.match(providersEl.innerHTML, /expanded-a[\s\S]*<\/div>[\s\S]*inactive-b/);
assert.doesNotMatch(providersEl.innerHTML, /expanded-b/);
assert.match(providersEl.innerHTML, /class="add-provider" data-add="codex">Add account</, 'paired client shows Add account');
delete renderContext.data.remote;
renderContext.data.accounts = [{ id: 'a', provider: 'codex' }, { id: 'b', provider: 'codex' }];
// A paired host supplies provider ids; none of them may become markup.
const realEscape = source.slice(source.indexOf('function escapeHTML(s) {'), source.indexOf('\n// fmtRemaining'));
vm.runInContext(realEscape, renderContext);
renderContext.data.order = ['codex', 'x"><meta http-equiv="refresh" content="0;url=https://evil.example">'];
renderContext.render();
assert.doesNotMatch(providersEl.innerHTML, /<meta/);
assert.match(providersEl.innerHTML, /data-provider="x&quot;&gt;&lt;meta/);
renderContext.escapeHTML = hover.escapeHTML;
renderContext.data.order = ['codex'];
renderContext.data.compact_accounts = true;
renderContext.render();
const pageStart = source.indexOf('setPage = function (page) {');
const pageEnd = source.indexOf('\n// lanStateText', pageStart);
vm.runInContext(source.slice(pageStart, pageEnd), renderContext);
renderContext.setPage('usage');
assert.equal(compactPage, true, 'changing tabs must not change the app width while compact view is enabled');

const cliSetupStart = source.indexOf('function cliSetupRowHTML(client) {');
const cliSetupEnd = source.indexOf('\nasync function renderSettings()', cliSetupStart);
assert.ok(cliSetupStart >= 0 && cliSetupEnd > cliSetupStart);
const cliContext = vm.createContext({ escapeHTML: hover.escapeHTML, Number });
const escapeStart = source.indexOf('function escapeHTML(s) {');
const escapeEnd = source.indexOf('\n// fmtRemaining', escapeStart);
vm.runInContext(source.slice(escapeStart, escapeEnd) + '\n' + source.slice(cliSetupStart, cliSetupEnd) +
  '\nthis.cliSetupRowHTML = cliSetupRowHTML;', cliContext);
const codexEvidence = {
  id: 'codex', name: 'Codex CLI', capability: 'configure_user_file', stage: 'available',
  configuration: { condition: 'ready', expected_url: 'http://127.0.0.1:9123/codex/v1',
    ownership: 'tracked', restore_action: 'restore' },
  accounts: { evidence: 'known', count: 2 },
};
const configured = cliContext.cliSetupRowHTML(codexEvidence);
assert.match(configured, /Configured in inspected user file/);
assert.match(configured, /2 Switcher accounts stored/);
assert.match(configured, /Native login and request routing have not been tested/);
assert.match(configured, /data-cli-action="restore">Restore previous setup/);
assert.match(configured, /data-cli-action="test">Test Switcher route \(uses quota\)/);
assert.match(configured, /Switcher route not tested; native CLI request not tested/);
assert.doesNotMatch(configured, /Connected|data-cli-action="configure"/);
const missingConfig = cliContext.cliSetupRowHTML({ ...codexEvidence,
  configuration: { condition: 'missing', install_action: 'configure' } });
assert.match(missingConfig, /No Switcher selection in inspected Codex config/);
assert.match(missingConfig, /Configure Codex user settings/);
assert.match(missingConfig, /data-cli-action="configure">Configure Codex/);
assert.doesNotMatch(missingConfig, /backup/i);
assert.doesNotMatch(missingConfig, /No config at inspected path|Create a Codex user config/);
for (const condition of ['invalid', 'unreadable']) {
  assert.doesNotMatch(cliContext.cliSetupRowHTML({ ...codexEvidence,
    configuration: { condition } }), /data-cli-action="(configure|update|reselect|restore|remove-legacy)"/);
}
assert.match(cliContext.cliSetupRowHTML({ ...codexEvidence,
  configuration: { condition: 'not_selected', ownership: 'tracked', install_action: 'reselect',
    restore_action: 'restore' } }), /data-cli-action="reselect">Select Switcher again/);
assert.match(cliContext.cliSetupRowHTML({ ...codexEvidence,
  configuration: { condition: 'ready', ownership: 'legacy_candidate', restore_action: 'remove_legacy' } }),
  /data-cli-action="remove-legacy">Remove legacy entry/);
const informationalClient = {
  id: 'claude-code', name: 'Claude Code', capability: 'information_only',
  stage: 'protocol_validation_pending', configuration: { condition: 'not_checked' },
  accounts: { evidence: 'unknown', count: null },
};
const informational = cliContext.cliSetupRowHTML(informationalClient);
assert.match(informational, /Setup under validation/);
assert.match(informational, /Switcher account count unavailable/);
assert.doesNotMatch(informational, /data-cli-action|Connected/);
assert.doesNotMatch(cliContext.cliSetupRowHTML({ ...informationalClient, name: '<img src=x>' }), /<img src=x>/);
for (const [reason, expected] of Object.entries({
  oauth_coexistence_unverified: 'Native OAuth coexistence unverified',
  v2_account_model_transport_unverified: 'OpenCode v2 account, model, and transport unverified',
  entitlement_and_relay_unverified: 'Grok entitlement and WebSocket relay unverified',
  byok_is_different_billing: 'Copilot CLI BYOK is a separate billing path',
  subscription_route_unverified: 'Gemini CLI subscription route unverified',
  proxy_use_suspends_accounts: 'Not routed: Google suspends Antigravity accounts used through other tools',
})) {
  const html = cliContext.cliSetupRowHTML({ ...informationalClient, reason_code: reason,
    next_step: 'Keep native settings unchanged.' });
  assert.ok(html.includes(expected) && html.includes('Keep native settings unchanged.'));
  assert.doesNotMatch(html, /Connected|data-cli-action/);
}
const unknownReadiness = cliContext.cliSetupRowHTML({ ...informationalClient, reason_code: 'unknown_code',
  next_step: '<script>untrusted instruction</script>' });
assert.match(unknownReadiness, /Native setup is not verified/);
assert.doesNotMatch(unknownReadiness, /untrusted instruction|data-cli-action/);
for (const inherited of ['constructor', '__proto__', 'toString']) {
  const html = cliContext.cliSetupRowHTML({ ...informationalClient, reason_code: inherited,
    next_step: 'untrusted instruction' });
  assert.match(html, /Native setup is not verified/);
  assert.doesNotMatch(html, /untrusted instruction|data-cli-action/);
}
const testedRoute = cliContext.cliSetupRowHTML({ ...codexEvidence,
  verification: { condition: 'last_success', last_success: reset, model: 'gpt-5.5' } });
assert.match(testedRoute, /Last successful Switcher route test:/);
assert.match(testedRoute, /Native CLI request not tested/);
assert.doesNotMatch(testedRoute, /Connected|native CLI verified/i);
assert.match(cliContext.cliSetupRowHTML({ ...codexEvidence,
  verification: { condition: 'historical', last_success: reset, model: 'gpt-5.5' } }),
  /Historical Switcher route test:/);
const claudeNativeRow = cliContext.cliSetupRowHTML({ id: 'claude-code', name: 'Claude Code', capability: 'switch_native_login', accounts: { evidence: 'known', count: 2 } });
assert.match(claudeNativeRow, /Native login switching available/);
assert.match(claudeNativeRow, /does not switch Claude Desktop/);
assert.doesNotMatch(claudeNativeRow, /Setup research|Native OAuth coexistence unverified/);
const blockedClaudeRow = cliContext.cliSetupRowHTML({ id: 'claude-code', name: 'Claude Code', capability: 'switch_native_login', stage: 'unavailable', configuration: { condition: 'unavailable' }, next_step: 'Remove the credential override <fixture> before switching.' });
assert.match(blockedClaudeRow, /Native login switching unavailable/);
assert.match(blockedClaudeRow, /Remove the credential override &lt;fixture&gt;/);
assert.doesNotMatch(blockedClaudeRow, /Native login switching available|data-cli-action/);

// Auto-use banked reset is a three-way per-account choice, offered only for
// providers that actually bank resets.
const autoAccount = { id: 'auto-id', provider: 'codex', supports_banked_resets: true,
  auto_use_reset: 'on', auto_use_reset_effective: true };
const autoMenu = accountContext.accountMenuHTML(autoAccount);
assert.match(autoMenu, /role="group" aria-label="Auto-use reset, currently on"/);
assert.match(autoMenu, /Auto-use reset · on/);
assert.equal((autoMenu.match(/data-act="auto-reset"/g) || []).length, 3,
  'the menu must offer exactly Global, On, and Off');
assert.match(autoMenu, /role="menuitemradio" aria-checked="true" data-act="auto-reset" data-mode="on"/);
assert.match(autoMenu, /role="menuitemradio" aria-checked="false" data-act="auto-reset" data-mode="global"/);
assert.match(autoMenu, /role="menuitemradio" aria-checked="false" data-act="auto-reset" data-mode="off"/);
assert.match(autoMenu, /data-account-id="auto-id"/);
const followingGlobal = accountContext.accountMenuHTML({ id: 'auto-id', provider: 'codex',
  supports_banked_resets: true, auto_use_reset: 'global', auto_use_reset_effective: false });
assert.match(followingGlobal, /Auto-use reset · off/);
assert.match(followingGlobal, /role="group" aria-label="Auto-use reset, currently off"/);
assert.match(followingGlobal, /aria-checked="true" data-act="auto-reset" data-mode="global"/);
// A provider that cannot bank resets gets no auto-use control at all.
assert.doesNotMatch(accountContext.accountMenuHTML({ id: 'plain', provider: 'codex' }),
  /auto-reset|Auto-use reset/);
// With no banked reset there is nothing to spend, so the manual "Use reset"
// action stays hidden even though the preference control is shown.
const noCredits = accountContext.accountMenuHTML({ id: 'plain', provider: 'codex',
  supports_banked_resets: true, auto_use_reset: 'off' });
assert.match(noCredits, /Auto-use reset · off/);
assert.doesNotMatch(noCredits, /data-act="use-reset"/);
assert.doesNotMatch(accountContext.accountMenuHTML({ id: 'a"b', provider: 'codex',
  supports_banked_resets: true, auto_use_reset: 'on' }), /data-account-id="a"b"/,
  'account ids in the auto-reset chips must go through escapeHTML');

// CLI setup must stay collapsed on the settings page while keeping every
// piece of evidence reachable in the markup the tests above assert on.
assert.match(source, /<details class="settings-card cli-setup-card" id="cli-setup-card">/);
assert.match(source, /id="cli-setup-status"/);
assert.doesNotMatch(source, /<h2>CLI setup<\/h2>/, 'the CLI setup heading must live in the summary');
assert.match(source, /<details class="cli-setup-details"><summary>/);
{
  const summaryAt = source.indexOf('<summary class="cli-setup-summary">');
  const bodyAt = source.indexOf('class="cli-setup-body"');
  assert.ok(summaryAt > 0 && bodyAt > summaryAt, 'the summary must wrap the collapsed body');
  // The controls have to stay in the DOM inside the body, or the existing
  // querySelector wiring and click delegation would silently break.
  for (const id of ['#cli-setup-list', '#cli-setup-announcer', '#codex-setup-check']) {
    const at = source.indexOf(`id="${id.slice(1)}"`);
    assert.ok(at > bodyAt, `${id} must stay inside the collapsed CLI setup body`);
  }
  assert.ok(source.indexOf('id="cli-setup-status"', summaryAt) > 0 &&
    source.indexOf('id="cli-setup-status"', summaryAt) < bodyAt,
  'the status line must live in the summary so it is visible while collapsed');
}

console.log('State ordering and fast Recheck reconciliation: OK');

// Merged view: one card per window, a bar per account, average headline.
{
  const merged = accountContext.mergedWindowsHTML([
    { id: 'active-id', provider: 'codex', email: 'mario.makdis@example.test', usage: { windows: [{ label: 'Weekly', used_percent: 40 }] } },
    { id: 'other', provider: 'codex', email: 'mo@example.test', usage: { windows: [{ label: 'Weekly', used_percent: 0 }, { label: 'Monthly', used_percent: 10 }] } },
  ], 'codex');
  assert.equal((merged.match(/class="window merged-window"/g) || []).length, 2);
  assert.match(merged, /Weekly[\s\S]*80%<span>left<\/span>/, 'headline is the average remaining share');
  assert.match(merged, /bar-name">Codex<\/span><span class="bar-pct">60%/, 'the selected account is labeled with the provider');
  assert.match(merged, /acct-initials">MO<\/span><span class="bar-pct">100%/);
  assert.match(merged, /Monthly[\s\S]*<div class="merged-slot"><\/div>/, 'an account without the window leaves its slot empty');
  assert.equal(accountContext.accountInitials({ email: 'mario.makdis@x.y' }), 'MM');
}

// Usage limits in the dashboard: the ⋯ menu offers them for an account with
// a weekly or monthly window, the card says what the limit does, and the bar
// marks the kept share.
{
  const weekly = { windows: [{ label: 'Session', used_percent: 10 }, { label: 'Weekly', used_percent: 85 }] };
  const menu = accountContext.accountMenuHTML({ id: 'kept-id', provider: 'codex', email: 'k@example.com', usage: weekly, usage_limit: 20 });
  assert.match(menu, /class="menu-auto-reset menu-usage-limit"/);
  assert.match(menu, /Usage limit · switch at 20% left/);
  assert.match(menu, /aria-checked="true" data-act="usage-limit" data-limit="20"/);
  assert.match(menu, /aria-checked="false" data-act="usage-limit" data-limit="0"/);
  const custom = accountContext.accountMenuHTML({ id: 'kept-id', provider: 'codex', email: 'k@example.com', usage: weekly, usage_limit: 15 });
  assert.match(custom, /data-limit="10"[\s\S]*data-limit="15"[\s\S]*data-limit="20"/, 'a limit set elsewhere is offered in order');
  assert.doesNotMatch(accountContext.accountMenuHTML({ id: 'x', provider: 'codex', email: 'x@example.com', usage: { windows: [{ label: 'Session', used_percent: 1 }] } }),
    /menu-usage-limit/, 'no weekly or monthly window: nothing to limit');
  const card = accountContext.accountHTML({ id: 'kept-id', provider: 'codex', email: 'k@example.com', plan: 'pro', usage_limit: 20, at_limit: true,
    health: { condition: 'usage_current' }, usage: weekly });
  assert.match(card, /<span class="routing-warning"[^>]*>Keeps 20% · reached<\/span>/);
  assert.match(accountContext.accountHTML({ id: 'kept-id', provider: 'codex', email: 'k@example.com', usage_limit: 20, health: {}, usage: weekly }),
    /<span class="limit-note"[^>]*>Keeps 20%<\/span>/);
  const bar = hover.windowHTML({ label: 'Weekly', used_percent: 50, resets_at: null }, 'fake', 20);
  assert.match(bar, /<span class="limit-zone" style="width:20%"/);
  assert.doesNotMatch(hover.windowHTML({ label: 'Session', used_percent: 50, resets_at: null }, 'fake', 20), /limit-zone/);
}

{
  const evil = accountContext.accountMenuHTML({ id: 'x', provider: 'codex', email: 'x@example.com',
    usage: { windows: [{ label: 'Weekly', used_percent: 1 }] }, usage_limit: '"><img src=x onerror=alert(1)>' });
  assert.doesNotMatch(evil, /<img/);
  assert.match(evil, /Usage limit · off/);
  assert.doesNotMatch(hover.windowHTML({ label: 'Weekly', used_percent: 1, resets_at: null }, 'fake', '50%"><b>'), /<b>|limit-zone/);
}

// Inactive dock markup: shows sleek collapsible dock with direct Make active button and no Idle label.
{
  const dock = accountContext.inactiveListHTML([{ id: 'gone-1', provider: 'claude', email: 'parked@example.com', plan: 'claude_max_20x', inactive: true }]);
  assert.match(dock, /<details class="inactive-list" open>/);
  assert.match(dock, /class="inactive-count">1</);
  assert.match(dock, /data-act="inactive" data-mode="off" data-account-id="gone-1"[\s\S]*Make active/);
  assert.doesNotMatch(dock, /Paused|Parked|Skipped by switching/, 'the dock says Inactive and a count, nothing more');
  assert.doesNotMatch(dock, />Idle</);
}

// Settings section switching must not scroll down on same-section clicks or when
// the layout top is already in view; it only scrolls back up when scrolled deep.
{
  const scrollCalls = [];
  let layoutTop = 120;
  let scrollY = 0;
  const sections = [
    { dataset: { section: 'general' }, hidden: false },
    { dataset: { section: 'switching' }, hidden: true },
  ];
  const navItems = [
    { dataset: { section: 'general' }, attrs: { 'aria-current': 'page' }, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; } },
    { dataset: { section: 'switching' }, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; } },
  ];
  const settingsCtx = vm.createContext({
    SECTIONS: [{ id: 'general' }, { id: 'switching' }],
    settingsSection: 'general',
    sessionStorage: { setItem() {} },
    history: { replaceState() {} },
    moveSettingsGlider() {},
    playMark() {},
    settingsPage: {
      querySelector(sel) {
        if (sel === '.set-layout') return { getBoundingClientRect: () => ({ top: layoutTop }) };
        const m = sel.match(/\[data-section="([a-z]+)"\]/);
        return m ? sections.find(s => s.dataset.section === m[1]) : null;
      },
      querySelectorAll(sel) {
        if (sel === '.set-nav-item') return navItems;
        if (sel === '.set-section') return sections;
        return [];
      },
    },
    get scrollY() { return scrollY; },
    scrollTo(opts) { scrollCalls.push(opts); },
  });
  const fnStart = source.indexOf('function showSettingsSection(id) {');
  const fnEnd = source.indexOf('\n// moveSettingsGlider', fnStart);
  vm.runInContext(source.slice(fnStart, fnEnd) + '\nthis.showSettingsSection = showSettingsSection;', settingsCtx);

  // Clicking the already-active section must be a complete no-op.
  settingsCtx.showSettingsSection('general');
  assert.equal(scrollCalls.length, 0, 'clicking the active section must not scroll');

  // Switching while near top (layoutTop >= 0) must not scroll at all.
  settingsCtx.showSettingsSection('switching');
  assert.equal(sections[0].hidden, true);
  assert.equal(sections[1].hidden, false);
  assert.equal(scrollCalls.length, 0, 'switching sections while top is visible must not scroll');

  // Switching after scrolling deep down (layoutTop < 0) scrolls back up cleanly.
  layoutTop = -340;
  scrollY = 460;
  settingsCtx.showSettingsSection('general');
  assert.equal(scrollCalls.length, 1);
  assert.equal(scrollCalls[0].top, 0);
}

// Safe local Antigravity card, menu, and auto-detect prompt rendering.
{
  const localCard = accountContext.accountHTML({
    id: 'antigravity-local',
    provider: 'antigravity',
    source: 'local_agy',
    email: 'agy-user@example.com',
    plan: 'google_ai_pro',
    active: true,
    health: { condition: 'usage_current' },
    usage: { available: true, windows: [{ label: 'Gemini 5-hour', used_percent: 20 }] },
  });
  assert.doesNotMatch(localCard, /In agy/);
  assert.match(localCard, /Synced locally via agy/);
  assert.match(localCard, /data-act="ag-local-sync"/, 'local agy card should offer on-demand agy PTY sync');
  assert.doesNotMatch(localCard, /data-act="recheck"|data-act="activate"/, 'local agy card must never offer OAuth recheck or activate');

  const localMenu = accountContext.accountMenuHTML({ id: 'antigravity-local', provider: 'antigravity', source: 'local_agy' });
  assert.match(localMenu, /data-act="ag-local-sync"[\s\S]*Refresh quota via agy/);
  assert.match(localMenu, /data-act="ag-local-disable"[\s\S]*Disconnect local agy/);
  assert.match(localMenu, /data-act="ag-settings"[\s\S]*Antigravity settings/);
  assert.doesNotMatch(localMenu, /data-act="relogin"|data-act="delete"|data-act="inactive"|data-act="usage-limit"/);

  const prompt = accountContext.antigravityLocalEmptyHTML({ detected_email: 'user@example.com', agy_installed: true }, 2);
  assert.match(prompt, /class="ag-local-prompt"/);
  assert.match(prompt, /data-act="ag-local-enable"[^>]*>Show quota</);
  assert.match(prompt, /data-act="ag-local-dismiss"[^>]*>Not now</);
  assert.match(prompt, /2 saved Direct OAuth accounts paused/);

  const dismissed = accountContext.antigravityLocalEmptyHTML({ detected_email: 'user@example.com', dismissed_email: 'user@example.com', agy_installed: true }, 0);
  assert.doesNotMatch(dismissed, /class="ag-local-prompt"/);
  assert.match(dismissed, /class="ag-local-empty"[\s\S]*Show agy quota/);

  const xss = accountContext.antigravityLocalEmptyHTML({ detected_email: '<img src=x onerror=alert(1)>' }, 0);
  assert.doesNotMatch(xss, /<img/);
}
