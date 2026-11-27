package config

import (
	"path/filepath"
	"testing"
)

func TestLoadStarterProfiles(t *testing.T) {
	files := []string{
		"base-slabtop.yaml",
		"a2485-ci-node.yaml",
		"homelab-ups.yaml",
	}
	for _, f := range files {
		p, err := Load(filepath.Join("..", "..", "profiles", f))
		if err != nil {
			t.Fatalf("Load(%s) failed: %v", f, err)
		}
		if p.Name == "" {
			t.Errorf("%s: expected non-empty profile name", f)
		}
	}
}

func TestProfileValidation(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr bool
	}{
		{
			name: "invalid charge limit too low",
			yaml: "name: bad\nbattery:\n  charge_limit: 10\n",
			wantErr: true,
		},
		{
			name: "invalid ups thresholds",
			yaml: "name: bad\nbattery:\n  ups_mode:\n    enabled: true\n    warn_at_percent: 15\n    shutdown_at_percent: 20\n",
			wantErr: true,
		},
		{
			name: "invalid tailscale tag",
			yaml: "name: bad\nnetwork:\n  tailscale:\n    enabled: true\n    tags: [prod]\n",
			wantErr: true,
		},
		{
			name: "exceeds apple eula macos vm cap",
			yaml: "name: bad\nworkloads:\n  tart:\n    enabled: true\n    max_macos_vms: 3\n",
			wantErr: true,
		},
		{
			name: "valid minimal profile",
			yaml: "name: ok\nbattery:\n  charge_limit: 70\n",
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if (err != nil) != tc.wantErr {
				t.Fatalf("Parse() err=%v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}
