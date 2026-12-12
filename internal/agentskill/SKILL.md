---
name: switcher
description: Drive the Switcher app on this computer, which holds the user's AI subscription accounts (Claude, Codex/ChatGPT, Grok, OpenCode, Antigravity, Gemini, Copilot) and routes Claude Code, Claude Desktop and Codex through the one selected per provider. Use it whenever the user talks about Switcher, switching or picking a Claude/Codex/ChatGPT account, usage or quota left, weekly limits, resets, keeping a percentage on an account, switching automatically when an account reaches some percentage, a canceled subscription to use up before it ends, banked resets, a Claude Enterprise or Team seat's monthly spend, how many Codex credits or Claude usage credits an account has left, how many tokens and dollars their AI tools used, whether they will run out before a reset, sharing accounts with another computer, or how busy their computers are (this one, the Switcher host, every paired computer) and what is using them.
metadata:
  managed-by: switcher
---

# Switcher

Switcher is a local app (menu bar on macOS, tray on Linux, dashboard at
http://127.0.0.1:8787) that keeps several subscription accounts per provider
and routes the user's tools through one selected account per provider. For
Claude it also switches Claude Code's own login. It moves to another account
by itself when the selected one runs out, or reaches a usage limit the user
set. You control it with the `switcher` command.

## Ground rules

- Use the `switcher` command, always with `--json`, and read its JSON. Exit
  codes: `0` ok, `1` failed, `2` wrong usage, `3` Switcher is not running
  (then run `switcher start` and retry once). With `--json` a failure prints
  `{"error": "...", "code": "..."}`; tell the user the error in plain words.
- Look before you act: run `switcher accounts --json` to see the accounts,
  their ids, emails, plans and usage. Never guess an account.
- An `<account>` argument is the account's id, its email, `provider:email`
  (when one email has accounts with several providers), the start of its id,
  or a unique part of its email ("outlook", "work").
- Never read files under `~/.switcher`, never print tokens or keys, and never
  edit Switcher's files by hand. Everything goes through the command.
- Commands that change something the user cannot undo need `--yes`. Pass
  `--yes` only when the user asked for exactly that action in this
  conversation: `remove`, `reset` (spends a banked reset), `disconnect`,
  `hand-back on`, `desktop restart`, `desktop sync`, `share revoke`,
  `phone revoke`, `away remove`, `update install`, `quit`,
  `antigravity mode oauth`. Before `update install`, `quit` or a Desktop
  restart or sync, check `switcher desktop --json`: with `in_flight` above 0
  a request is running; say so and wait for the user.
- Usage is shown as **percent left**. In JSON each usage window has `label`
  ("Session" is the 5-hour window, called "5-hour" for Antigravity,
  "Weekly", "Monthly", or a model's own window), `used_percent` and
  `resets_at` (Unix seconds). Left is `100 - used_percent`. Talk to the
  user in "left", as Switcher does. An account without `usage_limit` has
  no limit; one without `end_date` has no end day set.
- Some windows are money, not a share: a Claude Enterprise or Team seat
  paid by use has a "Monthly" window with `spent` and `limit` in `currency`
  (`$0.22 of $300` is `spent: 0.22, limit: 300`); it switches away at 100%
  like any other. `uncapped: true` means no limit is set: say what was
  spent ("$12.50 spent this month, no limit") and ignore `used_percent`.
- Credits: an account with a prepaid balance has `credits` (in `switcher
  accounts --json`; in `/api/state` it is `usage.credits`). Codex counts
  credits (`balance` with no `currency`: "58,672 credits"); Claude's usage
  credits, which extra usage spends beyond Pro or Max, are money (`balance`
  in `currency`: "$197.86"). `unlimited: true` means no balance to run out
  of. `auto_reload` is true or false when known (absent: unknown, say so);
  when on, it tops up to `reload_to` once the balance falls to
  `reload_below`. `expires_at` (Unix seconds) and `expiring` are the part
  that expires first. For Claude, `month_spent` and `month_limit` are this
  month's extra usage and its cap (no `month_limit`: no cap). No `credits`
  means none. "How many credits do I have" is `switcher accounts`; answer
  per account. The provider spends credits once the plan's windows run out,
  but Switcher judges an account out of usage by its windows alone: it
  still switches away at 0% left, so credits are spent only when every
  account is out or by apps Switcher does not route (ChatGPT, claude.ai).
  Switcher cannot buy credits or change auto-reload; that is in ChatGPT's or
  Claude's settings.

## Usage limits: keep a share and switch automatically

A usage limit makes an account keep a share of its weekly (or monthly) usage,
for things Switcher cannot route, such as the Claude and ChatGPT chat apps
and websites. When the account has that much or less left, Switcher moves
its provider to the account with the most usage left: Claude Code's login and
Claude Desktop for Claude, the proxy for Codex and the others. It does not
switch onto an account that is at its own limit (unless every other account
is out, so requests keep working), and does not move back by itself.

```sh
switcher limit <account> 10 --json     # keep 10%: switch away at 10% left
switcher limit <account> off --json    # no limit: the account may use everything
switcher limit <account> --json        # show the account's limit
```

The number is always the share **left** at which Switcher switches away,
from 1 to 95. Translate what the user says:

| The user says | Run |
|---|---|
| "When my account reaches 10%, switch to my other account" | `switcher limit <account> 10` |
| "Keep 10% in this account and auto switch" | `switcher limit <account> 10` |
| "Don't let my work account go below 20%" | `switcher limit work 20` |
| "Save a quarter of my Claude Max for chat" | `switcher limit <account> 25` |
| "Only let it use 30% of its weekly usage" / "stop after it used 30%" | `switcher limit <account> 70` (used 30% = 70% left) |
| "Let it burn everything again" / "remove the limit" | `switcher limit <account> off` |

How to carry it out:

1. Find the account. "This account" or "my current account" is the selected
   one: `active: true` (for Claude, `claude_code: true` is the one Claude Code
   is signed in with). "My Outlook account" matches the email. "My work
   account" may match an employer's domain or an Enterprise or Team `plan`
   rather than the word "work". If two accounts could match, or you are
   inferring, ask which one; never pick one at random.
2. "Reaches 10%" and "keep 10%" both mean 10% **left**. Only when the user
   clearly speaks of usage spent ("used", "burned", "after 30%") turn it
   around: limit = 100 - spent. If you cannot tell, ask in one short question:
   "Switch away when it has 10% left, or after it used 10%?"
3. The other account needs no setting: Switcher picks the account of the same
   provider with the most usage left. A specific destination is not
   something a limit sets; if the user insists, explain that, and offer
   `switcher use <account>` for now or limits on the accounts they want spared.
4. Run the command, then confirm from its JSON (`usage_limit`, `at_limit`),
   and tell the user in one sentence, for example: "Done: when
   work@outlook.com is down to 10% of its weekly usage, Switcher moves Claude
   to your account with the most left."
5. Mention what matters for the case:
   - An account already at or below the new limit is switched away from
     right away, if another account has room.
   - With no other account that has room, Switcher keeps using this one: a
     limit never blocks requests.
   - Limits watch the weekly or monthly window, not the 5-hour session or a
     model's own window. An account with neither cannot have a limit that
     does anything; `switcher accounts --json` shows its windows.
   - On a money window (an Enterprise or Team seat) the limit is a share
     of the dollar limit: keeping 15% of $300 switches away at $45 left.
   - A limit works whether or not `auto_switch_claude` is on; that setting
     is about accounts that run out completely.
   - If the user switches to an account at its limit themselves, Switcher
     leaves it there for an hour, then moves on again.
   - On a computer that uses another computer's accounts (a paired host),
     the limit is saved on the host and applies to every computer using it.

Set limits on several accounts by running the command once per account.

## Canceled subscriptions: use them up first

No provider tells Switcher the day a canceled subscription ends; the user
can. Until that day is over, Switcher uses that account first: it moves the
provider onto it whenever it has room, unless the user picked another account
themselves, so the usage they paid for is not lost.

```sh
switcher ends <account> 2026-11-29 --json   # it ends with November 29
switcher ends <account> off --json          # forget the day
switcher ends <account> --json              # show it (end_date, ending)
```

"My Outlook Claude gets canceled on Nov 29, max it out first" is
`switcher ends <that account> 2026-11-29`. Claude shows the day under
Settings → Billing. For Codex, `paid_through` is the day ChatGPT says it is
paid through; it renews unless canceled, so set it as the end date only when
the user says the subscription ends then.

## Everyday commands

| Task | Command |
|---|---|
| Overview: accounts, usage, sharing, Claude Desktop | `switcher status --json` |
| Accounts with usage and credits (optionally one provider) | `switcher accounts [--provider claude] --json` |
| Use an account now (Claude also switches Claude Code) | `switcher use <account> --json` |
| Usage limit | `switcher limit <account> [percent\|off] --json` |
| Keep an account but stop using it (hidden from the menu bar, not checked) | `switcher inactive <account> [on\|off] --json` |
| Spend a Fable reset by itself at Fable's / the weekly / either limit (Claude) | `switcher fable-reset <account> [fable\|weekly\|both\|off] --json` |
| Day a canceled subscription ends (used first until then) | `switcher ends <account> [YYYY-MM-DD\|off] --json` |
| Spend banked resets by itself: always, never, or as the global setting | `switcher auto-reset <account> [on\|off\|global] --json` |
| Refresh usage now | `switcher refresh [account] --json` |
| Tokens and cost by model, provider and computer | `switcher insights [--range 7\|30\|90\|365\|all] --json` |
| Pace, when accounts run out, next resets, recent switches and limits | `switcher forecast [--days 1\|7\|30] [--burn 1\|3\|6\|24] --json` |
| How busy each of the user's computers is, and the busiest reading | `switcher load --json` |
| One computer's load | `switcher load <computer> --json` |
| What is using a computer, by app (processor, memory, graphics) | `switcher load <computer> --apps --json` |
| Which computers the menu bar shows, and how | `switcher load menu [computers\|auto] [--layout rings\|rows\|peak\|auto] --json` |
| Use the paired host again, or work without it and stay paired | `switcher use-host [on\|off] --json` |
| The host's Switcher version; update it (only when asked) | `switcher update-host [--yes] --json` |
| Install this skill on this computer and its host | `switcher skill install --on both --json` |
| Spend a banked reset (Codex, Claude), only when asked | `switcher reset <account> [--kind fable\|weekly] --yes --json` |
| Settings | `switcher settings --json`, `switcher settings set auto_switch_claude=false --json` |
| Provider order in the dashboard and menu bar; hide or show one | `switcher providers [order <p>...\|hide <p>\|show <p>] --json` |
| How Antigravity's quota is read (agy, or Google sign-in) | `switcher antigravity [local on\|off\|sync\|dismiss\|mode local\|oauth] --json` |
| Keep this Mac awake (macOS) | `switcher awake [on [2h\|18:30]\|off] [--display-sleep on\|off] [--lid on\|off] [--battery N] --json` |
| Every account lists every Claude Code session in Claude Desktop (quits and reopens it) | `switcher desktop sync --yes --json` |
| Codex setup: status, connect, undo, test, select Switcher again, remove an old setup | `switcher setup [codex [--undo\|--test\|--reselect\|--remove-legacy]] --json` |
| Is a newer Switcher out; install it (restarts Switcher) | `switcher update [check\|install --yes] --json` |
| Stop Switcher (routing stops until it starts) | `switcher quit --yes --json` |
| Sign in a new account (opens a browser) | `switcher login <provider>` |
| Add an API-key account (key on stdin keeps it out of history) | `switcher add-key <provider> --json` |
| Remove an account, only when asked | `switcher remove <account> --yes --json` |
| Hand every tool back to its provider (before removing Switcher), only when asked; or set it up again | `switcher hand-back [on --yes\|off] --json` |
| Start Switcher at login (Linux; on a Mac, the menu's Start at login) | `switcher autostart [on\|off] --json` |
| Put the `switcher` command on the PATH | `switcher install-cli --json` |
| Open the dashboard | `switcher open` |
| Help for one command | `switcher help <command>` |

Settings keys: `auto_switch_claude` (move Claude off an account that runs
out, default on), `auto_use_reset` (spend a Codex banked reset automatically
before falling back to a Free account or one at its usage limit; a Claude
account spends its resets on its own only with `switcher auto-reset <account>
on`), `menu_usage_bars`,
`reset_notifications`, `compact_accounts`, `merge_accounts`,
`antigravity_other_models` (show Antigravity's Claude & GPT quota).

## Answering questions

- "How much do I have left?" Read `switcher accounts --json` and answer per
  account in percent left, with when it resets (`resets_at`).
- "Which account am I on?" The account with `active: true` per provider; for
  Claude also say which one Claude Code uses (`claude_code: true`).
- "Why did it switch?" An account ran out, reached its usage limit
  (`at_limit: true`), or Switcher used up an ending subscription first
  (`end_date`). `switcher forecast --days 30 --json` lists what happened
  under `events`, newest first (the default 7 days may hold none): `kind`
  `switch` (from `name` to `to_name`, for `provider`), `limit` (a window
  reached 100% used), `refused` (the provider refused a request for its
  limit), `reset` (a window started again on time), `early_reset` (it
  started again before its time: a banked reset, or the provider's own);
  `t` is Unix seconds. A switch carries no reason: match it with a `limit`
  or `refused` event of the account it left at about the same time, or
  its `end_date`, and say when you are inferring.
- "Will I run out before it resets?", "How fast am I burning?" `switcher
  forecast --json` adds each provider's window across its accounts under
  `pools`: `remaining` of `capacity` (100 per account), `empty_now`
  (accounts with nothing left), `burn` (points an hour over the last `1h`,
  `3h`, `6h`, `24h`), `first_empty` (`{t, account, name}`: the first
  account to run out) and `pool_empty` (a Unix time: when every account
  would be out), both at the pace of the report's `burn_hours` (3 unless
  `--burn` says otherwise), and `next_reset` (`{t, account, name, gain}`).
  No `first_empty` means it lasts at this pace. Per account,
  `accounts[].windows` has `used` (percent), `resets_at`, `burn` and
  `empty_in` (seconds until empty at that pace). Run with `--burn 24` too
  when the last hours may not be typical.
- "How much did I use?", "What did this cost?", "Which model do I use
  most?" `switcher insights --range 7 --json` (or 30, 90, 365, all; the
  default is 30). Everything is under `insights` (`stale: true` means a
  fresh count is being made; the numbers are still good). `totals` has
  `tokens` and `cost_usd`: what the usage would cost at API prices, not a
  bill, so say so. Then `models`, `providers` and `devices` (computers),
  each with `tokens`, `cost_usd` and shares; skip models with no tokens or
  `unpriced: true` when ranking. Also `peak_day`, `peak_hour`, `sessions`,
  `streaks`. "This week" is `compare.this_week` (the calendar week so far)
  against `compare.last_week` (the same days of the week before);
  "the last 7 days" is `--range 7`.
- "Is the server busy?", "How are my machines doing?" See "Load" below.

## Load: how busy every computer is

Every computer that shares its accounts or uses another's sends its
processor, memory and graphics load to the host, so `switcher load --json`
on any of them lists them all under `machines`. Each has `id` ("self" is
this computer, "host" the host it uses, other paired computers a hex id),
`machine` (its name), `role` ("host" or "device"), `this` (the computer
asking), `available`, and with a reading `cpu`, `memory` and `gpu` in
percent, `cores`, `memory_used`/`memory_total` in bytes, `seen_at` (when
its last reading arrived, Unix seconds) and `platform`. No `gpu` means it
has no graphics reading; `gpu: 0` is a reading of idle graphics. The apps
listed do not add up to all memory used: the system keeps the rest. Without a reading, `reason` says why:
`waiting` (it has not sent one yet; it needs Switcher 1.52.0 or later),
`offline` (no reading for over 35 seconds; `seen_at` is the last one, Unix
seconds), `unreachable`, `update` or `unsupported`. `busiest` names the
highest reading of any computer (`machine`, `resource`: cpu, memory or gpu,
`percent`).

- `<computer>` is a computer's name, a unique part of it, its id, `this`
  or `host`.
- "Is anything being abused?", "Which machine is struggling?" Run
  `switcher load --json`, lead with `busiest` and any computer above about
  80% CPU, memory or GPU, then run `switcher load <that computer> --apps
  --json` and name the apps responsible.
- "What is eating my MacBook?" `switcher load macbook --apps --json` adds
  `apps`: each app's `name`, `processes`, `cpu` (percent of the whole
  machine), `memory` (bytes) and, when `gpu_apps` is true, `gpu` (percent)
  and `gpu_memory`. Another computer's apps come through the host and take a
  few seconds; the command waits for them. `reason: "pending"` means they
  did not arrive in time: try again. `apps_unavailable: true` means the
  listing failed this time: try again. Only apps using something are listed.
- The menu bar's load card shows the computers chosen for it on this
  computer (Settings → General → Load in the menu bar; `menu: true` in the
  list). With none chosen (`auto: true`) it shows the computer doing the
  work. "Show my MacBook and k12 in the menu bar" is `switcher load menu
  macbook k12`, every computer is `switcher load menu all`, and `switcher
  load menu auto` goes back to the default. Layouts:
  `rings` (a set of rings per computer), `rows` (one line per computer),
  `peak` (one set of rings with the highest reading of each, and where it
  is) and `auto` (rings for one computer, rows for more).
- The dashboard's Load page shows the same, live.

## Sharing between computers

A computer can use another computer's accounts ("the host"). Then accounts,
usage, switches and limits are the host's, and commands run on either
computer act on the host's accounts. `switcher status --json` shows the
pairing under `sharing`. Pairing and unpairing change how the user's tools
work: do them only when asked.

| Task | Command |
|---|---|
| Share this computer's accounts; a pairing code; paired computers | `switcher share [on\|off\|code\|devices] --json` |
| Unpair a computer, only when asked | `switcher share revoke <id\|name> --yes --json` |
| Let the user's own Tailscale devices pair without a code | `switcher share tailnet [on\|off] --json` |
| Find computers that share, on the network and the tailnet | `switcher discover --json` |
| Use a host's accounts (own Tailscale devices need no code) | `switcher connect <address> [--code CODE] --json` |
| Stop using the host, only when asked | `switcher disconnect --yes --json` |
| The Tailscale add-on, to reach the computers away from home | `switcher away [on\|off\|remove --yes] --json` |
| Switcher on the user's phone over Tailscale (it shows accounts, credits, usage, limits and every computer's load, and switches, refreshes, spends banked resets and sets usage limits); approve a phone by the code it shows | `switcher phone [on\|off\|approve <code>\|deny <id>\|revoke <id> --yes] --json` |

When the host stops answering for about 30 seconds (asleep, shut down,
off the network), the computer works with its own accounts by itself and
goes back to the host once it answers again; `sharing.client.away: true`
(with `away_since`) says this is happening. Nothing needs doing; `switcher
use-host on --json` checks the host right now. A computer with no accounts
of its own cannot do much meanwhile: suggest `switcher login <provider>`
only if the user wants to keep working. `switcher use-host off` is the
user choosing to work without the host (`local_only: true`): it does not go
back by itself until `switcher use-host on`.

## Not from the command line

The dashboard password and network access (LAN, TLS) are changed only in
the app's Settings, where their warnings are; tell the user where. Adding
an account needs the user to sign in (`switcher login <provider>` opens or
prints the sign-in page).

## Do not

- Do not remove accounts, spend banked resets, hand tools back, disconnect a
  host or restart Claude Desktop unless the user asked for that exact thing.
- Do not install updates, quit Switcher, sync Claude Desktop sessions or
  switch Antigravity to Direct OAuth unless the user asked for that.
- Do not log out of Claude Code (`/logout`) to switch accounts; it can revoke
  the saved login. Use `switcher use`.
- Do not edit `~/.claude`, `~/.codex` or `~/.switcher` to switch accounts.
