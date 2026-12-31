package main

import (
	"context"
	"fmt"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/builder"
)

const maxMCPReverseFrameBytes = 4 << 20 // 4 MiB

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	err := builder.ServeWithOptions(
		context.Background(),
		os.Stdin,
		os.Stdout,
		newMCPReverseEngine(),
		builder.ServeOptions{MaxFrameBytes: maxMCPReverseFrameBytes},
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mcp-reverse builder worker failed")
		os.Exit(1)
	}
}
