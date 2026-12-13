package main

import (
	"os"

	"github.com/daviribeiro/kura/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		os.Exit(1)
	}
}
