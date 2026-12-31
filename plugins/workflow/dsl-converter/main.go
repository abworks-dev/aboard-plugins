package main

import (
	"context"
	"fmt"
	"os"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const maxConverterFrameBytes = 4 << 20

var handlers = map[string]sdk.Handler{
	"dsl.convert-workflow":   handleConvertWorkflow,
	"template.merge.preview": handleTemplateMergePreview,
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := sdk.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, handlers, sdk.ServeOptions{
		MaxFrameBytes: maxConverterFrameBytes,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "workflow dsl converter worker failed")
		os.Exit(1)
	}
}
