# Noodle for Windows

Desk-stretch reminders that pop up as a small card every so often (or, optionally, while Claude Code is working).
A Windows port of https://github.com/pcybriwsky/noodle (MIT).

## Download

**[Download NoodleSetup.exe](https://github.com/thewhale21/Noodle/releases/latest/download/NoodleSetup.exe)** (Windows 10/11, 64-bit)

Windows on ARM: [NoodleSetup-arm64.exe](https://github.com/thewhale21/Noodle/releases/latest/download/NoodleSetup-arm64.exe).
All versions and release notes: [Releases](https://github.com/thewhale21/Noodle/releases).

Windows may show a SmartScreen warning because the installer isn't code-signed. Click **More info**, then **Run anyway**.

## Install
Run `NoodleSetup.exe`. A short setup window asks how you'd like to be reminded (timer or Claude Code), how often,
when to keep quiet, what to focus on and which character you want, then installs for you only (no admin rights) into
`%LOCALAPPDATA%\Programs\Noodle`. Linking Claude Code is optional, and the setup shows the exact change to
`~\.claude\settings.json` (a backup is kept) before anything is written.

Silent flags: `/S` `/HOOKS` (also connect Claude Code) `/NOSTARTUP` `/D=C:\path` (Noodle gets its own `Noodle` folder there)
`/KEEP` (an update: leave settings, start-up choice and hooks alone) `/CLASSIC` (plain dialog boxes).

## Use
Tray icon: pause, show one now, **Settings...**. Everything is changed in the Settings window (reminders, stretches,
look and feel, Claude Code link, start-up, updates). It's saved to `~\.claude-posture\config.json`, which you can also
edit by hand. Opening Noodle again from the Start menu opens Settings.

## Updates
Settings > General > **Check for updates**. Noodle also checks GitHub about once a day (switch it off in the same place).
When a new version is out you can **Update now** or **Skip this version**. Updates come from this repository's GitHub
Releases (push a tag like `v0.3.1`), the repository must be public, and the download is checked against the release's
`.sha256` file before it runs. Settings are kept.

## Uninstall
Settings > Apps > Noodle, or `noodle.exe uninstall`. Hooks are removed from settings.json.

## Requirements and limits
- Needs Microsoft's WebView2, which is part of Windows 11 and on most Windows 10 PCs. If it's missing, Noodle offers Microsoft's download.
- Unsigned exe: SmartScreen will warn ("More info" > "Run anyway").
- Not ported: Noodle home window, drop-in entrance, calendar hold, film menu, claudeposture:// links.

## Build
`.\build.ps1` on Windows or `./build.sh` anywhere (Go 1.24, standard library only) -> `dist/NoodleSetup.exe` plus its `.sha256`.
The GitHub Action in `.github/workflows/build.yml` does the same on every push, and publishes a Release when you push a `v*` tag.
Preview the Settings or Setup page on any OS: `go run ./tools/uipreview -page settings` (or `-page setup`).
