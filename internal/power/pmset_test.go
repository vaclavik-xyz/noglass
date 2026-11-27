package power

import "testing"

func TestParseCustomAndLive(t *testing.T) {
	customSample := `Battery Power:
 lidwake              1
 sleep                1
 disksleep            10
AC Power:
 Sleep On Power Button 1
 autorestart          1
 sleep                0
 womp                 1
 disksleep            0
`
	ac, batt := ParseCustom(customSample)
	if ac["sleep"] != 0 || ac["autorestart"] != 1 || ac["Sleep On Power Button"] != 1 {
		t.Fatalf("unexpected AC parse: %+v", ac)
	}
	if batt["sleep"] != 1 || batt["lidwake"] != 1 {
		t.Fatalf("unexpected Battery parse: %+v", batt)
	}

	liveSample := `System-wide power settings:
 SleepDisabled		1
Currently in use:
 sleep                0 (sleep prevented by caffeinate)
 autorestart          1
`
	live := ParseKeyValues(liveSample)
	if live["SleepDisabled"] != 1 || live["sleep"] != 0 {
		t.Fatalf("unexpected live parse: %+v", live)
	}
}
