package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
	attachment "github.com/abworks-dev/aboard-plugins/knowledge/attachment-source-vtt"
)

const (
	documentContract = "aboard.knowledge.source/1"
	parserVersion    = "vtt/1"
	vttAdapter       = "aboard.knowledge.source.vtt.v1"
)

var errSourceRequest = errors.New("invalid VTT source request")

func handle(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginResult, error) {
	if frame.Operation != "source" || frame.Source == nil || frame.Index != nil || frame.Retrieval != nil {
		return knowledge.PluginResult{}, knowledge.ErrPluginProtocol
	}
	result := knowledge.PluginResult{
		Version: frame.Version, Operation: frame.Operation, Generation: frame.Generation,
		PackageDigest: frame.PackageDigest, ConfigurationDigest: frame.ConfigurationDigest,
		Status: "ok",
	}
	source, err := parseSource(ctx, frame)
	if err != nil {
		result.Status = "error"
		result.Error = err.Error()
		return result, nil
	}
	result.Source = &source
	if _, err := knowledge.EncodePluginFrame(result); err != nil {
		result.Source = nil
		result.Status = "error"
		result.Error = "VTT source result exceeds the Knowledge frame budget"
	}
	return result, nil
}

func parseSource(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginSourceResult, error) {
	in := frame.Source
	if frame.Version != knowledge.PluginProtocolVersion || !validID(frame.Generation) ||
		!validDigest(frame.PackageDigest) || !validDigest(frame.ConfigurationDigest) ||
		in.PackageDigest != frame.PackageDigest || in.ConfigDigest != frame.ConfigurationDigest {
		return knowledge.PluginSourceResult{}, errSourceRequest
	}
	if in.Kind != "vtt" || !validID(in.WorkspaceID) || !validID(in.PrincipalID) ||
		!validID(in.SourceID) || in.Version < 1 || !validDigest(in.InputDigest) || len(in.Raw) == 0 ||
		in.AllowedStart != 0 || in.AllowedEnd != len(in.Raw) ||
		in.Budget.MaxBytes < 0 || in.Budget.MaxResults < 0 || in.Budget.Timeout < 0 {
		return knowledge.PluginSourceResult{}, errSourceRequest
	}
	if in.Budget.MaxBytes > 0 && int64(len(in.Raw)) > in.Budget.MaxBytes {
		return knowledge.PluginSourceResult{}, attachment.ErrBudgetExceeded
	}
	if in.Budget.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(in.Budget.Timeout))
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return knowledge.PluginSourceResult{}, err
	}
	digest := sha256.Sum256(in.Raw)
	if hex.EncodeToString(digest[:]) != in.InputDigest {
		return knowledge.PluginSourceResult{}, errSourceRequest
	}

	maxCues := in.Budget.MaxResults
	if maxCues == 0 {
		// A zero limit leaves the parser's Knowledge document ceiling in force.
		maxCues = len(in.Raw)
	}
	parsed, err := attachment.ParseVTT(ctx, in.Raw, attachment.Budget{MaxBytes: len(in.Raw), MaxCues: maxCues})
	if err != nil {
		return knowledge.PluginSourceResult{}, err
	}
	units := make([]knowledge.PluginUnit, 0, len(parsed.Units))
	for _, unit := range parsed.Units {
		location := unit.Location
		units = append(units, knowledge.PluginUnit{
			ID: unit.ID, Text: unit.Text,
			Location: knowledge.PluginLocation{
				Kind: "subtitle-cue", CueOccurrence: location.CueOccurrence, CueID: location.CueID,
				StartMS: location.StartMS, EndMS: location.EndMS,
			},
		})
	}
	if err := ctx.Err(); err != nil {
		return knowledge.PluginSourceResult{}, err
	}
	return knowledge.PluginSourceResult{
		GenerationID: frame.Generation, SourceID: in.SourceID, Version: in.Version,
		InputDigest: in.InputDigest, PackageDigest: frame.PackageDigest, ConfigDigest: frame.ConfigurationDigest,
		Document: knowledge.PluginDocument{
			Contract: documentContract, Kind: "vtt", Adapter: vttAdapter,
			InputSHA256: parsed.InputSHA256, InputBytes: int64(parsed.InputBytes), Units: units,
		},
		ParserVersion: parserVersion, Summary: fmt.Sprintf("parsed %d subtitle cues", len(units)),
	}, nil
}

func validID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' ||
			char == '-' || char == '_' || char == '.') {
			return false
		}
	}
	return true
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
