# Changelog

All notable changes to noglass. Versions follow [SemVer](https://semver.org/);
before 1.0, minor versions may break profiles or the agent API.

Nodes install noglass with `go install github.com/vaclavik-xyz/noglass/cmd/noglass@latest`,
which resolves to the newest tag. Changes merged to `main` reach them only
with the next tag.

## [v0.3.5] — 2026-12-13

### Fixed
- `tailscaled install-system-daemon` writes its LaunchDaemon plist with mode
  0700. A non-root `doctor` (as run by `fleet check`) could not read it and
  reported "Tailscale system daemon not configured"; a non-root dry-run
  planned a second install. An existing but unreadable plist now counts as an
  installed daemon, `doctor` warns that KeepAlive cannot be verified, and
  `apply` sets the plist to mode 0644.

## [v0.3.4] — 2026-12-13

### Added
- `doctor` check `remote.screen_sharing`: when Screen Sharing is enabled it
  reads the system TCC.db and fails if the screensharing agent lacks Screen
  Recording or Accessibility (PostEvent). Enabling the daemon via `launchctl`
  or ARD `kickstart` does not grant them on macOS 12.1+, so viewers log in and
  are then told Screen Sharing is disabled. Only the System Settings toggle at
  a console fixes it (SIP blocks TCC.db writes); the check says so. It warns
  when TCC.db is unreadable (no Full Disk Access).

### Fixed
- Tailscale running as a root `brew services` daemon
  (`/Library/LaunchDaemons/sh.brew.tailscale.plist`, current Homebrew label)
  was not recognised: `doctor` warned "system daemon not configured" and
  `apply` would run `install-system-daemon`, starting a second tailscaled.
- The TCC.db read is bounded to 5 s; without Full Disk Access `sqlite3` can
  block instead of failing.

## [v0.3.3] — 2026-12-12

### Fixed
- `fleet` showed "agent timeout" for nodes whose agent was up, and when it did
  get through it showed a half-empty snapshot (DEVICE `M4 16` instead of
  `MBP 14" M4 16/512`, BATTERY `desktop (AC)`). A status collection takes
  several seconds (`diskutil info disk0` alone ~5 s), longer than the fleet
  probe timeout of 2.5 s, and it ran on the request context: a client giving
  up cancelled it half way and the partial result was cached for the next
  poll. The agent now collects status and doctor on its own context, drops
  cut-short collections, serves the last complete value while refreshing in
  the background, shares one collection between concurrent requests and warms
  both at start. Before the first collection finishes, `/api/v1/status` and
  `/api/v1/doctor` answer 503.
- `battery_trend.age_days` and `stale` are always present in JSON; a fresh
  log (`0`, `false`) used to drop them.

## [v0.3.2] — 2026-12-12

### Added
- **Device identity and specs** for every node: marketing name ("MacBook Pro
  (14-inch, Nov 2024)"), chip with P/E CPU and GPU cores, RAM, SSD size, part
  number, A-number and serial number. They come from ioreg/sysctl (no
  network, no `system_profiler`) and appear in `status` (`host.hardware` in
  JSON), the TUI detail pane and the dashboard card.
- `DEVICE` column in `fleet --once`, the TUI and the dashboard card header,
  e.g. `MBP 14" M4 16/512`. The label is a template set with `--hw-format`
  on `fleet`/`serve` or `NOGLASS_HW_FORMAT`. Tokens: `{family} {Family}
  {name} {size} {year} {chip} {cores} {gpu} {ram} {ssd} {model} {part} {a}
  {serial} {hostname}`. Unknown tokens are rejected and missing values
  collapse cleanly.

### Changed
- The TUI `LOAD/RAM` column is now `LOAD`; RAM is part of the device label.

## [v0.3.1] — 2026-12-12

### Fixed
- The fleet TUI POWER column and the `serve` dashboard showed "no cap" /
  "NONE" when the macOS built-in Charge Limit held the battery. Every JSON
  `battery` object now carries `effective_limit` (`source`, `pct`, `label`)
  from the same classification doctor uses. The TUI, the `fleet` table and the
  dashboard render it: `cap 70%` (noglass/batt), `cap 80% macOS`,
  `held 80% macOS` (temporary macOS policy), `held 80%` (observed), and
  `no cap` only when nothing holds the battery.
- The battery trend no longer passes for current when the agent stopped
  recording. When the newest snapshot is older than 2 days, the trend is
  marked `stale` with `age_days` and labelled `stale 5d` in `battery history`,
  `battery_trend`, `BATT AGE` and the dashboard. doctor adds a
  `battery.history` check: WARN when the log is missing or stale.

## [v0.3.0] — 2026-12-12

First tagged release. It covers the initial v0.3 toolkit (`apply`, `doctor`,
`status`, `battery`, `bootstrap`, `agent` with the Smart UPS watchdog, `fleet`
TUI, `serve` dashboard, virtual display helper, Tart orchestration) and these
changes on top:

### Added
- **Battery history** (#5): the agent records one battery snapshot per day to
  `/Library/Application Support/noglass/battery-history.jsonl`.
  `noglass battery history` reports the 30/90-day health and capacity loss and
  cycles/day, and says when there is not enough data. The trend is served at
  `GET /api/v1/battery/history` and as `battery_trend` in status, and shows as
  `BATT AGE` in `fleet`/`serve`.
- **Agentless fleet over ssh** (#1): `fleet --inventory` with
  `--transport auto|agent|ssh` runs `noglass status`/`doctor` over one ssh
  round-trip and shows drift lines in the TUI.
- **tailscaled refresh** (#3): `apply` installs a daily LaunchDaemon that
  copies a newer Homebrew `tailscaled` over the system daemon copy.
- `doctor -f <profile>` (default `~/.config/noglass/profile.yaml`) to compare
  the live charge limit with `battery.charge_limit`.

### Changed
- **Charge limit reporting** (#4): `doctor` judges the cap from real data. It
  can be a batt cap, the macOS 26 built-in Charge Limit (read from powerd), a
  temporary macOS policy, or a battery observed holding below full on AC. The
  result is PASS, WARN with the number, or FAIL instead of "no batt = 100%".
  Recommended range is 60–70%.
- `status`, `battery status` and the `fleet` table show which source holds the
  cap (`cap` / `os-cap` / `held` / `no-cap`).
- `--version` and the agent report the module version from Go build info, so
  `go install …@v0.3.0` builds report `v0.3.0` (previously always
  `v0.1.0-dev`).

### Fixed
- `apply` with `battery.charge_limit` no longer passes when no backend (batt)
  is available. It lists the limit as `NOT APPLIED` and exits non-zero, and a
  set limit is read back from `batt status` (#4).
- Debloat keeps going after a failed step, and doctor no longer fails
  `autorestart` on MacBooks, which do not expose it (#2).
- Fleet drift check for agent nodes; a missing noglass is told apart from a
  failing one (#1).

[v0.3.5]: https://github.com/vaclavik-xyz/noglass/releases/tag/v0.3.5
[v0.3.4]: https://github.com/vaclavik-xyz/noglass/releases/tag/v0.3.4
[v0.3.3]: https://github.com/vaclavik-xyz/noglass/releases/tag/v0.3.3
[v0.3.2]: https://github.com/vaclavik-xyz/noglass/releases/tag/v0.3.2
[v0.3.1]: https://github.com/vaclavik-xyz/noglass/releases/tag/v0.3.1
[v0.3.0]: https://github.com/vaclavik-xyz/noglass/releases/tag/v0.3.0
