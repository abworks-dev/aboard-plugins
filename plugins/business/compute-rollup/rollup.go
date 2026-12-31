package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const (
	defaultMaxRetries      = 5
	minMaxRetries          = 1
	maxMaxRetries          = 8
	childPageLimit         = sdk.DeclarativeQueryMaxLimit // 100
	maxChildPagesPerParent = 20
	defaultBatchLimit      = 25
	maxBatchParents        = 50
	maxHostCallsBudget     = 220 // Well below sdk.MaxHostCallsPerInvocation (256)
)

var (
	identifierPattern  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	operationIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
)

// declarativeDataClient is the minimal subset of *sdk.StorageClient used by
// rollup execution, allowing direct deterministic unit testing as well as live
// Host-mediated wire execution.
type declarativeDataClient interface {
	GetRecord(ctx context.Context, params sdk.RecordsGetParams) (sdk.RecordsGetResult, error)
	QueryRecords(ctx context.Context, params sdk.RecordsQueryParams) (sdk.RecordsQueryResult, error)
	MutateRecordCAS(ctx context.Context, params sdk.RecordsMutateCASParams) (sdk.RecordsMutateCASResult, error)
}

type budgetedClient struct {
	inner declarativeDataClient
	calls int
	limit int
}

func newBudgetedClient(inner declarativeDataClient, limit int) *budgetedClient {
	if limit <= 0 || limit > maxHostCallsBudget {
		limit = maxHostCallsBudget
	}
	return &budgetedClient{inner: inner, limit: limit}
}

func (b *budgetedClient) consume() error {
	if b.calls >= b.limit {
		return sdk.NewToolError(sdk.CodeQuotaExceeded, "rollup host call budget exceeded")
	}
	b.calls++
	return nil
}

func (b *budgetedClient) GetRecord(ctx context.Context, params sdk.RecordsGetParams) (sdk.RecordsGetResult, error) {
	if err := b.consume(); err != nil {
		return sdk.RecordsGetResult{}, err
	}
	return b.inner.GetRecord(ctx, params)
}

func (b *budgetedClient) QueryRecords(ctx context.Context, params sdk.RecordsQueryParams) (sdk.RecordsQueryResult, error) {
	if err := b.consume(); err != nil {
		return sdk.RecordsQueryResult{}, err
	}
	return b.inner.QueryRecords(ctx, params)
}

func (b *budgetedClient) MutateRecordCAS(ctx context.Context, params sdk.RecordsMutateCASParams) (sdk.RecordsMutateCASResult, error) {
	if err := b.consume(); err != nil {
		return sdk.RecordsMutateCASResult{}, err
	}
	return b.inner.MutateRecordCAS(ctx, params)
}

type commonRollupInput struct {
	AppID         string  `json:"appId"`
	SourceAppID   string  `json:"sourceAppId,omitempty"`
	ParentTable   string  `json:"parentTable"`
	TargetField   string  `json:"targetField"`
	ChildTable    string  `json:"childTable"`
	RelationField string  `json:"relationField"`
	Op            string  `json:"op"`
	SourceField   string  `json:"sourceField,omitempty"`
	MultiplyField string  `json:"multiplyField,omitempty"`
	FilterField   string  `json:"filterField,omitempty"`
	FilterValue   *string `json:"filterValue,omitempty"`
	TargetKind    string  `json:"targetKind,omitempty"`
	Scale         *int    `json:"scale,omitempty"`
	EmptyValue    *string `json:"emptyValue,omitempty"`
	MaxRetries    *int    `json:"maxRetries,omitempty"`
	OperationID   string  `json:"operationId,omitempty"`
}

type recomputeRequest struct {
	commonRollupInput
	ParentKey string `json:"parentKey"`
}

type recomputeBatchRequest struct {
	commonRollupInput
	ParentKeys []string `json:"parentKeys,omitempty"`
	Limit      *int     `json:"limit,omitempty"`
	Offset     *int     `json:"offset,omitempty"`
}

type rollupConfig struct {
	AppID            string
	SourceAppID      string
	ParentTable      string
	TargetField      string
	ChildTable       string
	RelationField    string
	Op               string
	SourceField      string
	MultiplyField    string
	FilterField      string
	FilterValue      string
	TargetKind       string
	Scale            int
	EmptyValue       string
	HasExplicitEmpty bool
	MaxRetries       int
	OperationID      string
}

type recomputeResponse struct {
	AppID         string `json:"appId"`
	SourceAppID   string `json:"sourceAppId"`
	ParentTable   string `json:"parentTable"`
	ParentKey     string `json:"parentKey"`
	TargetField   string `json:"targetField"`
	TargetKind    string `json:"targetKind"`
	Op            string `json:"op"`
	Value         string `json:"value"`
	PreviousValue string `json:"previousValue"`
	Updated       bool   `json:"updated"`
	ParentVersion int64  `json:"parentVersion"`
	Attempts      int    `json:"attempts"`
	MatchedRows   int    `json:"matchedRows"`
	ScannedRows   int    `json:"scannedRows"`
	PagesScanned  int    `json:"pagesScanned"`
	OperationID   string `json:"operationId"`
}

type batchItemResult struct {
	ParentKey     string `json:"parentKey"`
	Status        string `json:"status"`
	Value         string `json:"value"`
	PreviousValue string `json:"previousValue"`
	ParentVersion int64  `json:"parentVersion"`
	Attempts      int    `json:"attempts"`
	MatchedRows   int    `json:"matchedRows"`
	ScannedRows   int    `json:"scannedRows"`
	ErrorCode     string `json:"errorCode"`
	ErrorMessage  string `json:"errorMessage"`
}

type recomputeBatchResponse struct {
	AppID          string            `json:"appId"`
	SourceAppID    string            `json:"sourceAppId"`
	ParentTable    string            `json:"parentTable"`
	TargetField    string            `json:"targetField"`
	TargetKind     string            `json:"targetKind"`
	Op             string            `json:"op"`
	TotalParents   int               `json:"totalParents"`
	UpdatedCount   int               `json:"updatedCount"`
	UnchangedCount int               `json:"unchangedCount"`
	FailedCount    int               `json:"failedCount"`
	HostCallsUsed  int               `json:"hostCallsUsed"`
	HasMoreParents bool              `json:"hasMoreParents"`
	Results        []batchItemResult `json:"results"`
}

func handleRecompute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req recomputeRequest
	if err := sdk.DecodeStrict(input, &req); err != nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid rollup.recompute input")
	}
	client := sdk.StorageFromContext(ctx)
	if client == nil {
		return nil, sdk.NewToolError(sdk.CodeStorageUnavailable, "host declarative data broker unavailable")
	}
	res, err := executeRecompute(ctx, client, req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func handleRecomputeBatch(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req recomputeBatchRequest
	if err := sdk.DecodeStrict(input, &req); err != nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid rollup.recompute-batch input")
	}
	client := sdk.StorageFromContext(ctx)
	if client == nil {
		return nil, sdk.NewToolError(sdk.CodeStorageUnavailable, "host declarative data broker unavailable")
	}
	res, err := executeRecomputeBatch(ctx, client, req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func executeRecompute(ctx context.Context, client declarativeDataClient, req recomputeRequest) (recomputeResponse, error) {
	if !validNonBlankText(req.ParentKey, 128) {
		return recomputeResponse{}, sdk.NewToolError(sdk.CodeInvalidInput, "parentKey must be a non-empty trimmed string")
	}
	cfg, err := validateCommonInput(req.commonRollupInput)
	if err != nil {
		return recomputeResponse{}, err
	}
	budgeted := newBudgetedClient(client, maxHostCallsBudget)
	return recomputeSingle(ctx, budgeted, cfg, req.ParentKey, cfg.OperationID)
}

func executeRecomputeBatch(ctx context.Context, client declarativeDataClient, req recomputeBatchRequest) (recomputeBatchResponse, error) {
	cfg, err := validateCommonInput(req.commonRollupInput)
	if err != nil {
		return recomputeBatchResponse{}, err
	}
	limit := defaultBatchLimit
	if req.Limit != nil {
		if *req.Limit < 1 || *req.Limit > maxBatchParents {
			return recomputeBatchResponse{}, sdk.NewToolError(sdk.CodeInvalidInput, "limit must be between 1 and 50")
		}
		limit = *req.Limit
	}
	offset := 0
	if req.Offset != nil {
		if *req.Offset < 0 {
			return recomputeBatchResponse{}, sdk.NewToolError(sdk.CodeInvalidInput, "offset must be >= 0")
		}
		offset = *req.Offset
	}

	budgeted := newBudgetedClient(client, maxHostCallsBudget)
	var (
		keys           []string
		hasMoreParents bool
	)

	if req.ParentKeys != nil {
		if len(req.ParentKeys) == 0 || len(req.ParentKeys) > maxBatchParents {
			return recomputeBatchResponse{}, sdk.NewToolError(sdk.CodeInvalidInput, "parentKeys must contain between 1 and 50 keys")
		}
		seen := make(map[string]struct{}, len(req.ParentKeys))
		keys = make([]string, 0, len(req.ParentKeys))
		for _, k := range req.ParentKeys {
			if !validNonBlankText(k, 128) {
				return recomputeBatchResponse{}, sdk.NewToolError(sdk.CodeInvalidInput, "parentKeys contains an invalid or empty key")
			}
			if _, dup := seen[k]; dup {
				return recomputeBatchResponse{}, sdk.NewToolError(sdk.CodeInvalidInput, "parentKeys contains duplicate key")
			}
			seen[k] = struct{}{}
			keys = append(keys, k)
		}
	} else {
		parentPage, err := budgeted.QueryRecords(ctx, sdk.RecordsQueryParams{
			AppID:  cfg.AppID,
			Table:  cfg.ParentTable,
			Offset: offset,
			Limit:  limit,
		})
		if err != nil {
			return recomputeBatchResponse{}, err
		}
		hasMoreParents = parentPage.HasMore
		keys = make([]string, 0, len(parentPage.Rows))
		for _, row := range parentPage.Rows {
			if len(keys) >= maxBatchParents {
				hasMoreParents = true
				break
			}
			if validNonBlankText(row.Key, 128) {
				keys = append(keys, row.Key)
			}
		}
	}

	results := make([]batchItemResult, 0, len(keys))
	updatedCount := 0
	unchangedCount := 0
	failedCount := 0

	for idx, key := range keys {
		if err := ctx.Err(); err != nil {
			return recomputeBatchResponse{}, err
		}
		itemOpPrefix := ""
		if cfg.OperationID != "" {
			itemOpPrefix = fmt.Sprintf("%s-i%d", cfg.OperationID, idx+1)
		}
		singleRes, err := recomputeSingle(ctx, budgeted, cfg, key, itemOpPrefix)
		if err != nil {
			if ctx.Err() != nil {
				return recomputeBatchResponse{}, ctx.Err()
			}
			code, msg := extractToolError(err)
			if code == sdk.CodePermissionDenied || code == sdk.CodeQuotaExceeded {
				return recomputeBatchResponse{}, sdk.NewToolError(code, msg)
			}
			failedCount++
			results = append(results, batchItemResult{
				ParentKey:     key,
				Status:        "failed",
				Value:         "",
				PreviousValue: "",
				ParentVersion: 0,
				Attempts:      0,
				MatchedRows:   0,
				ScannedRows:   0,
				ErrorCode:     code,
				ErrorMessage:  msg,
			})
			continue
		}
		status := "unchanged"
		if singleRes.Updated {
			status = "updated"
			updatedCount++
		} else {
			unchangedCount++
		}
		results = append(results, batchItemResult{
			ParentKey:     singleRes.ParentKey,
			Status:        status,
			Value:         singleRes.Value,
			PreviousValue: singleRes.PreviousValue,
			ParentVersion: singleRes.ParentVersion,
			Attempts:      singleRes.Attempts,
			MatchedRows:   singleRes.MatchedRows,
			ScannedRows:   singleRes.ScannedRows,
			ErrorCode:     "",
			ErrorMessage:  "",
		})
	}

	return recomputeBatchResponse{
		AppID:          cfg.AppID,
		SourceAppID:    cfg.SourceAppID,
		ParentTable:    cfg.ParentTable,
		TargetField:    cfg.TargetField,
		TargetKind:     cfg.TargetKind,
		Op:             cfg.Op,
		TotalParents:   len(keys),
		UpdatedCount:   updatedCount,
		UnchangedCount: unchangedCount,
		FailedCount:    failedCount,
		HostCallsUsed:  budgeted.calls,
		HasMoreParents: hasMoreParents,
		Results:        results,
	}, nil
}

func recomputeSingle(
	ctx context.Context,
	client declarativeDataClient,
	cfg rollupConfig,
	parentKey string,
	opPrefix string,
) (recomputeResponse, error) {
	for attempt := 1; attempt <= cfg.MaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return recomputeResponse{}, err
		}

		parentRes, err := client.GetRecord(ctx, sdk.RecordsGetParams{
			AppID: cfg.AppID,
			Table: cfg.ParentTable,
			Key:   parentKey,
		})
		if err != nil {
			return recomputeResponse{}, err
		}
		if !parentRes.Found || parentRes.Record == nil {
			return recomputeResponse{}, sdk.NewToolError(sdk.CodeNotFound, "parent record not found")
		}
		parent := parentRes.Record
		if parent.Version < 1 {
			return recomputeResponse{}, sdk.NewToolError(sdk.CodeStorageUnavailable, "parent record returned invalid version")
		}

		children, pagesScanned, err := scanChildRecords(ctx, client, cfg, parentKey)
		if err != nil {
			return recomputeResponse{}, err
		}

		computed, matchedRows, err := aggregateChildren(children, cfg)
		if err != nil {
			return recomputeResponse{}, err
		}

		prevVal := cellValue(parent.Cells, cfg.TargetField)
		if prevVal == computed {
			return recomputeResponse{
				AppID:         cfg.AppID,
				SourceAppID:   cfg.SourceAppID,
				ParentTable:   cfg.ParentTable,
				ParentKey:     parentKey,
				TargetField:   cfg.TargetField,
				TargetKind:    cfg.TargetKind,
				Op:            cfg.Op,
				Value:         computed,
				PreviousValue: prevVal,
				Updated:       false,
				ParentVersion: parent.Version,
				Attempts:      attempt - 1,
				MatchedRows:   matchedRows,
				ScannedRows:   len(children),
				PagesScanned:  pagesScanned,
				OperationID:   "",
			}, nil
		}

		expectedVersion := parent.Version
		attemptOpID := makeAttemptOperationID(opPrefix, attempt)
		mutRes, err := client.MutateRecordCAS(ctx, sdk.RecordsMutateCASParams{
			AppID:           cfg.AppID,
			Table:           cfg.ParentTable,
			Action:          sdk.RecordMutateActionPatch,
			Key:             parentKey,
			ExpectedVersion: &expectedVersion,
			Cells: map[string]string{
				cfg.TargetField: computed,
			},
			OperationID: attemptOpID,
		})
		if err != nil {
			if isConflictError(err) {
				continue
			}
			return recomputeResponse{}, err
		}

		committedOpID := mutRes.OperationID
		if committedOpID == "" {
			committedOpID = attemptOpID
		}
		committedVersion := mutRes.Version
		if committedVersion < 1 {
			committedVersion = parent.Version + 1
		}
		return recomputeResponse{
			AppID:         cfg.AppID,
			SourceAppID:   cfg.SourceAppID,
			ParentTable:   cfg.ParentTable,
			ParentKey:     parentKey,
			TargetField:   cfg.TargetField,
			TargetKind:    cfg.TargetKind,
			Op:            cfg.Op,
			Value:         computed,
			PreviousValue: prevVal,
			Updated:       true,
			ParentVersion: committedVersion,
			Attempts:      attempt,
			MatchedRows:   matchedRows,
			ScannedRows:   len(children),
			PagesScanned:  pagesScanned,
			OperationID:   committedOpID,
		}, nil
	}

	return recomputeResponse{}, sdk.NewToolError(sdk.CodeConflict, "rollup CAS retry budget exhausted")
}

func scanChildRecords(
	ctx context.Context,
	client declarativeDataClient,
	cfg rollupConfig,
	parentKey string,
) ([]sdk.DeclarativeRecord, int, error) {
	offset := 0
	pages := 0
	var rows []sdk.DeclarativeRecord

	for {
		if err := ctx.Err(); err != nil {
			return nil, pages, err
		}
		if pages >= maxChildPagesPerParent {
			return nil, pages, sdk.NewToolError(sdk.CodeQuotaExceeded, "child record scan exceeded maximum page budget")
		}
		page, err := client.QueryRecords(ctx, sdk.RecordsQueryParams{
			AppID:  cfg.SourceAppID,
			Table:  cfg.ChildTable,
			Field:  cfg.RelationField,
			Match:  parentKey,
			Offset: offset,
			Limit:  childPageLimit,
		})
		if err != nil {
			return nil, pages, err
		}
		pages++
		rows = append(rows, page.Rows...)
		if !page.HasMore {
			break
		}
		if len(page.Rows) == 0 {
			return nil, pages, sdk.NewToolError(sdk.CodeStorageUnavailable, "child record pagination made no progress")
		}
		offset += len(page.Rows)
	}
	return rows, pages, nil
}

func validateCommonInput(in commonRollupInput) (rollupConfig, error) {
	if !validNonBlankText(in.AppID, 64) {
		return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "appId must be a non-empty trimmed string")
	}
	sourceAppID := in.AppID
	if in.SourceAppID != "" {
		if !validNonBlankText(in.SourceAppID, 64) {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "sourceAppId must be a valid trimmed string")
		}
		sourceAppID = in.SourceAppID
	}
	if !identifierPattern.MatchString(in.ParentTable) {
		return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "parentTable must be a valid table identifier")
	}
	if !identifierPattern.MatchString(in.TargetField) {
		return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "targetField must be a valid field identifier")
	}
	if !identifierPattern.MatchString(in.ChildTable) {
		return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "childTable must be a valid table identifier")
	}
	if !identifierPattern.MatchString(in.RelationField) {
		return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "relationField must be a valid field identifier")
	}

	switch in.Op {
	case opSum, opAvg, opCount, opMin, opMax:
	default:
		return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "op must be one of sum, avg, count, min, max")
	}

	if in.Op == opCount {
		if in.SourceField != "" && !identifierPattern.MatchString(in.SourceField) {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "sourceField must be a valid field identifier")
		}
		if in.MultiplyField != "" {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "multiplyField is not supported for count")
		}
	} else {
		if !identifierPattern.MatchString(in.SourceField) {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "sourceField is required for numeric rollup ops")
		}
		if in.MultiplyField != "" && !identifierPattern.MatchString(in.MultiplyField) {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "multiplyField must be a valid field identifier")
		}
	}

	filterValue := ""
	if in.FilterField == "" {
		if in.FilterValue != nil && *in.FilterValue != "" {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "filterValue requires filterField")
		}
	} else {
		if !identifierPattern.MatchString(in.FilterField) {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "filterField must be a valid field identifier")
		}
		if in.FilterValue != nil {
			filterValue = *in.FilterValue
		}
	}

	targetKind := in.TargetKind
	if targetKind == "" {
		targetKind = targetKindDecimal
	}
	var scale int
	switch targetKind {
	case targetKindInteger:
		if in.Scale != nil && *in.Scale != 0 {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "integer targetKind only supports scale 0")
		}
		scale = 0
	case targetKindMoney:
		if in.Scale != nil && *in.Scale != 2 {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "money targetKind only supports scale 2")
		}
		scale = 2
	case targetKindDecimal:
		scale = maxDecimalScale
		if in.Scale != nil {
			if *in.Scale < 0 || *in.Scale > maxDecimalScale {
				return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "decimal scale must be between 0 and 6")
			}
			scale = *in.Scale
		}
	default:
		return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "targetKind must be integer, money, or decimal")
	}

	emptyValue, hasExplicitEmpty, err := resolveEmptyValue(in.EmptyValue, targetKind, scale)
	if err != nil {
		return rollupConfig{}, err
	}

	maxRetries := defaultMaxRetries
	if in.MaxRetries != nil {
		if *in.MaxRetries < minMaxRetries || *in.MaxRetries > maxMaxRetries {
			return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "maxRetries must be between 1 and 8")
		}
		maxRetries = *in.MaxRetries
	}

	if in.OperationID != "" && !operationIDPattern.MatchString(in.OperationID) {
		return rollupConfig{}, sdk.NewToolError(sdk.CodeInvalidInput, "operationId must match [a-zA-Z0-9._-] up to 64 characters")
	}

	return rollupConfig{
		AppID:            in.AppID,
		SourceAppID:      sourceAppID,
		ParentTable:      in.ParentTable,
		TargetField:      in.TargetField,
		ChildTable:       in.ChildTable,
		RelationField:    in.RelationField,
		Op:               in.Op,
		SourceField:      in.SourceField,
		MultiplyField:    in.MultiplyField,
		FilterField:      in.FilterField,
		FilterValue:      filterValue,
		TargetKind:       targetKind,
		Scale:            scale,
		EmptyValue:       emptyValue,
		HasExplicitEmpty: hasExplicitEmpty,
		MaxRetries:       maxRetries,
		OperationID:      in.OperationID,
	}, nil
}

func makeAttemptOperationID(prefix string, attempt int) string {
	if prefix == "" {
		return ""
	}
	return fmt.Sprintf("%s-a%d", prefix, attempt)
}

func isConflictError(err error) bool {
	var te *sdk.ToolError
	return errors.As(err, &te) && te != nil && te.Code == sdk.CodeConflict
}

func extractToolError(err error) (string, string) {
	var te *sdk.ToolError
	if errors.As(err, &te) && te != nil {
		sanitized := sdk.SanitizeToolError(te)
		return sanitized.Code, sanitized.Message
	}
	return sdk.CodeStorageUnavailable, "rollup execution failed"
}

func validNonBlankText(value string, maxRunes int) bool {
	if value == "" || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	if utf8.RuneCountInString(value) > maxRunes {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}
