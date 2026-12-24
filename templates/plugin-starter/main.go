package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

var handlers = map[string]sdk.Handler{
	"metrics.count": countText,
}

func main() {
	if err := sdk.Serve(context.Background(), os.Stdin, os.Stdout, handlers); err != nil {
		fmt.Fprintln(os.Stderr, "plugin worker failed")
		os.Exit(1)
	}
}

func countText(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req struct {
		Text *string `json:"text"`
	}
	if err := sdk.DecodeStrict(input, &req); err != nil || req.Text == nil {
		return nil, errors.New("expected text string")
	}
	return json.Marshal(struct {
		Runes int `json:"runes"`
		Bytes int `json:"bytes"`
	}{
		Runes: utf8.RuneCountInString(*req.Text),
		Bytes: len(*req.Text),
	})
}
