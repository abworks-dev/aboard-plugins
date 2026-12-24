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
	"demo.count":   count,
	"demo.summary": summary,
}

func main() {
	if err := sdk.Serve(context.Background(), os.Stdin, os.Stdout, handlers); err != nil {
		fmt.Fprintln(os.Stderr, "plugin worker failed")
		os.Exit(1)
	}
}

func count(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(input, &request); err != nil || request.Text == nil {
		return nil, errors.New("expected text string")
	}
	return json.Marshal(map[string]int{"count": utf8.RuneCountInString(*request.Text)})
}

func summary(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Count *json.Number `json:"count"`
	}
	if err := json.Unmarshal(input, &request); err != nil || request.Count == nil {
		return nil, errors.New("expected count number")
	}
	return json.Marshal(request)
}
