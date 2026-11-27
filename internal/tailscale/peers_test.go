package tailscale

import "testing"

func TestParsePeersJSONAndFilters(t *testing.T) {
	sample := `{
		"Self": {
			"ID": "self1",
			"HostName": "jupiter-m4mini",
			"DNSName": "jupiter-m4mini.tail.ts.net.",
			"OS": "macOS",
			"TailscaleIPs": ["100.100.1.1", "fd7a:115c:a1e0::1"],
			"Online": true
		},
		"Peer": {
			"p1": {
				"ID": "p1",
				"HostName": "neptun",
				"DNSName": "neptun.tail.ts.net.",
				"OS": "macOS",
				"TailscaleIPs": ["100.100.1.2"],
				"Tags": ["tag:noglass"],
				"Online": true
			},
			"p2": {
				"ID": "p2",
				"HostName": "merkur",
				"DNSName": "merkur.tail.ts.net.",
				"OS": "macOS",
				"TailscaleIPs": ["100.100.1.3"],
				"Online": false
			},
			"p3": {
				"ID": "p3",
				"HostName": "iphone",
				"DNSName": "iphone.tail.ts.net.",
				"OS": "iOS",
				"TailscaleIPs": ["100.100.1.4"],
				"Online": true
			}
		}
	}`

	macs, err := ParsePeersJSON(sample, DiscoverOptions{OnlyMacOS: true})
	if err != nil {
		t.Fatalf("ParsePeersJSON failed: %v", err)
	}
	if len(macs) != 3 {
		t.Fatalf("expected 3 macOS peers, got %d: %+v", len(macs), macs)
	}
	// Online peers sorted first
	if !macs[0].Online || !macs[1].Online || macs[2].Online {
		t.Fatalf("expected online peers sorted before offline: %+v", macs)
	}

	tagged, err := ParsePeersJSON(sample, DiscoverOptions{OnlyMacOS: true, Tag: "noglass"})
	if err != nil || len(tagged) != 1 || tagged[0].HostName != "neptun" {
		t.Fatalf("expected only tagged neptun, got %+v (err=%v)", tagged, err)
	}

	if !IsTailscaleOrLoopback("100.115.61.124") || !IsTailscaleOrLoopback("127.0.0.1") || IsTailscaleOrLoopback("192.168.1.10") {
		t.Fatal("IsTailscaleOrLoopback failed expected ranges")
	}
}
