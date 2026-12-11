package fleet

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
)

// InventoryNode is one machine from an explicit inventory file. With an
// inventory, the fleet view shows exactly these machines (named the way you
// address them over ssh) instead of every Tailscale peer.
type InventoryNode struct {
	Name     string // ssh alias / display name
	IP       string // Tailscale IPv4
	User     string
	OS       string // macos, linux, windows
	Role     string
	Managed  bool
	Headless bool
}

// ParseInventory reads a tab-separated inventory:
//
//	name  ip  user  os  role  managed  [headless]
//
// Blank lines and lines starting with '#' are skipped; "-" means empty.
// Only managed machines are returned (unmanaged ones are plain ssh targets
// without noglass/dotfiles, nothing to show).
func ParseInventory(r io.Reader) ([]InventoryNode, error) {
	var out []InventoryNode
	sc := bufio.NewScanner(r)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(raw) == "" || strings.HasPrefix(strings.TrimSpace(raw), "#") {
			continue
		}
		f := strings.Split(raw, "\t")
		if len(f) < 6 {
			return nil, fmt.Errorf("inventory line %d: want at least 6 tab-separated fields, got %d", line, len(f))
		}
		val := func(i int) string {
			if i >= len(f) {
				return ""
			}
			v := strings.TrimSpace(f[i])
			if v == "-" {
				return ""
			}
			return v
		}
		n := InventoryNode{
			Name:     val(0),
			IP:       val(1),
			User:     val(2),
			OS:       val(3),
			Role:     val(4),
			Managed:  val(5) == "true",
			Headless: val(6) == "true",
		}
		if n.Name == "" {
			return nil, fmt.Errorf("inventory line %d: empty name", line)
		}
		if n.Managed {
			out = append(out, n)
		}
	}
	return out, sc.Err()
}

// LoadInventory reads an inventory file from disk.
func LoadInventory(path string) ([]InventoryNode, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseInventory(f)
}
