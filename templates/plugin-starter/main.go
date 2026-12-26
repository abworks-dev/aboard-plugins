package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

var handlers = map[string]sdk.Handler{
	"metrics.count":         countText,
	"metrics.analyze-batch": analyzeBatch,
	"metrics.memo-save":     saveMemo,
}

func main() {
	if err := sdk.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, handlers, sdk.ServeOptions{
		MaxFrameBytes: 2 << 20,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "plugin worker failed")
		os.Exit(1)
	}
}

func countText(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req struct {
		Text *string `json:"text"`
	}
	if err := sdk.DecodeStrict(input, &req); err != nil || req.Text == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "expected text string")
	}
	return json.Marshal(struct {
		Runes int `json:"runes"`
		Bytes int `json:"bytes"`
	}{
		Runes: utf8.RuneCountInString(*req.Text),
		Bytes: len(*req.Text),
	})
}

func analyzeBatch(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req struct {
		Options *struct {
			Trim bool `json:"trim"`
		} `json:"options"`
		Items []struct {
			Label  string  `json:"label"`
			Text   string  `json:"text"`
			Weight float64 `json:"weight"`
		} `json:"items"`
	}
	if err := sdk.DecodeStrict(input, &req); err != nil || req.Options == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "expected options and items")
	}
	type itemResult struct {
		Label string `json:"label"`
		Runes int    `json:"runes"`
		Bytes int    `json:"bytes"`
	}
	outItems := make([]itemResult, 0, len(req.Items))
	totalRunes := 0
	weightedSum := 0.0
	weightSum := 0.0
	for _, it := range req.Items {
		text := it.Text
		if req.Options.Trim {
			text = strings.TrimSpace(text)
		}
		r := utf8.RuneCountInString(text)
		totalRunes += r
		weightedSum += float64(r) * it.Weight
		weightSum += it.Weight
		outItems = append(outItems, itemResult{
			Label: it.Label,
			Runes: r,
			Bytes: len(text),
		})
	}
	weightedAvg := 0.0
	if weightSum > 0 {
		weightedAvg = math.Round((weightedSum/weightSum)*100) / 100
	}
	return json.Marshal(struct {
		Count           int          `json:"count"`
		TotalRunes      int          `json:"totalRunes"`
		WeightedAverage float64      `json:"weightedAverage"`
		Items           []itemResult `json:"items"`
	}{
		Count:           len(outItems),
		TotalRunes:      totalRunes,
		WeightedAverage: weightedAvg,
		Items:           outItems,
	})
}

func saveMemo(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req struct {
		Key  string `json:"key"`
		Note string `json:"note"`
	}
	if err := sdk.DecodeStrict(input, &req); err != nil || strings.TrimSpace(req.Key) == "" {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "expected non-empty key and note")
	}
	storage := sdk.StorageFromContext(ctx)
	if storage == nil {
		return nil, sdk.NewToolError(sdk.CodeStorageUnavailable, "host-mediated KV storage unavailable")
	}
	entry, err := storage.KVPutString(ctx, "memo:"+req.Key, req.Note, nil)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Key       string `json:"key"`
		Version   int64  `json:"version"`
		SizeBytes int64  `json:"sizeBytes"`
	}{
		Key:       entry.Key,
		Version:   entry.Version,
		SizeBytes: entry.SizeBytes,
	})
}
