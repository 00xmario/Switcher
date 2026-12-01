# Installing Switcher

## On a Mac

Download
[Install Switcher](https://github.com/00xmario/switcher/releases/latest/download/Install-Switcher.dmg),
open it, and do what its window shows:

1. Double-click **Install Switcher**. macOS says it can't check the app:
   close that message without clicking **Move to Trash** (on macOS 15 and
   later, click **Done**).
2. Double-click **Privacy & Security** beside it, scroll down, click
   **Open Anyway** and confirm with your password (an administrator's, on
   a standard account).

The installer opens, shows what Switcher does, puts it in Applications,
adds the `switcher` command, teaches your AI agents to use it if you like
(`~/.agents/skills/switcher`), opens it at login if you like, and starts
it in the menu bar. Running it again updates or repairs an install, and it
never replaces a newer Switcher.

Why the extra step: macOS opens a downloaded app with a plain "Open" only
when its developer is in Apple's Developer Program ($99 a year) and has
each build notarized. Switcher is free and open source and is signed ad hoc
instead, so macOS has you approve the installer in System Settings, once.
The installer removes the download flag from the Switcher it installs, and
updates arrive through Switcher's own updater, which macOS does not flag,
so it does not ask again.

The installer carries the same Switcher.app as the release's
`Switcher_<version>.dmg`, byte for byte. It loads nothing from the
network, checks the copy's signature, version and server before anything
is replaced, swaps it in the way the updater does, and clears macOS's
download flag only on that copy. It never asks for a password unless
Switcher already sits in a folder you cannot change. A browser download
is checked by nothing automatically; its checksum is in the release's
signed `SHA256SUMS` if you want to check it yourself
([how](details.md#security-model)).

## From Terminal, or over SSH

```sh
curl -fsSL https://raw.githubusercontent.com/00xmario/switcher/main/install.sh | sh
```

The script installs the latest release into Applications, adds the
`switcher` command, on a first install adds the skill that teaches AI agents,
Claude Code included, to use Switcher (`~/.agents/skills/switcher`;
`SWITCHER_SKILL=0` skips it) and starts Switcher. A download with `curl` is
not flagged, so macOS does not ask.

Each release also carries `Switcher_<version>.dmg`, the app on its own,
which the updater and the script use. Dragged into Applications from a
browser download, it needs the flag cleared once:

```sh
xattr -dr com.apple.quarantine /Applications/Switcher.app
```

## On Linux

The same script installs `~/.local/bin/switcher`, starts it at login with a
systemd user service and opens its tray icon. The dashboard is the main UI
there; see [Switcher on Linux](linux.md) for what differs.

## Requirements

Switcher runs on macOS 13 or later, on Apple silicon and Intel Macs, and on
Linux. It lives in the menu bar and serves its dashboard on
<http://127.0.0.1:8787>. Turn on **Start at login** in its menu to keep it
around. To build from source (Go 1.27+): `make install`.

## Updates

When a new release is out, the menu bar icon shows a small arrow badge.
*Install update* in the menu or the dashboard downloads the new release
straight from GitHub, checks it and replaces the whole app, then Switcher
restarts by itself; the menu and the dashboard show a progress bar
meanwhile. It always installs the newest release, skipping any in between.
A Mac that uses another Mac's accounts can update that host from its own
menu or dashboard (see [sharing](sharing.md#updating-the-host)). No GitHub
account or command-line tools are needed. If Switcher sits in a folder you
cannot change, such as Applications on a standard account, macOS asks for an
administrator password. Versions up to 1.11 updated through the GitHub CLI
and fail on Macs without it; update those once with the install script
above.

## Before you remove Switcher

**Settings → Command line & tools → Hand back to the providers** (or the menu
bar's **Advanced** submenu, or `switcher hand-back on --yes`) undoes
Switcher's setup: Codex gets its previous provider back, Claude Desktop its
settings, sharing turns off, and Claude Code and Codex keep a login of their
own, so your tools talk to Anthropic and OpenAI directly and keep working
once Switcher is gone. Switcher then stops using its accounts entirely.
Turning it off again sets everything back up.
