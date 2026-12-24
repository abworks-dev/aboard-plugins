package main

import (
	"context"
	"fmt"
	"os"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

var handlers = map[string]sdk.Handler{
	"external.knowledge.prepare-query": handlePrepareQuery,
	"external.knowledge.verify-result": handleVerifyResult,
	"external.knowledge.convert-dsl":   handleConvertDSL,
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := sdk.Serve(context.Background(), os.Stdin, os.Stdout, handlers); err != nil {
		fmt.Fprintln(os.Stderr, "external knowledge connector worker failed")
		os.Exit(1)
	}
}
