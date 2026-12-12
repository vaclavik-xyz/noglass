package battery

import (
	"context"
	"errors"
	"strings"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// PowerdChargingPlist is where powerd persists active charge-control policies.
// On macOS 26 the built-in "Charge Limit" (System Settings → Battery →
// Charging) shows up here as an NSKeyedArchiver-encoded ChargeCtrlPolicy with
// reason "manualChargeLimit" and the cap in "soclimit", owned by PowerUIAgent.
// Observed on a MacBook Pro M4 (Mac16,1), macOS 26.7.3:
//
//	{reason: "manualChargeLimit", soclimit: 80, terminated: false, drain: true, ...}
//
// The file is world-readable, so doctor can read it without sudo.
const PowerdChargingPlist = "/Library/Preferences/com.apple.powerd.charging.plist"

// ReasonManualChargeLimit is powerd's policy reason for the user-set macOS Charge Limit.
const ReasonManualChargeLimit = "manualChargeLimit"

// OSChargePolicy is the strictest active macOS charge-control policy.
type OSChargePolicy struct {
	LimitPct int
	Reason   string
	// BootSession is the bootSessionUUID the file was written in; a value
	// that differs from the running kernel's means the policy may be stale.
	BootSession string
}

// ParsePowerdChargingPlist extracts the lowest active (non-terminated)
// soclimit below 100% from powerd's charging policy plist. ok=false means no
// limiting policy is present.
func ParsePowerdChargingPlist(data []byte) (pol OSChargePolicy, ok bool, err error) {
	root, err := parseBinaryPlist(data)
	if err != nil {
		return pol, false, err
	}
	outer, isMap := root.(map[string]any)
	if !isMap {
		return pol, false, errors.New("powerd charging plist: root is not a dictionary")
	}
	if s, isStr := outer["bootSessionUUID"].(string); isStr {
		pol.BootSession = s
	}
	raw, isData := outer["policies"].([]byte)
	if !isData {
		return pol, false, nil
	}
	archived, err := parseBinaryPlist(raw)
	if err != nil {
		return pol, false, err
	}
	arch, _ := archived.(map[string]any)
	objects, _ := arch["$objects"].([]any)
	for _, o := range objects {
		d, isMap := o.(map[string]any)
		if !isMap {
			continue
		}
		lim, hasLimit := d["soclimit"].(int64)
		if !hasLimit || lim <= 0 || lim >= 100 {
			continue
		}
		if term, _ := d["terminated"].(bool); term {
			continue
		}
		reason := ""
		switch v := d["reason"].(type) {
		case string:
			reason = v
		case bplistUID:
			if int(v) < len(objects) {
				reason, _ = objects[v].(string)
			}
		}
		if !ok || int(lim) < pol.LimitPct {
			pol.LimitPct = int(lim)
			pol.Reason = reason
			ok = true
		}
	}
	return pol, ok, nil
}

// inspectOSLimit reads macOS's own charge-control policy. Policies written in
// a previous boot session are ignored: powerd rewrites the file each boot and
// the owning agent (PowerUIAgent) may not be running yet.
func inspectOSLimit(ctx context.Context, r execx.Runner, info *Info) {
	data, err := r.ReadFile(PowerdChargingPlist)
	if err != nil {
		return
	}
	pol, ok, err := ParsePowerdChargingPlist(data)
	if err != nil || !ok {
		return
	}
	if pol.BootSession != "" {
		if res, err := r.Run(ctx, "sysctl", "-n", "kern.bootsessionuuid"); err == nil {
			if cur := strings.TrimSpace(res.Stdout); cur != "" && !strings.EqualFold(cur, pol.BootSession) {
				return
			}
		}
	}
	info.OSChargeLimitPct = pol.LimitPct
	info.OSChargeLimitReason = pol.Reason
}
