package main

import (
	"context"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	xianyu "github.com/abworks-dev/aboard-plugins/business/xianyu"
)

func main() {
	if len(os.Args) != 1 || process.Serve(context.Background(), os.Stdin, os.Stdout, xianyu.Plugin()) != nil {
		os.Exit(1)
	}
}
