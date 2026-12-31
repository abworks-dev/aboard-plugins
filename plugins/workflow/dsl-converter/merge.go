package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/dsl"
)

const (
	maxOutJSONRunes   = 65536
	maxStrippedRunes  = 16384
	maxMergeRecursion = 16
)

var (
	errInvalidInput = errors.New("invalid workflow dsl converter input")
	errOutputLimit  = errors.New("canonical output exceeds tool schema maxLength")
)

func digestHex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func marshalCanonicalBounded(v any, maxRunes int) (string, string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", "", err
	}
	text := string(raw)
	if utf8.RuneCountInString(text) > maxRunes {
		return "", "", errOutputLimit
	}
	return text, digestHex(raw), nil
}

// --- Action 2: template.merge.preview ---

type templateMergeInput struct {
	BaseJSON     *string `json:"baseJson"`
	LocalJSON    *string `json:"localJson"`
	UpstreamJSON *string `json:"upstreamJson"`
}

type mergeConflict struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	Base     any    `json:"base,omitempty"`
	Local    any    `json:"local,omitempty"`
	Upstream any    `json:"upstream,omitempty"`
}

type templateMergeOutput struct {
	MergedJSON         string `json:"mergedJson"`
	ConflictsJSON      string `json:"conflictsJson"`
	StrippedFieldsJSON string `json:"strippedFieldsJson"`
	MergeDigest        string `json:"mergeDigest"`
	ConflictCount      int    `json:"conflictCount"`
	StrippedFieldCount int    `json:"strippedFieldCount"`
	HasConflicts       bool   `json:"hasConflicts"`
	ApplyBlocked       bool   `json:"applyBlocked"`
}

func handleTemplateMergePreview(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var req templateMergeInput
	if err := sdk.DecodeStrictWithLimit(input, &req, maxConverterFrameBytes); err != nil ||
		req.BaseJSON == nil || req.LocalJSON == nil || req.UpstreamJSON == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid template.merge.preview request")
	}

	var rawBase, rawLocal, rawUpstream map[string]any
	if err := sdk.DecodeStrictWithLimit([]byte(*req.BaseJSON), &rawBase, maxConverterFrameBytes); err != nil || rawBase == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid baseJson")
	}
	if err := sdk.DecodeStrictWithLimit([]byte(*req.LocalJSON), &rawLocal, maxConverterFrameBytes); err != nil || rawLocal == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid localJson")
	}
	if err := sdk.DecodeStrictWithLimit([]byte(*req.UpstreamJSON), &rawUpstream, maxConverterFrameBytes); err != nil || rawUpstream == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid upstreamJson")
	}

	stripOpts := func(prefix string) dsl.StripOptions {
		return dsl.StripOptions{
			Prefix:                    prefix,
			DropUnsafePortableFields:  true,
			DropForbiddenTemplateKeys: true,
			RedactRawCredentials:      true,
			MaxDepth:                  maxMergeRecursion,
		}
	}
	cleanBase, strippedBase := dsl.StripSecretsWithOptions(rawBase, stripOpts("base"))
	cleanLocal, strippedLocal := dsl.StripSecretsWithOptions(rawLocal, stripOpts("local"))
	cleanUpstream, strippedUpstream := dsl.StripSecretsWithOptions(rawUpstream, stripOpts("upstream"))

	conflicts := make([]mergeConflict, 0)
	merged, err := mergeObjects(ctx, "", cleanBase, cleanLocal, cleanUpstream, &conflicts, 0)
	if err != nil {
		return nil, err
	}

	strippedList := make([]string, 0, len(strippedBase)+len(strippedLocal)+len(strippedUpstream))
	strippedList = append(strippedList, strippedBase...)
	strippedList = append(strippedList, strippedLocal...)
	strippedList = append(strippedList, strippedUpstream...)
	slices.Sort(strippedList)
	strippedList = slices.Compact(strippedList)

	mergedText, _, err := marshalCanonicalBounded(merged, maxOutJSONRunes)
	if err != nil {
		return nil, err
	}
	conflictsText, _, err := marshalCanonicalBounded(conflicts, maxOutJSONRunes)
	if err != nil {
		return nil, err
	}
	strippedText, _, err := marshalCanonicalBounded(strippedList, maxStrippedRunes)
	if err != nil {
		return nil, err
	}

	digestPayload, err := json.Marshal(struct {
		Merged    map[string]any  `json:"merged"`
		Conflicts []mergeConflict `json:"conflicts"`
		Stripped  []string        `json:"stripped"`
	}{
		Merged:    merged,
		Conflicts: conflicts,
		Stripped:  strippedList,
	})
	if err != nil {
		return nil, err
	}

	hasConflicts := len(conflicts) > 0
	return json.Marshal(templateMergeOutput{
		MergedJSON:         mergedText,
		ConflictsJSON:      conflictsText,
		StrippedFieldsJSON: strippedText,
		MergeDigest:        digestHex(digestPayload),
		ConflictCount:      len(conflicts),
		StrippedFieldCount: len(strippedList),
		HasConflicts:       hasConflicts,
		ApplyBlocked:       hasConflicts,
	})
}

func mergeObjects(
	ctx context.Context,
	prefix string,
	base, local, upstream map[string]any,
	conflicts *[]mergeConflict,
	depth int,
) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if depth > maxMergeRecursion {
		return nil, errInvalidInput
	}

	keySet := make(map[string]bool)
	for k := range base {
		keySet[k] = true
	}
	for k := range local {
		keySet[k] = true
	}
	for k := range upstream {
		keySet[k] = true
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	merged := make(map[string]any, len(keys))
	for _, k := range keys {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		bVal, inB := base[k]
		lVal, inL := local[k]
		uVal, inU := upstream[k]

		lEqB := inL == inB && (!inL || canonicalEqual(lVal, bVal))
		uEqB := inU == inB && (!inU || canonicalEqual(uVal, bVal))
		lEqU := inL == inU && (!inL || canonicalEqual(lVal, uVal))

		switch {
		case lEqU:
			if inL {
				merged[k] = lVal
			}
		case lEqB && !uEqB:
			if inU {
				merged[k] = uVal
			}
		case uEqB && !lEqB:
			if inL {
				merged[k] = lVal
			}
		default:
			if inL && inU {
				lMap, lIsMap := lVal.(map[string]any)
				uMap, uIsMap := uVal.(map[string]any)
				if lIsMap && uIsMap {
					var bMap map[string]any
					if inB {
						if bm, ok := bVal.(map[string]any); ok {
							bMap = bm
						}
					}
					if bMap == nil {
						bMap = map[string]any{}
					}
					child, err := mergeObjects(ctx, path, bMap, lMap, uMap, conflicts, depth+1)
					if err != nil {
						return nil, err
					}
					merged[k] = child
					continue
				}
			}
			kind := "modify-modify"
			switch {
			case !inB && inL && inU:
				kind = "add-add"
			case inB && inL && !inU:
				kind = "modify-delete"
			case inB && !inL && inU:
				kind = "delete-modify"
			}
			*conflicts = append(*conflicts, mergeConflict{
				Path:     path,
				Kind:     kind,
				Base:     bVal,
				Local:    lVal,
				Upstream: uVal,
			})
			if inL {
				merged[k] = lVal
			}
		}
	}
	return merged, nil
}

func canonicalEqual(a, b any) bool {
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ab, bb)
}
