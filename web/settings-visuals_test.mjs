import assert from 'node:assert/strict';
import test from 'node:test';
import { accountLayout, LAYOUTS, layoutChooserHTML, menuPreviewHTML, ladderHTML, bankedResetsRulesHTML, reserveVisualHTML, accountModesVisualHTML, antigravityModeHTML, securityHeroHTML, navHTML, SECTIONS } from './settings-visuals.js';
import { switcherMark } from './brand.js';

test('the account layout maps both stored flags to one choice and back', () => {
  assert.equal(accountLayout({}), 'expanded');
  assert.equal(accountLayout({ compact_accounts: true }), 'compact');
  assert.equal(accountLayout({ compact_accounts: true, merge_accounts: true }), 'merged', 'merge wins, as on the Accounts tab');
  for (const [id, flags] of Object.entries(LAYOUTS)) assert.equal(accountLayout(flags), id);
  assert.match(layoutChooserHTML('compact'), /aria-checked="true" data-account-layout="compact"/);
});

test('the run-out ladder shows banked resets as on or off', () => {
  assert.match(ladderHTML(false), /is-reset is-off" data-ladder-reset[\s\S]*?>Off</);
  assert.match(ladderHTML(true), /<em class="ladder-state">On</);
});

test('security says who can reach this Switcher, and only with the full status', () => {
  assert.doesNotMatch(securityHeroHTML({ lan_active: false, auth_enabled: false }), /is-warn/);
  assert.match(securityHeroHTML({ lan_active: false }), /This Mac only/);
  assert.match(securityHeroHTML({ lan_active: false }, true), /This Mac and paired Macs/);
  assert.match(securityHeroHTML({ lan_active: true, auth_enabled: false }), /is-warn/);
  assert.match(securityHeroHTML({ lan_active: false, auth_enabled: true, sessions: 1 }), /1 signed-in browser</);
  assert.equal(securityHeroHTML({ auth_enabled: true, password_set: true }), '', 'a browser on another device gets no summary');
});

test('navigation marks one section and every mark has its own ids', () => {
  const nav = navHTML('desktop');
  assert.equal((nav.match(/aria-current="page"/g) || []).length, 1);
  assert.match(nav, /data-section="desktop" aria-current="page"/);
  assert.equal(SECTIONS.length, new Set(SECTIONS.map(s => s.id)).size);
  const a = switcherMark(), b = switcherMark();
  assert.notEqual(a.match(/id="([^"]+)-cut"/)[1], b.match(/id="([^"]+)-cut"/)[1]);
});

test('banked reset rules, usage reserve visual, account modes, and menu alerts render clearly', () => {
  assert.match(bankedResetsRulesHTML(false), /data-br-codex[\s\S]*Auto: Off[\s\S]*Claude[\s\S]*Per account/);
  assert.match(bankedResetsRulesHTML(true), /class="br-rule is-on" data-br-codex[\s\S]*Auto: On/);
  assert.match(reserveVisualHTML(), /rv-reserve-zone[\s\S]*10% kept for web chat[\s\S]*Auto-switch/);
  assert.match(accountModesVisualHTML(), /Ending soon[\s\S]*Inactive accounts[\s\S]*Make active/);
  assert.match(menuPreviewHTML(true, true), /class="menu-preview  has-alerts"/);
  assert.doesNotMatch(menuPreviewHTML(true, false), /has-alerts/);
});

test('Antigravity mode chooser clearly compares Safe local and Direct OAuth and escapes email', () => {
  const local = antigravityModeHTML({ mode: 'local', enabled: true, hook_installed: true, detected_email: 'a@b.test', updated_at: Math.floor(Date.now() / 1000) - 120 }, 1);
  assert.match(local, /aria-checked="true" data-ag-mode="local"/);
  assert.match(local, /aria-checked="false" data-ag-mode="oauth"/);
  assert.match(local, /Recommended · Zero OAuth[\s\S]*ToS risk · Multi-account/);
  assert.match(local, /agy status line connected · Synced 2m ago/);
  assert.match(local, /data-ag-local-toggle="off"[^>]*>Disconnect</);
  assert.match(local, /1 saved Direct OAuth account is paused/);

  const oauth = antigravityModeHTML({ mode: 'oauth', detected_email: '<script>x</script>' }, 2);
  assert.match(oauth, /aria-checked="true" data-ag-mode="oauth"/);
  assert.match(oauth, /Direct OAuth active[\s\S]*2 saved Antigravity accounts/);

  const custom = antigravityModeHTML({ mode: 'local', enabled: true, existing_statusline: true, detected_email: '<img src=x>' }, 0);
  assert.doesNotMatch(custom, /<img/);
  assert.match(custom, /Custom statusLine kept intact[\s\S]*switcher antigravity-statusline/);
});
