package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Profile defines the desired headless state of a MacBook / Mac node.
type Profile struct {
	Name        string          `yaml:"name" json:"name"`
	Description string          `yaml:"description,omitempty" json:"description,omitempty"`
	Hostname    string          `yaml:"hostname,omitempty" json:"hostname,omitempty"`
	Power       PowerConfig     `yaml:"power" json:"power"`
	Battery     BatteryConfig   `yaml:"battery" json:"battery"`
	Network     NetworkConfig   `yaml:"network" json:"network"`
	System      SystemConfig    `yaml:"system" json:"system"`
	Workloads   WorkloadsConfig `yaml:"workloads,omitempty" json:"workloads,omitempty"`
}

type PowerConfig struct {
	Sleep                  *bool `yaml:"sleep,omitempty" json:"sleep,omitempty"`
	DiskSleep              *bool `yaml:"disk_sleep,omitempty" json:"disk_sleep,omitempty"`
	DisplaySleep           *bool `yaml:"display_sleep,omitempty" json:"display_sleep,omitempty"`
	DisableLidSleep        *bool `yaml:"disable_lid_sleep,omitempty" json:"disable_lid_sleep,omitempty"`
	AutoRestartOnPowerLoss *bool `yaml:"autorestart_on_power_loss,omitempty" json:"autorestart_on_power_loss,omitempty"`
	WakeOnLAN              *bool `yaml:"wake_on_lan,omitempty" json:"wake_on_lan,omitempty"`
	TCPKeepAlive           *bool `yaml:"tcp_keepalive,omitempty" json:"tcp_keepalive,omitempty"`
	CaffeinateDaemon       *bool `yaml:"caffeinate_daemon,omitempty" json:"caffeinate_daemon,omitempty"`
}

type BatteryConfig struct {
	ChargeLimit int       `yaml:"charge_limit,omitempty" json:"charge_limit,omitempty"`
	UPSMode     UPSConfig `yaml:"ups_mode,omitempty" json:"ups_mode,omitempty"`
}

type UPSConfig struct {
	Enabled           bool   `yaml:"enabled" json:"enabled"`
	WarnAtPercent     int    `yaml:"warn_at_percent,omitempty" json:"warn_at_percent,omitempty"`
	ShutdownAtPercent int    `yaml:"shutdown_at_percent,omitempty" json:"shutdown_at_percent,omitempty"`
	WebhookURL        string `yaml:"webhook_url,omitempty" json:"webhook_url,omitempty"`
}

type NetworkConfig struct {
	Tailscale TailscaleConfig `yaml:"tailscale,omitempty" json:"tailscale,omitempty"`
}

type TailscaleConfig struct {
	Enabled   bool     `yaml:"enabled" json:"enabled"`
	Mode      string   `yaml:"mode,omitempty" json:"mode,omitempty"` // "system-daemon"
	SSH       bool     `yaml:"ssh" json:"ssh"`
	AcceptDNS bool     `yaml:"accept_dns" json:"accept_dns"`
	AuthKey   string   `yaml:"auth_key,omitempty" json:"auth_key,omitempty"`
	Tags      []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	Hostname  string   `yaml:"hostname,omitempty" json:"hostname,omitempty"`
}

type SystemConfig struct {
	SSH             SSHConfig     `yaml:"ssh,omitempty" json:"ssh,omitempty"`
	Debloat         DebloatConfig `yaml:"debloat,omitempty" json:"debloat,omitempty"`
	FileVaultPolicy string        `yaml:"filevault_policy,omitempty" json:"filevault_policy,omitempty"` // "warn", "tahoe-preboot-ssh", "off"
}

type SSHConfig struct {
	EnableRemoteLogin  *bool    `yaml:"enable_remote_login,omitempty" json:"enable_remote_login,omitempty"`
	PasswordAuth       *bool    `yaml:"password_auth,omitempty" json:"password_auth,omitempty"`
	ClientAliveSeconds int      `yaml:"client_alive_seconds,omitempty" json:"client_alive_seconds,omitempty"`
	AuthorizedKeys     []string `yaml:"authorized_keys,omitempty" json:"authorized_keys,omitempty"`
	AuthorizedKeysFrom string   `yaml:"authorized_keys_from,omitempty" json:"authorized_keys_from,omitempty"` // e.g., "github:username"
	TargetUser         string   `yaml:"target_user,omitempty" json:"target_user,omitempty"`
}

type DebloatConfig struct {
	DisableSpotlight      bool   `yaml:"disable_spotlight" json:"disable_spotlight"`
	DisableTimeMachine    bool   `yaml:"disable_time_machine" json:"disable_time_machine"`
	DisableScreenSaver    bool   `yaml:"disable_screen_saver" json:"disable_screen_saver"`
	DisableSiri           bool   `yaml:"disable_siri" json:"disable_siri"`
	AutoOSUpdates         string `yaml:"auto_os_updates,omitempty" json:"auto_os_updates,omitempty"` // "download-only", "off", "default"
	AcceptXcodeCLTLicense bool   `yaml:"accept_xcode_clt_license" json:"accept_xcode_clt_license"`
}

type WorkloadsConfig struct {
	Tart TartConfig `yaml:"tart,omitempty" json:"tart,omitempty"`
}

type TartConfig struct {
	Enabled    bool   `yaml:"enabled" json:"enabled"`
	MaxMacOSVM int    `yaml:"max_macos_vms,omitempty" json:"max_macos_vms,omitempty"`
	CacheDir   string `yaml:"cache_dir,omitempty" json:"cache_dir,omitempty"`
}

// BoolPtr returns a pointer to b.
func BoolPtr(b bool) *bool { return &b }

// BoolVal returns the dereferenced bool or fallback when nil.
func BoolVal(p *bool, fallback bool) bool {
	if p == nil {
		return fallback
	}
	return *p
}

// DefaultProfile returns a sensible baseline profile for a 24/7 headless MacBook.
func DefaultProfile() *Profile {
	return &Profile{
		Name:        "base-slabtop",
		Description: "Default 24/7 headless MacBook baseline",
		Power: PowerConfig{
			Sleep:                  BoolPtr(false),
			DiskSleep:              BoolPtr(false),
			DisplaySleep:           BoolPtr(false),
			DisableLidSleep:        BoolPtr(true),
			AutoRestartOnPowerLoss: BoolPtr(true),
			WakeOnLAN:              BoolPtr(true),
			TCPKeepAlive:           BoolPtr(true),
			CaffeinateDaemon:       BoolPtr(true),
		},
		Battery: BatteryConfig{
			ChargeLimit: 70,
			UPSMode: UPSConfig{
				Enabled:           true,
				WarnAtPercent:     30,
				ShutdownAtPercent: 15,
			},
		},
		Network: NetworkConfig{
			Tailscale: TailscaleConfig{
				Enabled:   true,
				Mode:      "system-daemon",
				SSH:       true,
				AcceptDNS: true,
			},
		},
		System: SystemConfig{
			SSH: SSHConfig{
				EnableRemoteLogin:  BoolPtr(true),
				PasswordAuth:       BoolPtr(true), // Set false only after configuring authorized_keys
				ClientAliveSeconds: 60,
			},
			Debloat: DebloatConfig{
				DisableSpotlight:   true,
				DisableTimeMachine: true,
				DisableScreenSaver: true,
				DisableSiri:        true,
				AutoOSUpdates:      "download-only",
			},
			FileVaultPolicy: "warn",
		},
	}
}

// Load reads, parses, and validates a YAML profile file.
func Load(path string) (*Profile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read profile %s: %w", path, err)
	}
	return Parse(raw)
}

// Parse decodes YAML bytes into a Profile and validates it.
func Parse(data []byte) (*Profile, error) {
	p := &Profile{}
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(p); err != nil {
		return nil, fmt.Errorf("parse profile YAML: %w", err)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

var validHostnameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

// Validate checks profile constraints, applies safe UPS defaults, and catches invalid values early.
func (p *Profile) Validate() error {
	if p.Hostname != "" && !validHostnameRe.MatchString(p.Hostname) {
		return fmt.Errorf("hostname %q must be 1-63 ASCII letters, digits, or hyphens (for scutil LocalHostName)", p.Hostname)
	}
	if p.Battery.ChargeLimit != 0 && (p.Battery.ChargeLimit < 20 || p.Battery.ChargeLimit > 100) {
		return fmt.Errorf("battery.charge_limit must be between 20 and 100 (or 0 to skip), got %d", p.Battery.ChargeLimit)
	}
	if p.Battery.UPSMode.Enabled {
		if p.Battery.UPSMode.WarnAtPercent == 0 {
			p.Battery.UPSMode.WarnAtPercent = 30
		}
		if p.Battery.UPSMode.ShutdownAtPercent == 0 {
			p.Battery.UPSMode.ShutdownAtPercent = 15
		}
		warn := p.Battery.UPSMode.WarnAtPercent
		shut := p.Battery.UPSMode.ShutdownAtPercent
		if shut < 5 || shut > 80 {
			return fmt.Errorf("battery.ups_mode.shutdown_at_percent must be between 5 and 80, got %d", shut)
		}
		if warn <= shut {
			return fmt.Errorf("battery.ups_mode.warn_at_percent (%d) must be greater than shutdown_at_percent (%d)", warn, shut)
		}
		if p.Battery.ChargeLimit != 0 && p.Battery.ChargeLimit <= warn {
			return fmt.Errorf("battery.charge_limit (%d) should be greater than battery.ups_mode.warn_at_percent (%d)", p.Battery.ChargeLimit, warn)
		}
	}
	if p.Network.Tailscale.Mode != "" && p.Network.Tailscale.Mode != "system-daemon" {
		return fmt.Errorf("network.tailscale.mode must be 'system-daemon', got %q", p.Network.Tailscale.Mode)
	}
	for _, tag := range p.Network.Tailscale.Tags {
		if !strings.HasPrefix(tag, "tag:") {
			return fmt.Errorf("tailscale tag %q must start with 'tag:'", tag)
		}
	}
	switch p.System.Debloat.AutoOSUpdates {
	case "", "download-only", "off", "default":
	default:
		return fmt.Errorf("system.debloat.auto_os_updates must be 'download-only', 'off', or 'default', got %q", p.System.Debloat.AutoOSUpdates)
	}
	switch p.System.FileVaultPolicy {
	case "", "warn", "tahoe-preboot-ssh", "off":
	default:
		return fmt.Errorf("system.filevault_policy must be 'warn', 'tahoe-preboot-ssh', or 'off', got %q", p.System.FileVaultPolicy)
	}
	if p.Workloads.Tart.MaxMacOSVM < 0 || p.Workloads.Tart.MaxMacOSVM > 2 {
		return fmt.Errorf("workloads.tart.max_macos_vms must be 0..2 (Apple EULA limit), got %d", p.Workloads.Tart.MaxMacOSVM)
	}
	return nil
}
