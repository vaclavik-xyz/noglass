"""
noglass Day-0 USB HID Setup Assistant Runner (CircuitPython for RP2040 / ESP32-S3)

Solves the broken-screen Apple Silicon MacBook (e.g. A2485) Day-0 Catch-22:
macOS Setup Assistant often refuses to mirror to an external display, forcing blind
VoiceOver navigation. Plug a USB-C Ethernet dongle (skips Wi-Fi screen) + this
flashed RP2040/ESP32-S3 board into the MacBook, press the physical trigger button
(GP15 -> GND), and it deterministically completes Setup Assistant, opens Terminal,
and enables Remote Login (SSH) so `noglass bootstrap` can take over from your main Mac.

SAFETY: Never fires on plug-in! Requires holding the physical trigger button for 1s.
"""

import time
import board
import digitalio
import usb_hid
from adafruit_hid.keyboard import Keyboard
from adafruit_hid.keyboard_layout_us import KeyboardLayoutUS
from adafruit_hid.keycode import Keycode

# ---- USER CONFIGURATION (customize before flashing) ----
# IMPORTANT: Keep ADMIN_PASSWORD strictly alphanumeric (no y/z/symbols if non-US layout could activate)
# and select United States as Country (or switch keyboard to U.S.) so HID US scan codes match 1:1.
ADMIN_FULL_NAME = "Noglass Admin"
ADMIN_SHORT_NAME = "admin"
ADMIN_PASSWORD = "noglass2026boot"  # Temporary password; disable password auth via `noglass bootstrap`
COUNTRY_PREFIX = "United States"    # Ensures U.S. QWERTY layout so HID keycodes match 1:1
# Uses launchctl (works without Full Disk Access, unlike `systemsetup -setremotelogin on`),
# disables zsh history for this command, and emits a macOS chime/beep when SSH is ready.
ENABLE_SSH_COMMAND = (
    "HISTFILE=/dev/null; "
    f"printf '%s\\n' '{ADMIN_PASSWORD}' | sudo -S launchctl enable system/com.openssh.sshd && "
    "sudo launchctl bootstrap system /System/Library/LaunchDaemons/ssh.plist 2>/dev/null || "
    "sudo launchctl kickstart -k system/com.openssh.sshd; "
    "afplay /System/Library/Sounds/Glass.aiff"
)
# --------------------------------------------------------

# Physical safety trigger button: RP2040 uses GP15; ESP32-S3 boards fall back to IO15 / BOOT button.
TRIGGER_PIN = getattr(board, "GP15", getattr(board, "IO15", getattr(board, "BUTTON", None)))
if TRIGGER_PIN is None:
    raise RuntimeError("Configure TRIGGER_PIN for your board")

btn = digitalio.DigitalInOut(TRIGGER_PIN)
btn.direction = digitalio.Direction.INPUT
btn.pull = digitalio.Pull.UP

LED_PIN = getattr(board, "LED", getattr(board, "IO13", None))
led = None
if LED_PIN is not None:
    led = digitalio.DigitalInOut(LED_PIN)
    led.direction = digitalio.Direction.OUTPUT

kbd = Keyboard(usb_hid.devices)
layout = KeyboardLayoutUS(kbd)


def set_led(val):
    if led is not None:
        led.value = val


def blink(times=2, delay=0.12):
    for _ in range(times):
        set_led(True)
        time.sleep(delay)
        set_led(False)
        time.sleep(delay)


def tap(*keys, pause=0.35):
    kbd.send(*keys)
    time.sleep(pause)


def type_text(text, pause=0.35):
    layout.write(text)
    time.sleep(pause)


def wait_step(sec=2.0):
    set_led(True)
    time.sleep(sec * 0.5)
    set_led(False)
    time.sleep(sec * 0.5)


def run_setup_assistant_sequence():
    """
    Deterministic keyboard flow for macOS Sequoia (15) / Tahoe (26) Setup Assistant
    WITH WIRED ETHERNET CONNECTED (crucial: skips Wi-Fi selection screen).
    Always test once on a Mac with a visible display to verify timing for your exact IPSW build!
    """
    blink(4, 0.1)

    # 1. Language screen (default English selected) -> Continue
    tap(Keycode.ENTER, pause=2.5)

    # 2. Country or Region -> type prefix, Enter to select, Continue
    type_text(COUNTRY_PREFIX, pause=0.8)
    tap(Keycode.ENTER, pause=2.5)

    # 3. Written & Spoken Languages -> Continue
    tap(Keycode.ENTER, pause=2.0)

    # 4. Accessibility -> Not Now (Shift+Tab or Enter depending on focus)
    tap(Keycode.ENTER, pause=2.0)

    # 5. Data & Privacy -> Continue
    tap(Keycode.ENTER, pause=2.0)

    # 6. Migration Assistant -> Not Now (usually default or Tab)
    tap(Keycode.ENTER, pause=2.0)

    # 7. Apple Account -> Set Up Later (Tab twice -> Space -> Confirm Skip)
    tap(Keycode.TAB, pause=0.4)
    tap(Keycode.TAB, pause=0.4)
    tap(Keycode.SPACE, pause=1.5)
    # Confirm "Skip" modal
    tap(Keycode.TAB, pause=0.4)
    tap(Keycode.SPACE, pause=2.0)

    # 8. Terms and Conditions -> Agree -> Confirm Agree
    tap(Keycode.ENTER, pause=1.2)
    tap(Keycode.ENTER, pause=2.0)

    # 9. Create a Computer Account (Full Name, Account Name, Password, Verify, Hint)
    type_text(ADMIN_FULL_NAME, pause=0.4)
    tap(Keycode.TAB, pause=0.3)
    # Replace auto-generated short name
    tap(Keycode.COMMAND, Keycode.A, pause=0.2)
    type_text(ADMIN_SHORT_NAME, pause=0.4)
    tap(Keycode.TAB, pause=0.3)
    type_text(ADMIN_PASSWORD, pause=0.4)
    tap(Keycode.TAB, pause=0.3)
    type_text(ADMIN_PASSWORD, pause=0.4)
    tap(Keycode.TAB, pause=0.3)
    type_text("bootstrap", pause=0.4)
    tap(Keycode.ENTER, pause=8.0)  # Account creation takes a few seconds

    # 10. Post-account screens (Location / Analytics / Screen Time / Siri / Appearance)
    for _ in range(7):
        tap(Keycode.ENTER, pause=2.5)

    # Wait for Desktop / Finder to initialize
    wait_step(8.0)

    # 11. Open Spotlight -> Terminal -> enable Remote Login (SSH)
    tap(Keycode.COMMAND, Keycode.SPACE, pause=1.2)
    type_text("Terminal", pause=0.6)
    tap(Keycode.ENTER, pause=3.5)

    type_text(ENABLE_SSH_COMMAND, pause=0.5)
    tap(Keycode.ENTER, pause=2.0)

    # Solid LED + Glass.aiff chime indicates SSH is ready; run `noglass bootstrap` from your main Mac!
    set_led(True)


# Main loop: wait for physical trigger button press (held >= 0.8s)
blink(2, 0.2)
while True:
    if not btn.value:
        pressed_at = time.monotonic()
        while not btn.value:
            time.sleep(0.05)
            if time.monotonic() - pressed_at >= 0.8:
                run_setup_assistant_sequence()
                break
    time.sleep(0.05)
