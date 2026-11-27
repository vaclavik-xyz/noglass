# Day-0 Hardware Bootstrap Kit (No More Blind VoiceOver)

Apple Silicon MacBooks with dead/disconnected screens (especially 14"/16" M1 Pro/Max like **A2485**) often refuse to output Recovery or Setup Assistant to an external monitor. This kit solves Day-0 once for every salvaged board you acquire.

## 1. Deterministic Clean OS via DFU Restore (`dfu-restore.sh`)

From your working control Mac, connect a USB-C data cable to the **DFU port** of the broken MacBook (rear-left USB-C port nearest the hinge on A2485), enter DFU mode, and run:

```bash
./hardware/dfu-restore.sh /path/to/UniversalMac_26.x_Restore.ipsw
```

Caching one `.ipsw` locally avoids re-downloading ~15 GB for every salvaged MacBook and guarantees an identical Setup Assistant pane order.

## 2. RP2040 / ESP32-S3 USB HID Setup Key (`code.py`)

### Hardware (~$5)
- Raspberry Pi Pico / RP2040-Zero / ESP32-S3 with CircuitPython installed + `adafruit_hid` in `/lib/`.
- One momentary tactile button between **GP15** and **GND** (safety interlock so plugging the key into your own Mac never triggers typing).
- **USB-C to Gigabit Ethernet adapter** plugged into the target MacBook (crucial: wired DHCP skips the Wi-Fi selection screen).

### Workflow
1. Edit `ADMIN_PASSWORD` and `COUNTRY_PREFIX` at the top of [`code.py`](./code.py) and copy it to the `CIRCUITPY` drive.
2. Calibrate once on a Mac with a visible display for your exact macOS `.ipsw` build (Setup Assistant occasionally adds/removes one consent pane between major macOS releases).
3. On any screenless MacBook freshly booted into Setup Assistant:
   - Plug in **Power + USB-C Ethernet + HID Setup Key** (use the front-left USB-C port).
   - Hold the physical trigger button on the Pico for **1 second**.
   - Wait ~60 seconds until the Pico LED turns solid — `sshd` is now enabled on LAN.
4. From your main Mac, find the new MacBook's IP (`dns-sd -B _ssh._tcp` or your router DHCP table) and hand over to `noglass`:

```bash
noglass bootstrap admin@<lan-ip> \
  -f profiles/a2485-ci-node.yaml \
  --hostname a2485-01 \
  --tailscale-authkey "$TS_AUTHKEY"
```

Immediately after `noglass bootstrap` finishes, password SSH is disabled, your SSH keys + `tailscaled` LaunchDaemon + SMC battery cap + `noglass agent` are active, and the MacBook appears live in `noglass fleet` and `noglass serve`.
