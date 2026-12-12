# noglass

**Turn screenless MacBooks (*slabtops*) and headless Macs into reliable, power-managed, fleet-ready compute nodes.**

`noglass` is a single-binary Go CLI & node management toolkit built for power users running broken-display Apple Silicon MacBooks (like A2485 M1 Pro/Max, M1/M2 Air) as 24/7 SSH servers, homelab clusters, CI runners, or Apple Silicon compute nodes over Tailscale.

## Features (v0.3)

- **`noglass doctor`** — Headless *survivability audit* (PASS/WARN/FAIL): checks `pmset` sleep/lid/autorestart rules, `caffeinate` daemon, battery health & SMC charge cap, `tailscaled` system `LaunchDaemon` (`KeepAlive`), FileVault / macOS 26 Tahoe pre-boot SSH readiness, SSH hardening, Xcode CLT license, and NVMe SMART wear.
- **`noglass status`** — Clean hardware, power, battery (`AppleSmartBattery` cycles/health/watts/temp), Tailscale, and storage snapshot (with `--json`).
- **`noglass apply -f <profile.yaml>`** — Idempotent convergence from declarative YAML profiles (`--dry-run` supported).
- **`noglass bootstrap user@<ip> -f <profile.yaml>`** — Push `noglass` + profile (`/etc/noglass/profile.yaml`) over LAN SSH, apply the profile, install persistent `noglass agent` (`--install-agent=true`), and run `doctor` automatically.
- **`noglass agent run|install|uninstall`** — Persistent `LaunchDaemon` exposing a Tailscale/loopback-restricted HTTP+SSE API (`:9742`) plus the **Smart UPS watchdog** (webhook alerts on AC loss + automatic Tart VM stop + graceful host shutdown before battery depletion).
- **`noglass fleet` (alias `top`)** — Interactive Bubble Tea TUI discovering all macOS peers on your Tailscale tailnet with `--once`, `--json`, and remote `fleet doctor|limit|reboot --auth|display on|off`.
  - **Agentless mode:** `noglass fleet --inventory machines.tsv` shows exactly the machines in a TSV inventory (`name ip user os role managed [headless]`) and reads each one over plain `ssh <name>` when no agent answers: `noglass status --json` everywhere, `noglass doctor --json` on headless nodes. It needs no root and no daemon. `--ssh-extra '<cmd>'` runs one more command per node and lists its output lines as drift (for example a dotfiles check). `--transport agent|ssh|auto` forces one path. In the TUI, `s`/`Enter` opens an ssh session to the selected node.
- **`noglass serve`** — Single-binary embedded Control Plane Web Dashboard (`http://127.0.0.1:8742`) with live SSE fleet telemetry, survivability findings, Virtual Display toggles, Tart VM counts, and 1-click battery cap / reboot.
- **`noglass gui-helper` & `noglass display on|off|status`** — Aqua-session `LaunchAgent` with native Objective-C/cgo `CGVirtualDisplay` support for on-demand 1080p/4K HiDPI virtual monitors without a physical HDMI dummy plug.
- **`noglass tart status|clone|start|stop|delete`** — Headless Apple Silicon Tart VM orchestration with Apple EULA 2-macOS-VM guard and automatic UPS pre-shutdown protection.
- **`hardware/hid-bootstrap/` & `hardware/dfu-restore.sh`** — RP2040 / ESP32-S3 CircuitPython USB HID Setup Assistant runner + Apple Configurator DFU restore helper so you never have to click through Setup Assistant blindly via VoiceOver again.

## Quick Start

```bash
# Build for Apple Silicon (or `make build-all` for arm64 + amd64)
make build

# Inspect current Mac (read-only)
./bin/noglass status
./bin/noglass doctor

# Preview changes against a declarative profile (no system modifications)
./bin/noglass apply -f profiles/base-slabtop.yaml --dry-run

# Apply locally (requires root)
sudo ./bin/noglass apply -f profiles/base-slabtop.yaml

# Provision a newly rescued MacBook over LAN SSH from your main Mac
./bin/noglass bootstrap admin@192.168.1.42 \
  -f profiles/a2485-ci-node.yaml \
  --hostname a2485-01 \
  --tailscale-authkey "$TS_AUTHKEY"
```

## Profiles

Starter profiles live in [`profiles/`](./profiles/):
- `profiles/base-slabtop.yaml` — Balanced 24/7 headless MacBook (70% battery cap, Tailscale system daemon, SSH hardened, desktop debloated).
- `profiles/a2485-ci-node.yaml` — Tuned for 16" M1 Pro/Max nodes running CI/Tart/build workloads.
- `profiles/homelab-ups.yaml` — Maximum battery longevity (60% cap + UPS thresholds).

### Battery charge limit

For a MacBook on AC 24/7, set `battery.charge_limit` to **60–70%**. 100→80% is
the big gain against calendar ageing and swelling, 80→70% is still noticeable,
and below ~60% you mostly lose reserve for the Smart UPS watchdog. noglass
enforces the cap through [`batt`](https://github.com/charlie0129/batt)
(`brew install batt && sudo brew services start batt`). Without it, `apply`
reports the limit as `NOT APPLIED` and exits non-zero. `doctor` reads what
actually holds the battery: a batt cap, the macOS 26 built-in Charge Limit
(min. 80%, reported as WARN when it differs from the profile), or Optimized
Battery Charging. Details are in [ARCHITECTURE.md](./ARCHITECTURE.md#battery-charge-limit).

### Device column

`fleet` and `serve` label every node with its hardware, e.g.
`MBP 14" M4 16/512` (family, size, chip, RAM/SSD). The full spec and the
identifiers (part number, A-number, serial) appear in the TUI detail pane
and on the dashboard card. Change the label with `--hw-format` or once per
machine with `NOGLASS_HW_FORMAT`, e.g.
`export NOGLASS_HW_FORMAT='{Family} {size} {year} · {chip} {cores} · {ram}/{ssd} · {serial}'`.
Run `noglass fleet --help` for all tokens.

### Battery history

The agent logs one battery snapshot per day (health, capacities, cycles,
temperatures) to `/Library/Application Support/noglass/battery-history.jsonl`.
`noglass battery history` lists it and fits the 30/90-day health and capacity
loss and cycles/day, or says there is not enough data yet. `fleet`/`serve` show
the trend per node (`BATT AGE`). See [ARCHITECTURE.md](./ARCHITECTURE.md#battery-history).

## Architecture & Roadmap

See [`ARCHITECTURE.md`](./ARCHITECTURE.md) for the full architecture (including v0.2 Tailscale fleet control plane / Smart UPS daemon and v0.3 on-demand `CGVirtualDisplay` + Tart VM orchestration + RP2040 Day-0 HID bootstrap).
