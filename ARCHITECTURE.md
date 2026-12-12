# noglass — Architecture & Roadmap

`noglass` is a single-binary Go toolkit for turning screenless / broken-display MacBooks (*slabtops*) and headless Macs into reliable, power-managed, fleet-ready compute nodes.

## Design Principles

1. **Single Mach-O binary (`arm64` / `amd64`)** — zero Python/Node runtime dependencies on target MacBooks.
2. **Declarative & Idempotent** — node state is defined in versionable YAML profiles (`profiles/*.yaml`) and converged via `noglass apply`. Every mutating step supports `--dry-run`.
3. **MacBook-first hardware awareness** — treats the internal battery as a built-in UPS (SMC charge limiting to prevent swelling + AC-loss graceful shutdown) and audits real-world headless survivability (`noglass doctor`).
4. **Tailscale-native control plane** — enforces `tailscaled` as a pre-login `LaunchDaemon` (never relying on the GUI app). The node agent verifies both remote Tailscale/loopback IPs and the local Tailscale interface address, rejects browser `Origin` headers, requires `application/json`, and enforces a mandatory per-node Bearer token (constant-time compared) for all mutating endpoints.
5. **Web Dashboard defense-in-depth** — `noglass serve` enforces Host-header allowlisting (anti-DNS-rebinding), per-session CSRF tokens (`X-Noglass-CSRF`), Origin checks, and refuses non-loopback binds without `--dashboard-token`.
6. **Respect macOS session boundaries** — root `LaunchDaemon` handles hardware/network/VMs before login; an optional user `LaunchAgent` (`gui-helper`) handles `WindowServer`-bound features like on-demand `CGVirtualDisplay`.

## System Architecture

```text
+-----------------------------------------------------------------------+
|  Control Machine (Main Mac / Jump Host)                               |
|  - `noglass bootstrap user@<lan-ip> -f profile.yaml`  (Day-1 via SSH) |
|  - `noglass fleet` / `noglass serve`  (v0.2 TUI & embedded Web UI)    |
+-----------------------------------+-----------------------------------+
                                    |
                                    | Day-1: SSH/SCP
                                    | Day-2: Tailscale HTTPS + WhoIs auth
                                    v
+-----------------------------------------------------------------------+
|  Headless MacBook Node (e.g., A2485 M1 Pro, neptun, merkur)           |
|                                                                       |
|  +-----------------------------------------------------------------+  |
|  | `noglass agent` (LaunchDaemon, root, runs before user login)    |  |
|  |  - internal/power     : pmset profiles + caffeinate LaunchDaemon|  |
|  |  - internal/battery   : IOKit telemetry, SMC charge cap, UPS    |  |
|  |  - internal/tailscale : tailscaled LaunchDaemon + plist audit   |  |
|  |  - internal/system    : sshd drop-in, keys, desktop debloat     |  |
|  |  - internal/sysinfo   : Apple Silicon HW, macOS 26 FV, SMART    |  |
|  |  - internal/doctor    : survivability scoring & remediation     |  |
|  |  - internal/tart      : (v0.3) VM lifecycle & resource budget   |  |
|  +--------------------------------+--------------------------------+  |
|                                   | Unix domain socket (optional)     |
|  +--------------------------------v--------------------------------+  |
|  | `noglass gui-helper` (LaunchAgent, Aqua session — v0.3)         |  |
|  |  - On-demand CGVirtualDisplay (1080p/4K HiDPI)                  |  |
|  |  - Screen Sharing / RustDesk / Sunshine toggle                  |  |
|  +-----------------------------------------------------------------+  |
+-----------------------------------------------------------------------+
```

## Key macOS Technical Realities Handled by `noglass`

| Area | Failure Mode on Vanilla macOS | How `noglass` Handles It |
|---|---|---|
| **Lid / Power** | MacBook sleeps when lid is closed or no display is attached; stays off after power cut. | `pmset -a sleep 0 disablesleep 1 disksleep 0 autorestart 1 womp 1` + `/Library/LaunchDaemons/io.noglass.caffeinate.plist`. |
| **Battery Swelling** | 24/7 AC power at 100% degrades and swells Li-Ion cells within 1–2 years. | Enforces SMC charge cap (recommended 60–70%, see [Battery charge limit](#battery-charge-limit)) via `ChargeController` (`batt` backend in v0.1, native IOKit SMC in v0.2) + tracks cycle count, health %, and temp. |
| **Built-in UPS** | Power outage kills Mac mini instantly; MacBook can survive hours on battery. | Reads AC/battery state natively from `AppleSmartBattery`; v0.2 daemon triggers webhook on AC loss and graceful shutdown below threshold. |
| **Tailscale Pre-Login** | GUI Tailscale app exits when no user is logged in; unreachable after reboot. | Audits and provisions open-source `tailscaled` as a system `LaunchDaemon` with `KeepAlive: true` and pre-auth key support. |
| **FileVault Reboot Trap** | FileVault locks disk pre-boot, blocking `tailscaled`. | Detects macOS 26 (Tahoe) Apple Silicon native pre-boot SSH unlock support vs. older macOS; warns clearly and recommends `fdesetup authrestart` or Tahoe pre-boot SSH + LAN subnet router. |
| **WindowServer Boundary** | `CGVirtualDisplay` fails inside root `LaunchDaemon`. | Explicitly separated into a user-session `gui-helper` (`LaunchAgent`) controlled over a Unix socket in v0.3. |

## Battery charge limit

**Why and how much.** Calendar ageing of a Li-ion cell is driven mainly by its
state of charge and temperature, not by cycles, and a 24/7 node is plugged in
all the time. Capping at 80% instead of 100% is the big win; 80→70% is still a
noticeable gain; below ~60% the extra benefit is small while it eats the
reserve the Smart UPS watchdog needs to ride out an outage and shut down
cleanly. **Recommended range: 60–70%** (`base-slabtop` 70%, `homelab-ups` 60%).
`battery.charge_limit` must stay above `ups_mode.warn_at_percent`.

**Enforcement.** `apply` / `battery limit` drive the `batt` backend
(`ChargeController`), then read the cap back from `batt status`; a cap that
does not read back (e.g. the batt daemon is not running) is an error. When no
backend exists and none can be installed, `apply` finishes the other steps,
lists the limit under `NOT APPLIED` and exits non-zero, so a profile with
`charge_limit` never looks converged while the battery charges to 100%.

**One classification.** `battery.Info.EffectiveLimit()` is the only place
that decides who holds the battery. doctor uses it, and every serialized
`battery` object carries it as `effective_limit`, so `status --json`, the
agent API, `fleet`, the TUI and the `serve` dashboard render the same
answer.

**What doctor believes.** `battery.charge_limit` is judged from what the host
actually does (`internal/battery/limit.go`), compared with the profile target
(`doctor -f`, default `~/.config/noglass/profile.yaml`):

| Evidence | Source | Doctor |
|---|---|---|
| `batt status` upper limit < 100% | noglass | PASS at target (or ≤85% with no target), else WARN with both numbers |
| powerd policy `manualChargeLimit` | macOS 26 built-in Charge Limit (System Settings → Battery → Charging, 80–100%) | WARN with the number whenever the profile sets a target (noglass does not own it, even if it matches); PASS at ≤85% only with no target |
| other active powerd policy | e.g. Optimized Battery Charging | WARN: temporary, still tops up to 100% |
| on AC, not charging, SoC ≤95% and `DailyMaxSoc` ≤95% | observed, cause unknown | WARN with the observed level |
| none of the above | — | FAIL |

macOS stores its charge-control policies in
`/Library/Preferences/com.apple.powerd.charging.plist` (world-readable): a
binary plist whose `policies` blob is an NSKeyedArchiver array of
`ChargeCtrlPolicy` objects with `soclimit` and `reason`, owned by
`PowerUIAgent`. noglass decodes it without cgo (`internal/battery/bplist.go`)
and ignores it when its `bootSessionUUID` differs from
`sysctl kern.bootsessionuuid` (left over from a previous boot). The macOS
Charge Limit cannot go below 80%, which is why profiles below that still need
`batt`.

## Battery history

macOS keeps `pmset -g log` for only about a week, so ageing over months is
invisible without our own log. The agent (`internal/battery/history`) writes
one snapshot per host-local day, at start when today's record is missing and
then re-checks hourly. A same-day restart doesn't add a second record. Each
snapshot holds health %, max/design/nominal capacity (mAh), cycles,
temperature, SoC, DailyMin/MaxSoc, charging/AC state, adapter W and raw
`LifetimeData` (AverageTemperature, MaximumTemperature, TotalOperatingTime;
Apple does not document the units, observed as 0.1 °C, °C and hours).

- **Storage:** append-only JSON Lines at
  `/Library/Application Support/noglass/battery-history.jsonl` (0644, so
  `noglass battery history`/`status` need no sudo). JSONL over SQLite: ~400
  B/day (<2 MB per decade), no cgo or dependency, one `write` per day, a line
  torn by a power cut is skipped on read, and it is readable with `jq`.
  Records older than 10 years are pruned on append. Nothing leaves the host
  except through the authenticated agent API.
- **Trend:** least-squares slope of health and max capacity over the last 30
  and 90 days, plus cycles/day over the last 90 days. A window needs ≥70% of
  its length covered and one record per 3 days; otherwise it reports why
  instead of a number. A drop in cycle count or a change in design capacity
  marks a battery replacement, and the trend restarts from it.
  When the newest record is older than 2 days, the trend is `stale`
  (`stale 5d` everywhere it is shown) and doctor's `battery.history` check
  warns that the agent is not recording; a missing log warns as well.
- **Exposure:** `noglass battery history [--json] [--since 90d|YYYY-MM-DD]`,
  `GET /api/v1/battery/history?since=` on the agent, and `battery_trend` in
  `/api/v1/status` / `noglass status --json`. That gives `fleet` (agent or ssh)
  and `serve` a "BATT AGE" column (`-0.4%/30d`).

## Roadmap

### v0.1 — Bare-Metal Core, Doctor & SSH Bootstrap
- [x] Declarative YAML profiles (`profiles/base-slabtop.yaml`, `profiles/a2485-ci-node.yaml`, `profiles/homelab-ups.yaml`)
- [x] Native macOS hardware, battery (`AppleSmartBattery`), power (`pmset`), Tailscale, FileVault, and SMART inspection
- [x] `noglass status` (human-readable & `--json`)
- [x] `noglass doctor` (headless survivability audit: PASS / WARN / FAIL + exact fix commands)
- [x] `noglass apply -f <profile.yaml>` (idempotent system convergence with `--dry-run`)
- [x] `noglass battery` (detailed battery health/power telemetry + charge limit control)
- [x] `noglass bootstrap user@host -f <profile.yaml>` (remote SSH provisioning from your main Mac)

### v0.2 — Persistent Node Agent, Smart UPS & Fleet Control Plane
- [x] `noglass agent run|install|uninstall` (`LaunchDaemon`) exposing Tailscale-restricted HTTP+SSE API (`/healthz`, `/api/v1/status`, `/api/v1/doctor`, `/api/v1/events`, `/api/v1/battery/history`, remote battery limit & reboot/`fdesetup authrestart`)
- [x] Real-time Smart UPS watchdog (`internal/ups`: AC-loss detection, Discord/generic webhook alerts, automatic graceful shutdown below threshold)
- [x] Tailscale tailnet peer discovery & concurrent fleet client (`internal/fleet`)
- [x] `noglass fleet` / `noglass top` Bubble Tea TUI + `--once` / `--json` + remote `fleet doctor|limit|reboot`
- [x] `noglass serve` single-binary embedded Web Dashboard (SSE live stream, doctor findings, 1-click cap & reboot)
- [ ] (v0.2.x) Native Go/cgo Apple SMC read/write (`CHTE` / `CH0B` / `CH0C`) and `IOReport` power/thermal metrics (zero external binaries)

### v0.3 (Current, released as v0.3.0) — Virtual Display Helper, Tart Orchestration & Day-0 Hardware Key
- [x] `noglass gui-helper run|install` (`LaunchAgent` in Aqua session) + native Objective-C/cgo `CGVirtualDisplay` backend (`internal/display`) + `noglass display on|off|status` + remote `noglass fleet display <node> on|off`
- [x] `internal/tart` + `noglass tart status|clone|start|stop|delete` with Apple EULA 2-macOS-VM guard and automatic Smart UPS pre-shutdown VM stop hook
- [x] `noglass bootstrap --install-agent` persisting `/etc/noglass/profile.yaml` and installing `io.noglass.agent` in a single SSH pass
- [x] `hardware/hid-bootstrap/` RP2040 / ESP32-S3 CircuitPython USB HID Setup Assistant runner + `hardware/dfu-restore.sh` Apple Configurator DFU helper
