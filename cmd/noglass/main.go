package main

import (
	"os"

	"github.com/vaclavik-xyz/noglass/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		os.Exit(1)
	}
}
