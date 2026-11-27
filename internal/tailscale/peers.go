package tailscale

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// Peer represents a node discovered from the local Tailscale tailnet.
type Peer struct {
	ID           string    `json:"id"`
	HostName     string    `json:"hostname"`
	DNSName      string    `json:"dns_name"`
	OS           string    `json:"os"`
	TailscaleIPs []string  `json:"tailscale_ips"`
	IPv4         string    `json:"ipv4"`
	Tags         []string  `json:"tags,omitempty"`
	Online       bool      `json:"online"`
	Active       bool      `json:"active"`
	Self         bool      `json:"self"`
	Relay        string    `json:"relay,omitempty"`
	LastSeen     time.Time `json:"last_seen,omitempty"`
}

type peerStatusJSON struct {
	Self rawPeer            `json:"Self"`
	Peer map[string]rawPeer `json:"Peer"`
}

type rawPeer struct {
	ID           string    `json:"ID"`
	HostName     string    `json:"HostName"`
	DNSName      string    `json:"DNSName"`
	OS           string    `json:"OS"`
	TailscaleIPs []string  `json:"TailscaleIPs"`
	Tags         []string  `json:"Tags"`
	Online       bool      `json:"Online"`
	Active       bool      `json:"Active"`
	Relay        string    `json:"Relay"`
	LastSeen     time.Time `json:"LastSeen"`
}

// DiscoverOptions filters which tailnet peers are returned.
type DiscoverOptions struct {
	OnlyMacOS bool
	Tag       string
	Names     []string // Optional explicit allowlist of hostnames/DNS prefixes
}

// DiscoverPeers queries `tailscale status --json` and returns matching peers (including Self).
func DiscoverPeers(ctx context.Context, r execx.Runner, opts DiscoverOptions) ([]Peer, error) {
	tsBin, err := findTailscaleBin(r)
	if err != nil {
		return nil, err
	}
	res, err := r.Run(ctx, tsBin, "status", "--json")
	if err != nil {
		return nil, fmt.Errorf("tailscale status --json: %w (%s)", err, strings.TrimSpace(res.Stderr))
	}
	return ParsePeersJSON(res.Stdout, opts)
}

// ParsePeersJSON parses `tailscale status --json` into a sorted, filtered slice of Peers.
func ParsePeersJSON(raw string, opts DiscoverOptions) ([]Peer, error) {
	var parsed peerStatusJSON
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("parse tailscale status JSON: %w", err)
	}

	nameSet := map[string]bool{}
	for _, n := range opts.Names {
		if trimmed := strings.ToLower(strings.TrimSpace(n)); trimmed != "" {
			nameSet[trimmed] = true
		}
	}

	toPeer := func(rp rawPeer, isSelf bool) Peer {
		p := Peer{
			ID:           rp.ID,
			HostName:     rp.HostName,
			DNSName:      strings.TrimSuffix(rp.DNSName, "."),
			OS:           rp.OS,
			TailscaleIPs: rp.TailscaleIPs,
			Tags:         rp.Tags,
			Online:       rp.Online || isSelf,
			Active:       rp.Active,
			Self:         isSelf,
			Relay:        rp.Relay,
			LastSeen:     rp.LastSeen,
		}
		for _, ip := range rp.TailscaleIPs {
			if addr, err := netip.ParseAddr(ip); err == nil && addr.Is4() {
				p.IPv4 = ip
				break
			}
		}
		if p.IPv4 == "" && len(rp.TailscaleIPs) > 0 {
			p.IPv4 = rp.TailscaleIPs[0]
		}
		return p
	}

	matches := func(p Peer) bool {
		if p.HostName == "" && p.DNSName == "" {
			return false
		}
		if opts.OnlyMacOS && !strings.EqualFold(p.OS, "macOS") {
			return false
		}
		if opts.Tag != "" {
			want := opts.Tag
			if !strings.HasPrefix(want, "tag:") {
				want = "tag:" + want
			}
			found := false
			for _, t := range p.Tags {
				if strings.EqualFold(t, want) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		if len(nameSet) > 0 {
			shortDNS := strings.ToLower(strings.Split(p.DNSName, ".")[0])
			if !nameSet[strings.ToLower(p.HostName)] && !nameSet[shortDNS] && !nameSet[strings.ToLower(p.DNSName)] {
				return false
			}
		}
		return true
	}

	var peers []Peer
	selfPeer := toPeer(parsed.Self, true)
	if matches(selfPeer) {
		peers = append(peers, selfPeer)
	}
	for _, rp := range parsed.Peer {
		p := toPeer(rp, false)
		if matches(p) {
			peers = append(peers, p)
		}
	}

	sort.Slice(peers, func(i, j int) bool {
		if peers[i].Online != peers[j].Online {
			return peers[i].Online
		}
		return strings.ToLower(peers[i].HostName) < strings.ToLower(peers[j].HostName)
	})
	return peers, nil
}

// IsTailscaleOrLoopback returns true if ipStr is loopback (127.0.0.1/::1) or within
// Tailscale's CGNAT (100.64.0.0/10) or ULA (fd7a:115c:a1e0::/48) ranges.
func IsTailscaleOrLoopback(ipStr string) bool {
	addr, err := netip.ParseAddr(ipStr)
	if err != nil {
		return false
	}
	if addr.IsLoopback() {
		return true
	}
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	tsULA := netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	return cgnat.Contains(addr) || tsULA.Contains(addr)
}
