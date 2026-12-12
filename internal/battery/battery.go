package battery

import (
	"context"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/vaclavik-xyz/noglass/internal/execx"
)

// Info contains native AppleSmartBattery + pmset telemetry and charge-limit status.
type Info struct {
	Present           bool    `json:"present"`
	PowerSource       string  `json:"power_source"` // "AC Power", "Battery Power", or "" if unknown
	ExternalConnected bool    `json:"external_connected"`
	IsCharging        bool    `json:"is_charging"`
	Percent           int     `json:"percent"`
	CycleCount        int     `json:"cycle_count"`
	DesignCapacityMah int     `json:"design_capacity_mah,omitempty"`
	MaxCapacityMah    int     `json:"max_capacity_mah,omitempty"`
	HealthPercent     float64 `json:"health_percent,omitempty"`
	TempCelsius       float64 `json:"temp_celsius,omitempty"`
	VoltageV          float64 `json:"voltage_v,omitempty"`
	AmperageA         float64 `json:"amperage_a,omitempty"`
	PowerWatts        float64 `json:"power_watts,omitempty"`
	AdapterWatts      int     `json:"adapter_watts,omitempty"`
	// ChargeLimitPct is the cap enforced by noglass's backend (LimiterBackend, i.e. batt).
	ChargeLimitPct int    `json:"charge_limit_pct,omitempty"`
	LimiterBackend string `json:"limiter_backend,omitempty"`
	// OSChargeLimitPct is a cap macOS itself enforces (e.g. the macOS 26
	// built-in Charge Limit), read from powerd's policy plist.
	OSChargeLimitPct    int    `json:"os_charge_limit_pct,omitempty"`
	OSChargeLimitReason string `json:"os_charge_limit_reason,omitempty"`
	// DailyMinSoc/DailyMaxSoc are the gas gauge's raw state-of-charge range
	// for the current day (BatteryData). A narrow range on AC is evidence the
	// battery is being held, whoever holds it.
	DailyMinSoc int `json:"daily_min_soc,omitempty"`
	DailyMaxSoc int `json:"daily_max_soc,omitempty"`
	// NominalCapacityMah is the gas gauge's NominalChargeCapacity.
	NominalCapacityMah int `json:"nominal_capacity_mah,omitempty"`
	// Lifetime* come from BatteryData.LifetimeData and are kept raw because
	// Apple does not document the units. On a MacBook Pro M4 (macOS 26.7)
	// AverageTemperature=251 reads as 0.1 °C, MaximumTemperature=41 as °C and
	// TotalOperatingTime=19558 as hours (about 2.2 years for a late-2024 Mac).
	LifetimeAvgTemperature int `json:"lifetime_avg_temperature,omitempty"`
	LifetimeMaxTemperature int `json:"lifetime_max_temperature,omitempty"`
	LifetimeOperatingTime  int `json:"lifetime_operating_time,omitempty"`
}

// Inspect reads battery telemetry natively via `pmset -g batt` and `ioreg -rn AppleSmartBattery`,
// and checks whether a charge-limit backend (`batt`) is active.
func Inspect(ctx context.Context, r execx.Runner) Info {
	info := Info{}

	if res, err := r.Run(ctx, "pmset", "-g", "batt"); err == nil {
		parsePMSetBatt(res.Stdout, &info)
	}
	if res, err := r.Run(ctx, "ioreg", "-rn", "AppleSmartBattery"); err == nil {
		parseIORegBattery(res.Stdout, &info)
	}

	if ctrl := DetectController(r); ctrl != nil {
		info.LimiterBackend = ctrl.Name()
		// batt reports 100% when limiting is disabled; that is no limit.
		if lim, err := ctrl.GetLimit(ctx); err == nil && lim > 0 && lim < 100 {
			info.ChargeLimitPct = lim
		}
	}
	if info.Present {
		inspectOSLimit(ctx, r, &info)
	}

	return info
}

var (
	reBattPct      = regexp.MustCompile(`(\d+)%`)
	reIORegNum     = regexp.MustCompile(`^"([A-Za-z0-9_]+)"\s*=\s*(-?\d+)$`)
	reIORegBool    = regexp.MustCompile(`^"([A-Za-z0-9_]+)"\s*=\s*(Yes|No)$`)
	reAdapterWatts = regexp.MustCompile(`"Watts"\s*=\s*(\d+)`)
	reDailySoc     = regexp.MustCompile(`"Daily(Min|Max)Soc"\s*=\s*(\d+)`)
	reLifetimeData = regexp.MustCompile(`"LifetimeData"\s*=\s*\{([^{}]*)\}`)
	reLifetimeKey  = regexp.MustCompile(`"(AverageTemperature|MaximumTemperature|TotalOperatingTime)"\s*=\s*(\d+)`)
)

func parsePMSetBatt(out string, info *Info) {
	if strings.Contains(out, "'Battery Power'") {
		info.PowerSource = "Battery Power"
	} else if strings.Contains(out, "'AC Power'") {
		info.PowerSource = "AC Power"
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "InternalBattery") {
			info.Present = true
			if m := reBattPct.FindStringSubmatch(line); len(m) == 2 {
				if p, err := strconv.Atoi(m[1]); err == nil {
					info.Percent = p
				}
			}
			lower := strings.ToLower(line)
			if strings.Contains(lower, "; charging;") {
				info.IsCharging = true
			}
		}
	}
}

// parseSigned64 parses either a signed decimal integer or an Apple Silicon uint64
// two's-complement representation (e.g. 18446744073709550616 -> -1000).
func parseSigned64(s string) (int64, bool) {
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return v, true
	}
	if u, err := strconv.ParseUint(s, 10, 64); err == nil {
		return int64(u), true
	}
	return 0, false
}

func parseIORegBattery(out string, info *Info) {
	ints := map[string]int64{}
	bools := map[string]bool{}

	for _, line := range strings.Split(out, "\n") {
		trim := strings.TrimSpace(line)
		// Parse AdapterDetails inline watts if present
		if strings.HasPrefix(trim, `"AdapterDetails"`) {
			if m := reAdapterWatts.FindStringSubmatch(trim); len(m) == 2 {
				if w, err := strconv.Atoi(m[1]); err == nil {
					info.AdapterWatts = w
				}
			}
			continue
		}
		if strings.HasPrefix(trim, `"BatteryData"`) {
			for _, m := range reDailySoc.FindAllStringSubmatch(trim, -1) {
				v, _ := strconv.Atoi(m[2])
				if m[1] == "Min" {
					info.DailyMinSoc = v
				} else {
					info.DailyMaxSoc = v
				}
			}
			if m := reLifetimeData.FindStringSubmatch(trim); len(m) == 2 {
				for _, kv := range reLifetimeKey.FindAllStringSubmatch(m[1], -1) {
					v, _ := strconv.Atoi(kv[2])
					switch kv[1] {
					case "AverageTemperature":
						info.LifetimeAvgTemperature = v
					case "MaximumTemperature":
						info.LifetimeMaxTemperature = v
					case "TotalOperatingTime":
						info.LifetimeOperatingTime = v
					}
				}
			}
			continue
		}
		// Anchored ^...$ regex skips nested inline dictionaries like BatteryData={...}
		if m := reIORegNum.FindStringSubmatch(trim); len(m) == 3 {
			if v, ok := parseSigned64(m[2]); ok {
				if _, exists := ints[m[1]]; !exists {
					ints[m[1]] = v
				}
			}
			continue
		}
		if m := reIORegBool.FindStringSubmatch(trim); len(m) == 3 {
			if _, exists := bools[m[1]]; !exists {
				bools[m[1]] = (m[2] == "Yes")
			}
		}
	}

	if v, ok := bools["ExternalConnected"]; ok {
		info.ExternalConnected = v
	}
	if v, ok := bools["IsCharging"]; ok {
		info.IsCharging = v
	}

	designCap := ints["DesignCapacity"]
	rawMax := ints["AppleRawMaxCapacity"]
	if rawMax == 0 {
		rawMax = ints["NominalChargeCapacity"]
	}
	if rawMax == 0 {
		rawMax = ints["MaxCapacity"]
	}

	// Desktop Macs (e.g. Mac mini M4) expose a stub AppleSmartBattery with MaxCapacity=0.
	if designCap > 0 || rawMax > 100 {
		info.Present = true
	}
	if !info.Present {
		return
	}

	info.CycleCount = int(ints["CycleCount"])
	info.DesignCapacityMah = int(designCap)
	info.MaxCapacityMah = int(rawMax)
	info.NominalCapacityMah = int(ints["NominalChargeCapacity"])
	if designCap > 0 && rawMax > 0 {
		health := (float64(rawMax) / float64(designCap)) * 100.0
		if health > 100 {
			health = 100
		}
		info.HealthPercent = math.Round(health*10) / 10
	}

	if info.Percent == 0 && ints["CurrentCapacity"] > 0 && ints["MaxCapacity"] > 0 && ints["MaxCapacity"] <= 100 {
		info.Percent = int(ints["CurrentCapacity"])
	}

	// AppleSmartBattery reports Temperature in centi-degrees Celsius on Apple Silicon (e.g. 3015 = 30.15°C)
	// or deci-Kelvin on older Intel/ACPI batteries (e.g. 30315 = 30.0°C).
	if t := ints["Temperature"]; t > 0 {
		switch {
		case t > 20000:
			info.TempCelsius = math.Round((float64(t)/10.0-273.15)*10) / 10
		case t > 1000:
			info.TempCelsius = math.Round((float64(t)/100.0)*10) / 10
		default:
			info.TempCelsius = float64(t)
		}
	}

	if mv := ints["Voltage"]; mv > 0 {
		info.VoltageV = math.Round((float64(mv)/1000.0)*100) / 100
	}
	if ma := ints["InstantAmperage"]; ma != 0 {
		info.AmperageA = math.Round((float64(ma)/1000.0)*100) / 100
	}
	if info.VoltageV > 0 && info.AmperageA != 0 {
		info.PowerWatts = math.Round((info.VoltageV*info.AmperageA)*10) / 10
	}
}
