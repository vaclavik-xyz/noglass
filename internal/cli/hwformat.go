package cli

import (
	"os"

	"github.com/spf13/cobra"
	"github.com/vaclavik-xyz/noglass/internal/sysinfo"
)

// hardwareFormatEnv lets a machine set its preferred device label once (e.g.
// in ~/.zshrc.local) instead of passing --hw-format on every fleet/serve run.
const hardwareFormatEnv = "NOGLASS_HW_FORMAT"

func addHardwareFormatFlag(cmd *cobra.Command, dst *string) {
	cmd.Flags().StringVar(dst, "hw-format", "",
		"device label template (or "+hardwareFormatEnv+"), default `"+sysinfo.DefaultHardwareFormat+"`; tokens: "+
			"{family} {Family} {name} {size} {year} {chip} {cores} {gpu} {ram} {ssd} {model} {part} {a} {serial} {hostname}")
}

// resolveHardwareFormat picks the flag, then the environment, then the
// default, and rejects unknown tokens up front.
func resolveHardwareFormat(flag string) (string, error) {
	f := flag
	if f == "" {
		f = os.Getenv(hardwareFormatEnv)
	}
	if f == "" {
		f = sysinfo.DefaultHardwareFormat
	}
	return f, sysinfo.ValidateHardwareFormat(f)
}
