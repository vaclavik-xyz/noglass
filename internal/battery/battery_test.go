package battery

import "testing"

func TestParseDesktopMacStubBattery(t *testing.T) {
	var info Info
	parsePMSetBatt("Now drawing from 'AC Power'\n", &info)
	parseIORegBattery(`
      "CurrentCapacity" = 0
      "MaxCapacity" = 0
      "IsCharging" = No
      "AdapterDetails" = {"FamilyCode"=0}
      "Voltage" = 0
      "CycleCount" = 0
      "ExternalConnected" = Yes
`, &info)

	if info.Present {
		t.Fatalf("expected desktop Mac stub AppleSmartBattery to report Present=false, got %+v", info)
	}
}

func TestParseMacBookA2485BatteryUint64Amperage(t *testing.T) {
	var info Info
	parsePMSetBatt(`Now drawing from 'Battery Power'
 -InternalBattery-0 (id=123456)	70%; discharging; 5:20 remaining present: true
`, &info)
	// Apple Silicon reports negative InstantAmperage as uint64 two's complement:
	// 18446744073709550616 == uint64(-1000) == -1.00 A
	parseIORegBattery(`
      "ExternalConnected" = No
      "IsCharging" = No
      "CycleCount" = 184
      "DesignCapacity" = 8693
      "AppleRawMaxCapacity" = 7824
      "CurrentCapacity" = 70
      "MaxCapacity" = 100
      "Temperature" = 3015
      "Voltage" = 12350
      "InstantAmperage" = 18446744073709550616
      "BatteryData" = {"CycleCount"=9999,"Voltage"=1000}
      "AdapterDetails" = {"Watts"=96,"FamilyCode"=0}
`, &info)

	if !info.Present {
		t.Fatal("expected Present=true for MacBook")
	}
	if info.Percent != 70 || info.CycleCount != 184 {
		t.Fatalf("unexpected percent/cycles (nested BatteryData must be ignored): %+v", info)
	}
	if info.AmperageA != -1.0 {
		t.Fatalf("expected -1.0A from uint64 two's complement InstantAmperage, got %.2fA", info.AmperageA)
	}
	if info.PowerWatts >= 0 {
		t.Fatalf("expected negative PowerWatts when discharging, got %.1fW", info.PowerWatts)
	}
	if info.HealthPercent < 89.9 || info.HealthPercent > 90.1 {
		t.Fatalf("expected ~90.0%% health, got %.1f%%", info.HealthPercent)
	}
	if info.AdapterWatts != 96 {
		t.Fatalf("expected 96W adapter, got %dW", info.AdapterWatts)
	}
	if info.TempCelsius < 30.0 || info.TempCelsius > 30.3 {
		t.Fatalf("expected ~30.15C, got %.2fC", info.TempCelsius)
	}
}

func TestParseBattLimit(t *testing.T) {
	out := `Battery status:
  Upper limit: 70%
  Lower limit: 68%
`
	if got := ParseBattLimit(out); got != 70 {
		t.Fatalf("expected 70, got %d", got)
	}
}
