<p align="center">
  <img src="docs/screenshots/icon.png" width="112" alt="Switcher">
</p>

<h1 align="center">Switcher</h1>

<p align="center">
  <strong>All your AI subscriptions in one place.</strong><br>
  Switch Claude Code, Codex and Claude Desktop between your accounts in one click,<br>
  never get stuck at a limit, and share one host with all your Macs.
</p>

<p align="center">
  <a href="https://github.com/00xmario/switcher/releases/latest/download/Install-Switcher.dmg"><strong>Download for macOS</strong></a>
  &nbsp;·&nbsp; <a href="docs/linux.md">Linux</a>
  &nbsp;·&nbsp; <a href="#command-line">Command line</a>
  &nbsp;·&nbsp; <a href="docs/details.md">Details</a>
</p>

<p align="center">
  <img src="docs/screenshots/hero.png" alt="The Switcher dashboard: Claude, Codex and Antigravity accounts with how much of each quota is left and when it resets">
</p>

You pay for more than one subscription and want your tools to use the right
one, without logging out, editing config files or interrupting running agents.
Switcher sits between your tools and the providers, on your own computer, and
answers two questions: **which account am I using**, and **switch me to that
one**. It never pools accounts or rotates requests between them.

## Switch in one click

**Use in Claude Code** switches Claude Code's own login and Switcher's proxy
together; running sessions follow within about 30 seconds. Codex, Claude
Desktop and Antigravity work the same way. Every quota stays in view while you
choose: how much is left, what is set aside, and when it resets.

## Never stuck at a limit

When an account runs out, Switcher moves on by itself: Codex retries on
another paid account, Claude Code switches to the Claude account with the most
left, and a Claude Desktop conversation moves before Desktop sees the refusal.

<p align="center">
  <img src="docs/screenshots/settings-switching.png" width="760" alt="Switching settings: the order Switcher follows when an account runs out, banked resets and usage limits">
</p>

## Keep a share for the chat apps

The Claude and ChatGPT apps can't be routed, so give an account a **usage
limit**, say 10%: at 10% left, Switcher moves your tools to another account
and leaves the rest for the apps. Canceled a subscription? Set the day it
ends and Switcher uses that account first, so nothing you paid for is lost.

<p align="center">
  <img src="docs/screenshots/limits.png" width="760" alt="A Claude account that keeps 10% for the chat apps, with the kept share marked at the end of its weekly bar">
</p>

## One host for all your Macs

Make one computer the host, a Mac or an always-on Linux server. Your other
Macs pair with a code once and use its accounts, at home or anywhere over
Tailscale. Switches, limits and usage follow the host.

<p align="center">
  <img src="docs/screenshots/settings-sharing.png" width="760" alt="Sharing settings: this Mac keeps the accounts, with a pairing code and two paired Macs">
</p>

## Claude Desktop too

Connect Claude Desktop and its Code tab goes through Switcher: switching the
Claude account switches Desktop too, without a restart. Or pick an account for
one conversation and leave the rest where they are.

<p align="center">
  <img src="docs/screenshots/settings-desktop.png" width="760" alt="Claude Desktop settings: each conversation with its own account">
</p>

## Your agents can run it

A bundled skill teaches Claude Code, Codex and other agents to drive
Switcher: "which account am I on?", "keep 10% on my work account", "what's
eating my server?". It never spends a banked reset or removes anything you did
not ask for.

<p align="center">
  <img src="docs/screenshots/agent.png" alt="Claude Code asked to keep 10% on the work account: it uses the Switcher skill, runs switcher limit, and explains what will happen">
</p>

## Every token, for all time

The Usage tab prices what your CLIs spent, per day, model and computer.
Insights keeps its own archive, so nothing disappears when the CLIs delete
their logs: streaks, a heatmap, your busiest hours, and how fast each account
drains.

<p align="center">
  <img src="docs/screenshots/insights.png" width="760" alt="Insights: lifetime totals, streaks and an activity heatmap">
</p>

## And the rest

<table>
  <tr>
    <td width="50%"><img src="docs/screenshots/usage.png" alt="Usage tab with daily cost per provider and a breakdown per model"><br><sub><b>Costs and tokens.</b> From your CLIs' own logs.</sub></td>
    <td width="50%"><img src="docs/screenshots/load.png" alt="The Load page: CPU, memory and GPU with their history, and the apps using them"><br><sub><b>Load.</b> What is using your Mac or the host, by app.</sub></td>
  </tr>
</table>

Also: a menu bar with usage, limits and load at a glance; Switcher on your
phone over Tailscale; keep the Mac awake for long runs, even with the lid
closed; a Linux build with a tray icon; reset alerts; and account emails
blurred until you hover.

## Install

**Mac:** download
[Install Switcher](https://github.com/00xmario/switcher/releases/latest/download/Install-Switcher.dmg),
double-click **Install Switcher**, then follow its window: macOS asks you to
approve it once in **Privacy & Security** because Switcher is free and not
notarized. **Terminal, or Linux:**

```sh
curl -fsSL https://raw.githubusercontent.com/00xmario/switcher/main/install.sh | sh
```

Updates install themselves from the menu or the dashboard. macOS 13+ and
Linux. More in [installing Switcher](docs/install.md).

## Quick start

1. **Add accounts:** **Add account** in the dashboard, or `switcher login claude`.
2. **Switch:** **Use in Claude Code**, or `switcher use work@example.com`.
3. **Point Codex at Switcher**, once: `switcher setup codex`.
4. **Share with your other Macs:** `switcher connect <host> --code <code>`.

## Command line

```sh
switcher status                      # accounts, usage, sharing, Claude Desktop
switcher use work@example.com        # switch
switcher limit work@example.com 10   # keep 10% for the chat apps
switcher reset codex --yes           # spend a banked reset
switcher load                        # how busy each of your computers is
switcher load macbook --apps         # what is using one of them
switcher status --json               # for agents and scripts
```

Signing in works over SSH too. Everything is in the
[command line guide](docs/cli.md).

## Providers

| Provider | What Switcher does |
|---|---|
| **Claude** | Switches Claude Code's login and the proxy, by itself when an account runs out; banked resets; usage credits; Claude Desktop |
| **Codex** | Proxy for the Codex CLI, one-command setup, banked resets, credits |
| **Antigravity** | Gemini and Claude & GPT quotas; signs agy and the app in to the account you pick, never by itself |
| **Grok Build**, **OpenCode Go** | Proxy |
| **Gemini**, **GitHub Copilot** | Accounts and usage |

The full matrix is in [details](docs/details.md#providers-and-native-cli-readiness).

## Privacy

Local only by default: no account, no telemetry, prompts never read. Tokens
stay in `~/.switcher/` and requests go straight to the provider. Only your own
programs get in, sharing and the phone need a pairing code, and updates are
signed with a key kept away from GitHub. The full
[security model](docs/details.md#security-model) has the rest. Before removing
Switcher, [hand back to the providers](docs/install.md#before-you-remove-switcher).

## More

[Switcher in detail](docs/details.md) · [Linux](docs/linux.md) ·
[Command line](docs/cli.md) · [Sharing](docs/sharing.md) ·
[Phone](docs/phone.md) · [Claude Desktop](docs/desktop-relay-usage.md) ·
[All docs](docs/README.md)

Development: `make dev` serves the UI from `web/`; `make verify` runs every
check. Switcher is unofficial and not affiliated with Anthropic, OpenAI, xAI,
Google or GitHub. MIT licensed, see [LICENSE](LICENSE) and
[third-party notices](THIRD_PARTY_NOTICES.md).
