#!/usr/bin/env bash
set -euo pipefail

# Deterministic DFU restore helper for salvaged Apple Silicon MacBooks using Apple Configurator CLI (cfgutil).
# Usage: ./hardware/dfu-restore.sh /path/to/UniversalMac_Restore.ipsw

IPSW_PATH="${1:-}"

if ! command -v cfgutil >/dev/null 2>&1; then
  echo "error: cfgutil not found."
  echo "Install Apple Configurator from the Mac App Store, then run: Apple Configurator -> Install Automation Tools..."
  exit 1
fi

if [[ -z "$IPSW_PATH" || ! -f "$IPSW_PATH" ]]; then
  echo "Usage: $0 /path/to/UniversalMac_Restore.ipsw"
  echo "Tip: download once from https://ipsw.me/product/Mac and reuse locally across all salvaged MacBooks."
  exit 1
fi

echo "Checking for Apple Silicon Mac in DFU mode..."
cfgutil list

echo ""
read -r -p "Proceed to ERASE & RESTORE connected DFU Mac with $(basename "$IPSW_PATH")? [y/N] " confirm
if [[ ! "$confirm" =~ ^[Yy]$ ]]; then
  echo "Aborted."
  exit 0
fi

cfgutil restore --ipsw "$IPSW_PATH"
echo "DFU restore complete. Plug in USB-C Ethernet + noglass HID Setup Key, then run 'noglass bootstrap'."
