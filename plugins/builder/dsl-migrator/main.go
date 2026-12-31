package main

import (
	"context"
	"fmt"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/builder"
)

const maxMigratorFrameBytes = 4 << 20 // 4 MiB

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	err := builder.ServeWithOptions(
		context.Background(),
		os.Stdin,
		os.Stdout,
		newMigratorEngine(),
		builder.ServeOptions{MaxFrameBytes: maxMigratorFrameBytes},
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dsl-migrator builder worker failed")
		os.Exit(1)
	}
}
