package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

var handlers = map[string]sdk.Handler{
	"hello.greet": greetHandler,
}

func greetHandler(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req struct {
		Name *string `json:"name"`
	}
	if err := sdk.DecodeStrict(input, &req); err != nil || req.Name == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "expected non-empty name string")
	}
	trimmed := strings.TrimSpace(*req.Name)
	if trimmed == "" || len(trimmed) > 128 {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "name must be 1..128 bytes")
	}
	greeting := "Hello, " + trimmed + "!"
	return json.Marshal(struct {
		Greeting  string `json:"greeting"`
		RuneCount int    `json:"runeCount"`
	}{
		Greeting:  greeting,
		RuneCount: utf8.RuneCountInString(greeting),
	})
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := sdk.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, handlers, sdk.ServeOptions{
		MaxFrameBytes: 1 << 20,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "hello-tool worker failed")
		os.Exit(1)
	}
}
