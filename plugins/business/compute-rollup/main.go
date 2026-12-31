package main

import (
	"context"
	"fmt"
	"os"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const maxFrameBytes = 2 << 20 // 2 MiB (matches manifest.json maxFrameBytes)

var handlers = map[string]sdk.Handler{
	"rollup.recompute":       handleRecompute,
	"rollup.recompute-batch": handleRecomputeBatch,
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected command-line arguments")
		os.Exit(2)
	}
	if err := sdk.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, handlers, sdk.ServeOptions{
		MaxFrameBytes: maxFrameBytes,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "compute-rollup worker failed")
		os.Exit(1)
	}
}
