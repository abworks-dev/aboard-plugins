package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"os"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

// fakeDeclarativeStore is an in-memory declarative record store for testing
// pagination, CAS conflict retries, default-deny propagation, and batch limits.
type fakeDeclarativeStore struct {
	records        map[string]map[string]map[string]*sdk.DeclarativeRecord // app -> table -> key -> rec
	order          map[string]map[string][]string                          // app -> table -> ordered keys
	getCalls       int
	queryCalls     int
	queryOffsets   []int
	mutateCalls    int
	mutateOpIDs    []string
	mutateExpected []int64

	onGet    func(call int, params sdk.RecordsGetParams) (sdk.RecordsGetResult, bool, error)
	onQuery  func(call int, params sdk.RecordsQueryParams) (sdk.RecordsQueryResult, bool, error)
	onMutate func(call int, params sdk.RecordsMutateCASParams) (sdk.RecordsMutateCASResult, bool, error)
}

func newFakeDeclarativeStore() *fakeDeclarativeStore {
	return &fakeDeclarativeStore{
		records: map[string]map[string]map[string]*sdk.DeclarativeRecord{},
		order:   map[string]map[string][]string{},
	}
}

func (f *fakeDeclarativeStore) put(appID, table, key string, version int64, cells map[string]string) {
	if f.records[appID] == nil {
		f.records[appID] = map[string]map[string]*sdk.DeclarativeRecord{}
		f.order[appID] = map[string][]string{}
	}
	if f.records[appID][table] == nil {
		f.records[appID][table] = map[string]*sdk.DeclarativeRecord{}
	}
	if _, exists := f.records[appID][table][key]; !exists {
		f.order[appID][table] = append(f.order[appID][table], key)
	}
	cp := make(map[string]string, len(cells))
	maps.Copy(cp, cells)
	f.records[appID][table][key] = &sdk.DeclarativeRecord{
		Key:     key,
		Version: version,
		Cells:   cp,
	}
}

func (f *fakeDeclarativeStore) GetRecord(_ context.Context, params sdk.RecordsGetParams) (sdk.RecordsGetResult, error) {
	f.getCalls++
	if f.onGet != nil {
		if res, handled, err := f.onGet(f.getCalls, params); handled {
			return res, err
		}
	}
	tbl := f.records[params.AppID][params.Table]
	rec, ok := tbl[params.Key]
	if !ok || rec == nil {
		return sdk.RecordsGetResult{Found: false, AppID: params.AppID, Table: params.Table}, nil
	}
	cp := make(map[string]string, len(rec.Cells))
	maps.Copy(cp, rec.Cells)
	return sdk.RecordsGetResult{
		Found:    true,
		AppID:    params.AppID,
		Table:    params.Table,
		Revision: "1",
		Record: &sdk.DeclarativeRecord{
			Key:     rec.Key,
			Version: rec.Version,
			Cells:   cp,
		},
	}, nil
}

func (f *fakeDeclarativeStore) QueryRecords(_ context.Context, params sdk.RecordsQueryParams) (sdk.RecordsQueryResult, error) {
	f.queryCalls++
	f.queryOffsets = append(f.queryOffsets, params.Offset)
	if f.onQuery != nil {
		if res, handled, err := f.onQuery(f.queryCalls, params); handled {
			return res, err
		}
	}
	limit := params.Limit
	if limit == 0 {
		limit = sdk.DeclarativeQueryDefaultLimit
	}
	var matched []sdk.DeclarativeRecord
	for _, k := range f.order[params.AppID][params.Table] {
		rec := f.records[params.AppID][params.Table][k]
		if rec == nil {
			continue
		}
		if params.Field != "" && rec.Cells[params.Field] != params.Match {
			continue
		}
		cp := make(map[string]string, len(rec.Cells))
		maps.Copy(cp, rec.Cells)
		matched = append(matched, sdk.DeclarativeRecord{
			Key:     rec.Key,
			Version: rec.Version,
			Cells:   cp,
		})
	}
	total := len(matched)
	start := min(params.Offset, total)
	end := min(start+limit, total)
	page := matched[start:end]
	return sdk.RecordsQueryResult{
		AppID:    params.AppID,
		Table:    params.Table,
		Revision: "1",
		Total:    total,
		Rows:     page,
		HasMore:  end < total,
	}, nil
}

func (f *fakeDeclarativeStore) MutateRecordCAS(_ context.Context, params sdk.RecordsMutateCASParams) (sdk.RecordsMutateCASResult, error) {
	f.mutateCalls++
	f.mutateOpIDs = append(f.mutateOpIDs, params.OperationID)
	if params.ExpectedVersion != nil {
		f.mutateExpected = append(f.mutateExpected, *params.ExpectedVersion)
	}
	if f.onMutate != nil {
		if res, handled, err := f.onMutate(f.mutateCalls, params); handled {
			return res, err
		}
	}
	rec := f.records[params.AppID][params.Table][params.Key]
	if rec == nil {
		return sdk.RecordsMutateCASResult{}, sdk.NewToolError(sdk.CodeNotFound, "record not found")
	}
	if params.ExpectedVersion == nil || *params.ExpectedVersion != rec.Version {
		return sdk.RecordsMutateCASResult{}, sdk.NewToolError(sdk.CodeConflict, "version conflict")
	}
	for k, v := range params.Cells {
		rec.Cells[k] = v
	}
	rec.Version++
	cp := make(map[string]string, len(rec.Cells))
	maps.Copy(cp, rec.Cells)
	return sdk.RecordsMutateCASResult{
		AppID:       params.AppID,
		Table:       params.Table,
		Key:         rec.Key,
		Version:     rec.Version,
		Revision:    "2",
		OperationID: params.OperationID,
		Cells:       cp,
	}, nil
}

func (f *fakeDeclarativeStore) asHostCallHandler() sdk.HostCallHandler {
	return func(ctx context.Context, req sdk.HostCallRequest) (json.RawMessage, error) {
		switch req.Method {
		case sdk.MethodRecordsGet:
			var p sdk.RecordsGetParams
			if err := sdk.DecodeStrict(req.Params, &p); err != nil {
				return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid records.get params")
			}
			res, err := f.GetRecord(ctx, p)
			if err != nil {
				return nil, err
			}
			return json.Marshal(res)
		case sdk.MethodRecordsQuery:
			var p sdk.RecordsQueryParams
			if err := sdk.DecodeStrict(req.Params, &p); err != nil {
				return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid records.query params")
			}
			res, err := f.QueryRecords(ctx, p)
			if err != nil {
				return nil, err
			}
			return json.Marshal(res)
		case sdk.MethodRecordsMutateCAS:
			var p sdk.RecordsMutateCASParams
			if err := sdk.DecodeStrict(req.Params, &p); err != nil {
				return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid records.mutate_cas params")
			}
			res, err := f.MutateRecordCAS(ctx, p)
			if err != nil {
				return nil, err
			}
			return json.Marshal(res)
		default:
			return nil, sdk.NewToolError(sdk.CodePermissionDenied, "unsupported host call method")
		}
	}
}

func assertToolErrorCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected ToolError(%s), got nil", wantCode)
	}
	var te *sdk.ToolError
	if !errors.As(err, &te) || te == nil {
		t.Fatalf("expected *sdk.ToolError(%s), got %T: %v", wantCode, err, err)
	}
	if te.Code != wantCode {
		t.Fatalf("expected ToolError code %q, got %q (message=%q)", wantCode, te.Code, te.Message)
	}
}

func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

func TestMathParserAndRounding(t *testing.T) {
	validInputs := []struct {
		raw  string
		want string
	}{
		{"0", "0/1"},
		{"0.00", "0/1"},
		{"19.995", "3999/200"},
		{"0.1", "1/10"},
		{"-42.125", "-337/8"},
		{"999999999999.999999", "999999999999999999/1000000"},
	}
	for _, tc := range validInputs {
		got, err := parseDecimalExact(tc.raw)
		if err != nil {
			t.Fatalf("parseDecimalExact(%q) unexpected error: %v", tc.raw, err)
		}
		if got.String() != tc.want {
			t.Fatalf("parseDecimalExact(%q) = %s, want %s", tc.raw, got.String(), tc.want)
		}
	}

	invalidInputs := []string{
		"", " ", " 10", "10 ", "NaN", "Inf", "-Inf", "+Inf",
		"1e5", "1E-2", "-0", "-0.0", "-0.000", "+5", "01", ".5", "5.",
		"1/2", "0x10", "1,000", "1_000", "abc",
	}
	for _, bad := range invalidInputs {
		_, err := parseDecimalExact(bad)
		assertToolErrorCode(t, err, sdk.CodeInvalidInput)
	}

	// Verify exact half-away-from-zero rounding (NOT banker's rounding) and zero float drift.
	roundCases := []struct {
		num, den int64
		kind     string
		scale    int
		want     string
	}{
		{3 * 19995, 1000, targetKindMoney, 2, "59.99"},         // 59.985 -> 59.99
		{3, 10, targetKindMoney, 2, "0.30"},                    // 0.1 + 0.2 -> 0.30
		{3, 10, targetKindDecimal, 6, "0.3"},                   // strips trailing zeros
		{5, 2, targetKindInteger, 0, "3"},                      // 2.5 -> 3 (half away from zero)
		{7, 2, targetKindInteger, 0, "4"},                      // 3.5 -> 4
		{-5, 2, targetKindDecimal, 0, "-3"},                    // -2.5 -> -3
		{-4, 10_000_000, targetKindDecimal, 6, "0"},            // -0.0000004 -> "0", never "-0"
		{1, 3, targetKindDecimal, 6, "0.333333"},               // repeating fraction
		{2, 3, targetKindDecimal, 6, "0.666667"},               // repeating fraction rounds up
		{12345, 1000, targetKindDecimal, 2, "12.35"},           // 12.345 -> 12.35
		{999_999_999, 1, targetKindInteger, 0, "999999999"},    // max integer
		{999_999_999_999, 100, targetKindMoney, 2, "9999999999.99"}, // max money
	}
	for _, tc := range roundCases {
		got, err := formatTargetValue(big.NewRat(tc.num, tc.den), tc.kind, tc.scale)
		if err != nil {
			t.Fatalf("formatTargetValue(%d/%d, %s, %d) failed: %v", tc.num, tc.den, tc.kind, tc.scale, err)
		}
		if got != tc.want {
			t.Fatalf("formatTargetValue(%d/%d, %s, %d) = %q, want %q", tc.num, tc.den, tc.kind, tc.scale, got, tc.want)
		}
	}

	// Bounds failures (negative integer/money, overflow integer/money/decimal).
	boundFailures := []struct {
		r     *big.Rat
		kind  string
		scale int
	}{
		{big.NewRat(-1, 1), targetKindInteger, 0},
		{big.NewRat(1_000_000_000, 1), targetKindInteger, 0},
		{big.NewRat(-1, 100), targetKindMoney, 2},
		{big.NewRat(1_000_000_000_000, 100), targetKindMoney, 2},
		{new(big.Rat).SetFrac(big.NewInt(1_000_000_000_000), big.NewInt(1)), targetKindDecimal, 0},
		{new(big.Rat).SetFrac(big.NewInt(-1_000_000_000_000), big.NewInt(1)), targetKindDecimal, 6},
	}
	for _, tc := range boundFailures {
		_, err := formatTargetValue(tc.r, tc.kind, tc.scale)
		assertToolErrorCode(t, err, sdk.CodeInvalidInput)
	}
}

func TestRecomputeSumMultiplyFloatDriftAndFilter(t *testing.T) {
	store := newFakeDeclarativeStore()
	store.put("erp", "orders", "ORD-1", 1, map[string]string{"total_amount": "0.00"})
	store.put("erp", "order_items", "LI-1", 1, map[string]string{
		"order_key": "ORD-1", "status": "active", "quantity": "3", "unit_price": "19.995",
	})
	store.put("erp", "order_items", "LI-2", 1, map[string]string{
		"order_key": "ORD-1", "status": "cancelled", "quantity": "10", "unit_price": "100.00",
	})
	store.put("erp", "order_items", "LI-3", 1, map[string]string{
		"order_key": "ORD-1", "status": "active", "quantity": "1", "unit_price": "0.1",
	})
	store.put("erp", "order_items", "LI-4", 1, map[string]string{
		"order_key": "ORD-1", "status": "active", "quantity": "1", "unit_price": "0.2",
	})

	// 3*19.995 + 0.1 + 0.2 = 59.985 + 0.3 = 60.285 -> half-away-from-zero => 60.29!
	res, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "ORD-1",
		commonRollupInput: commonRollupInput{
			AppID:         "erp",
			ParentTable:   "orders",
			TargetField:   "total_amount",
			ChildTable:    "order_items",
			RelationField: "order_key",
			Op:            opSum,
			SourceField:   "quantity",
			MultiplyField: "unit_price",
			FilterField:   "status",
			FilterValue:   strPtr("active"),
			TargetKind:    targetKindMoney,
			OperationID:   "op-ord-1",
		},
	})
	if err != nil {
		t.Fatalf("executeRecompute failed: %v", err)
	}
	if !res.Updated || res.Value != "60.29" || res.PreviousValue != "0.00" || res.ParentVersion != 2 ||
		res.Attempts != 1 || res.MatchedRows != 3 || res.ScannedRows != 4 || res.PagesScanned != 1 ||
		res.OperationID != "op-ord-1-a1" {
		t.Fatalf("unexpected recompute result: %+v", res)
	}

	// Pure 0.1 + 0.2 zero-float-drift test.
	store.put("erp", "orders", "ORD-DRIFT", 1, map[string]string{"total_amount": ""})
	store.put("erp", "order_items", "D-1", 1, map[string]string{"order_key": "ORD-DRIFT", "amount": "0.1"})
	store.put("erp", "order_items", "D-2", 1, map[string]string{"order_key": "ORD-DRIFT", "amount": "0.2"})
	driftRes, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "ORD-DRIFT",
		commonRollupInput: commonRollupInput{
			AppID:         "erp",
			ParentTable:   "orders",
			TargetField:   "total_amount",
			ChildTable:    "order_items",
			RelationField: "order_key",
			Op:            opSum,
			SourceField:   "amount",
			TargetKind:    targetKindMoney,
		},
	})
	if err != nil || driftRes.Value != "0.30" {
		t.Fatalf("expected exact 0.30, got res=%+v err=%v", driftRes, err)
	}
}

func TestRecomputeAvgCountMinMaxEmptyAndCrossApp(t *testing.T) {
	store := newFakeDeclarativeStore()
	store.put("parent-app", "projects", "P-1", 1, map[string]string{
		"avg_score": "", "task_count": "", "min_val": "", "max_val": "",
	})
	store.put("child-app", "tasks", "T-1", 1, map[string]string{"project_key": "P-1", "score": "10"})
	store.put("child-app", "tasks", "T-2", 1, map[string]string{"project_key": "P-1", "score": "20"})
	store.put("child-app", "tasks", "T-3", 1, map[string]string{"project_key": "P-1", "score": "31"})
	store.put("child-app", "tasks", "T-4", 1, map[string]string{"project_key": "P-1", "score": ""})

	// avg: (10 + 20 + 31) / 3 = 61 / 3 = 20.333333 (scale 4 -> 20.3333)
	avgRes, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "P-1",
		commonRollupInput: commonRollupInput{
			AppID:         "parent-app",
			SourceAppID:   "child-app",
			ParentTable:   "projects",
			TargetField:   "avg_score",
			ChildTable:    "tasks",
			RelationField: "project_key",
			Op:            opAvg,
			SourceField:   "score",
			TargetKind:    targetKindDecimal,
			Scale:         intPtr(4),
		},
	})
	if err != nil || avgRes.Value != "20.3333" || avgRes.MatchedRows != 3 || avgRes.ScannedRows != 4 || avgRes.SourceAppID != "child-app" {
		t.Fatalf("unexpected avg result: %+v err=%v", avgRes, err)
	}

	// count without sourceField -> 4 rows; count with sourceField -> 3 non-empty rows.
	cntAll, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "P-1",
		commonRollupInput: commonRollupInput{
			AppID: "parent-app", SourceAppID: "child-app", ParentTable: "projects",
			TargetField: "task_count", ChildTable: "tasks", RelationField: "project_key",
			Op: opCount, TargetKind: targetKindInteger,
		},
	})
	if err != nil || cntAll.Value != "4" || cntAll.MatchedRows != 4 {
		t.Fatalf("unexpected count all: %+v err=%v", cntAll, err)
	}

	cntNonEmpty, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "P-1",
		commonRollupInput: commonRollupInput{
			AppID: "parent-app", SourceAppID: "child-app", ParentTable: "projects",
			TargetField: "task_count", ChildTable: "tasks", RelationField: "project_key",
			Op: opCount, SourceField: "score", TargetKind: targetKindInteger,
		},
	})
	if err != nil || cntNonEmpty.Value != "3" || cntNonEmpty.MatchedRows != 3 {
		t.Fatalf("unexpected count non-empty: %+v err=%v", cntNonEmpty, err)
	}

	// min & max
	minRes, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "P-1",
		commonRollupInput: commonRollupInput{
			AppID: "parent-app", SourceAppID: "child-app", ParentTable: "projects",
			TargetField: "min_val", ChildTable: "tasks", RelationField: "project_key",
			Op: opMin, SourceField: "score", TargetKind: targetKindDecimal,
		},
	})
	if err != nil || minRes.Value != "10" {
		t.Fatalf("unexpected min: %+v err=%v", minRes, err)
	}
	maxRes, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "P-1",
		commonRollupInput: commonRollupInput{
			AppID: "parent-app", SourceAppID: "child-app", ParentTable: "projects",
			TargetField: "max_val", ChildTable: "tasks", RelationField: "project_key",
			Op: opMax, SourceField: "score", TargetKind: targetKindDecimal,
		},
	})
	if err != nil || maxRes.Value != "31" {
		t.Fatalf("unexpected max: %+v err=%v", maxRes, err)
	}

	// Empty children: default money -> "0.00", explicit emptyValue: "" -> "".
	store.put("parent-app", "projects", "P-EMPTY", 1, map[string]string{"budget": "10.00", "min_val": "5"})
	emptyMoney, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "P-EMPTY",
		commonRollupInput: commonRollupInput{
			AppID: "parent-app", SourceAppID: "child-app", ParentTable: "projects",
			TargetField: "budget", ChildTable: "tasks", RelationField: "project_key",
			Op: opSum, SourceField: "score", TargetKind: targetKindMoney,
		},
	})
	if err != nil || emptyMoney.Value != "0.00" || !emptyMoney.Updated {
		t.Fatalf("unexpected empty money result: %+v err=%v", emptyMoney, err)
	}

	emptyBlank, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "P-EMPTY",
		commonRollupInput: commonRollupInput{
			AppID: "parent-app", SourceAppID: "child-app", ParentTable: "projects",
			TargetField: "min_val", ChildTable: "tasks", RelationField: "project_key",
			Op: opMin, SourceField: "score", TargetKind: targetKindDecimal,
			EmptyValue: strPtr(""),
		},
	})
	if err != nil || emptyBlank.Value != "" || !emptyBlank.Updated {
		t.Fatalf("unexpected explicit empty blank result: %+v err=%v", emptyBlank, err)
	}
}

func TestRecomputeMultiPagePaginationAndPageBudget(t *testing.T) {
	store := newFakeDeclarativeStore()
	store.put("app", "orders", "ORD-BIG", 1, map[string]string{"total": "0"})
	// 250 child rows => 3 pages (100 + 100 + 50), each value = 2 => sum = 500.
	for i := 1; i <= 250; i++ {
		store.put("app", "items", fmt.Sprintf("I-%03d", i), 1, map[string]string{
			"order_key": "ORD-BIG", "qty": "2",
		})
	}
	res, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "ORD-BIG",
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opSum, SourceField: "qty", TargetKind: targetKindInteger,
		},
	})
	if err != nil {
		t.Fatalf("multi-page recompute failed: %v", err)
	}
	if res.Value != "500" || res.ScannedRows != 250 || res.MatchedRows != 250 || res.PagesScanned != 3 {
		t.Fatalf("unexpected multi-page result: %+v", res)
	}
	wantOffsets := []int{0, 100, 200}
	if len(store.queryOffsets) != len(wantOffsets) {
		t.Fatalf("expected offsets %v, got %v", wantOffsets, store.queryOffsets)
	}
	for i := range wantOffsets {
		if store.queryOffsets[i] != wantOffsets[i] {
			t.Fatalf("offset[%d] = %d, want %d", i, store.queryOffsets[i], wantOffsets[i])
		}
	}

	// Exceeding maxChildPagesPerParent (20) must fail cleanly with CodeQuotaExceeded.
	overflowStore := newFakeDeclarativeStore()
	overflowStore.put("app", "orders", "ORD-HUGE", 1, map[string]string{"total": "0"})
	overflowStore.onQuery = func(_ int, params sdk.RecordsQueryParams) (sdk.RecordsQueryResult, bool, error) {
		rows := make([]sdk.DeclarativeRecord, 100)
		for i := range rows {
			rows[i] = sdk.DeclarativeRecord{
				Key: fmt.Sprintf("R-%d-%d", params.Offset, i), Version: 1,
				Cells: map[string]string{"order_key": "ORD-HUGE", "qty": "1"},
			}
		}
		return sdk.RecordsQueryResult{
			AppID: params.AppID, Table: params.Table, Total: 2500, Rows: rows, HasMore: true,
		}, true, nil
	}
	_, err = executeRecompute(context.Background(), overflowStore, recomputeRequest{
		ParentKey: "ORD-HUGE",
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opSum, SourceField: "qty", TargetKind: targetKindInteger,
		},
	})
	assertToolErrorCode(t, err, sdk.CodeQuotaExceeded)
	if overflowStore.queryCalls != maxChildPagesPerParent {
		t.Fatalf("expected exactly %d query calls before cap, got %d", maxChildPagesPerParent, overflowStore.queryCalls)
	}
}

func TestRecomputeIdempotentNoOpZeroWrites(t *testing.T) {
	store := newFakeDeclarativeStore()
	store.put("app", "orders", "ORD-1", 4, map[string]string{"total": "59.99"})
	store.put("app", "items", "I-1", 1, map[string]string{"order_key": "ORD-1", "qty": "3", "price": "19.995"})

	res, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "ORD-1",
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opSum, SourceField: "qty", MultiplyField: "price",
			TargetKind: targetKindMoney, OperationID: "op-noop",
		},
	})
	if err != nil {
		t.Fatalf("idempotent recompute failed: %v", err)
	}
	if res.Updated || res.Attempts != 0 || res.Value != "59.99" || res.PreviousValue != "59.99" ||
		res.ParentVersion != 4 || res.OperationID != "" {
		t.Fatalf("unexpected idempotent result: %+v", res)
	}
	if store.mutateCalls != 0 {
		t.Fatalf("expected 0 MutateRecordCAS calls on no-op, got %d", store.mutateCalls)
	}
}

func TestRecomputeCASConflictRetryAndReload(t *testing.T) {
	store := newFakeDeclarativeStore()
	store.put("app", "orders", "ORD-CAS", 1, map[string]string{"total": "0.00"})
	store.put("app", "items", "I-1", 1, map[string]string{"order_key": "ORD-CAS", "amount": "10.00"})

	store.onMutate = func(call int, params sdk.RecordsMutateCASParams) (sdk.RecordsMutateCASResult, bool, error) {
		switch call {
		case 1:
			// Concurrent writer bumps parent to v2 and adds child I-2.
			store.put("app", "orders", "ORD-CAS", 2, map[string]string{"total": "5.00"})
			store.put("app", "items", "I-2", 1, map[string]string{"order_key": "ORD-CAS", "amount": "20.00"})
			return sdk.RecordsMutateCASResult{}, true, sdk.NewToolError(sdk.CodeConflict, "stale version 1")
		case 2:
			// Another concurrent writer bumps parent to v3 and adds child I-3.
			store.put("app", "orders", "ORD-CAS", 3, map[string]string{"total": "15.00"})
			store.put("app", "items", "I-3", 1, map[string]string{"order_key": "ORD-CAS", "amount": "5.25"})
			return sdk.RecordsMutateCASResult{}, true, sdk.NewToolError(sdk.CodeConflict, "stale version 2")
		default:
			return sdk.RecordsMutateCASResult{}, false, nil
		}
	}

	res, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "ORD-CAS",
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opSum, SourceField: "amount", TargetKind: targetKindMoney,
			MaxRetries: intPtr(5), OperationID: "op-cas",
		},
	})
	if err != nil {
		t.Fatalf("expected conflict retry to succeed on attempt 3, got err=%v", err)
	}
	if !res.Updated || res.Attempts != 3 || res.Value != "35.25" || res.PreviousValue != "15.00" ||
		res.ParentVersion != 4 || res.MatchedRows != 3 || res.OperationID != "op-cas-a3" {
		t.Fatalf("unexpected CAS retry result: %+v", res)
	}
	wantExpected := []int64{1, 2, 3}
	wantOps := []string{"op-cas-a1", "op-cas-a2", "op-cas-a3"}
	if fmt.Sprint(store.mutateExpected) != fmt.Sprint(wantExpected) {
		t.Fatalf("expectedVersions = %v, want %v", store.mutateExpected, wantExpected)
	}
	if fmt.Sprint(store.mutateOpIDs) != fmt.Sprint(wantOps) {
		t.Fatalf("operationIDs = %v, want %v", store.mutateOpIDs, wantOps)
	}
}

func TestRecomputeCASRetryExhausted(t *testing.T) {
	store := newFakeDeclarativeStore()
	store.put("app", "orders", "ORD-HOT", 1, map[string]string{"total": "0"})
	store.put("app", "items", "I-1", 1, map[string]string{"order_key": "ORD-HOT", "qty": "5"})
	store.onMutate = func(_ int, _ sdk.RecordsMutateCASParams) (sdk.RecordsMutateCASResult, bool, error) {
		return sdk.RecordsMutateCASResult{}, true, sdk.NewToolError(sdk.CodeConflict, "hot contention")
	}

	_, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "ORD-HOT",
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opSum, SourceField: "qty", TargetKind: targetKindInteger,
			MaxRetries: intPtr(3),
		},
	})
	assertToolErrorCode(t, err, sdk.CodeConflict)
	if store.mutateCalls != 3 {
		t.Fatalf("expected 3 mutate attempts, got %d", store.mutateCalls)
	}
}

func TestRecomputePermissionDeniedAndNotFoundNoRetry(t *testing.T) {
	// 1. PermissionDenied on MutateRecordCAS must NOT retry.
	store := newFakeDeclarativeStore()
	store.put("app", "orders", "ORD-1", 1, map[string]string{"total": "0"})
	store.put("app", "items", "I-1", 1, map[string]string{"order_key": "ORD-1", "qty": "5"})
	store.onMutate = func(_ int, _ sdk.RecordsMutateCASParams) (sdk.RecordsMutateCASResult, bool, error) {
		return sdk.RecordsMutateCASResult{}, true, sdk.NewToolError(sdk.CodePermissionDenied, "binding lacks writeCas")
	}
	_, err := executeRecompute(context.Background(), store, recomputeRequest{
		ParentKey: "ORD-1",
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opSum, SourceField: "qty", TargetKind: targetKindInteger,
			MaxRetries: intPtr(5),
		},
	})
	assertToolErrorCode(t, err, sdk.CodePermissionDenied)
	if store.mutateCalls != 1 || store.getCalls != 1 {
		t.Fatalf("expected immediate stop without retry (get=1 mutate=1), got get=%d mutate=%d", store.getCalls, store.mutateCalls)
	}

	// 2. PermissionDenied on QueryRecords must NOT retry.
	store2 := newFakeDeclarativeStore()
	store2.put("app", "orders", "ORD-1", 1, map[string]string{"total": "0"})
	store2.onQuery = func(_ int, _ sdk.RecordsQueryParams) (sdk.RecordsQueryResult, bool, error) {
		return sdk.RecordsQueryResult{}, true, sdk.NewToolError(sdk.CodePermissionDenied, "child table not in allowedTables")
	}
	_, err = executeRecompute(context.Background(), store2, recomputeRequest{
		ParentKey: "ORD-1",
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opCount, TargetKind: targetKindInteger,
		},
	})
	assertToolErrorCode(t, err, sdk.CodePermissionDenied)
	if store2.queryCalls != 1 {
		t.Fatalf("expected 1 query call, got %d", store2.queryCalls)
	}

	// 3. Missing parent returns CodeNotFound.
	_, err = executeRecompute(context.Background(), newFakeDeclarativeStore(), recomputeRequest{
		ParentKey: "MISSING",
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opCount, TargetKind: targetKindInteger,
		},
	})
	assertToolErrorCode(t, err, sdk.CodeNotFound)
}

func TestRecomputeBatchExplicitAutoQueryPartialFailureAndBudget(t *testing.T) {
	store := newFakeDeclarativeStore()
	store.put("app", "orders", "ORD-1", 1, map[string]string{"total": "0.00"})
	store.put("app", "orders", "ORD-2", 3, map[string]string{"total": "15.50"})
	store.put("app", "orders", "ORD-3", 1, map[string]string{"total": "0.00"})
	store.put("app", "items", "I-1", 1, map[string]string{"order_key": "ORD-1", "amount": "12.50"})
	store.put("app", "items", "I-2", 1, map[string]string{"order_key": "ORD-1", "amount": "17.50"})
	store.put("app", "items", "I-3", 1, map[string]string{"order_key": "ORD-2", "amount": "15.50"})
	store.put("app", "items", "I-4", 1, map[string]string{"order_key": "ORD-3", "amount": "not-a-number"})

	// Explicit parentKeys including updated, unchanged, not-found, and invalid-child partial failures.
	res, err := executeRecomputeBatch(context.Background(), store, recomputeBatchRequest{
		ParentKeys: []string{"ORD-1", "ORD-2", "ORD-MISSING", "ORD-3"},
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opSum, SourceField: "amount", TargetKind: targetKindMoney,
			OperationID: "batch-1",
		},
	})
	if err != nil {
		t.Fatalf("explicit batch failed: %v", err)
	}
	if res.TotalParents != 4 || res.UpdatedCount != 1 || res.UnchangedCount != 1 || res.FailedCount != 2 || res.HasMoreParents {
		t.Fatalf("unexpected explicit batch summary: %+v", res)
	}
	if res.Results[0].Status != "updated" || res.Results[0].Value != "30.00" ||
		res.Results[1].Status != "unchanged" || res.Results[1].Value != "15.50" ||
		res.Results[2].Status != "failed" || res.Results[2].ErrorCode != sdk.CodeNotFound ||
		res.Results[3].Status != "failed" || res.Results[3].ErrorCode != sdk.CodeInvalidInput {
		t.Fatalf("unexpected explicit batch item results: %+v", res.Results)
	}

	// Auto-queried parents with limit=2 (3 total parents -> hasMoreParents=true).
	storeAuto := newFakeDeclarativeStore()
	for i := 1; i <= 3; i++ {
		k := fmt.Sprintf("ORD-%d", i)
		storeAuto.put("app", "orders", k, 1, map[string]string{"cnt": "0"})
		storeAuto.put("app", "items", fmt.Sprintf("I-%d", i), 1, map[string]string{"order_key": k})
	}
	autoRes, err := executeRecomputeBatch(context.Background(), storeAuto, recomputeBatchRequest{
		Limit: intPtr(2),
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "cnt",
			ChildTable: "items", RelationField: "order_key",
			Op: opCount, TargetKind: targetKindInteger,
		},
	})
	if err != nil {
		t.Fatalf("auto-query batch failed: %v", err)
	}
	if autoRes.TotalParents != 2 || autoRes.UpdatedCount != 2 || !autoRes.HasMoreParents || autoRes.HostCallsUsed != 7 {
		t.Fatalf("unexpected auto-query batch result: %+v", autoRes)
	}

	// HostCall budget guard (<= 220 RPCs well under sdk.MaxHostCallsPerInvocation = 256).
	budgetStore := newFakeDeclarativeStore()
	keys := make([]string, 50)
	for i := 0; i < 50; i++ {
		k := fmt.Sprintf("ORD-%02d", i+1)
		keys[i] = k
		budgetStore.put("app", "orders", k, 1, map[string]string{"total": "0"})
		// 450 children per parent => 5 pages per parent => 50 * (1 get + 5 query + 1 mutate) = 350 > 220!
		for j := 0; j < 450; j++ {
			budgetStore.put("app", "items", fmt.Sprintf("I-%02d-%03d", i+1, j+1), 1, map[string]string{
				"order_key": k, "qty": "1",
			})
		}
	}
	_, err = executeRecomputeBatch(context.Background(), budgetStore, recomputeBatchRequest{
		ParentKeys: keys,
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opSum, SourceField: "qty", TargetKind: targetKindInteger,
		},
	})
	assertToolErrorCode(t, err, sdk.CodeQuotaExceeded)
	totalRPCs := budgetStore.getCalls + budgetStore.queryCalls + budgetStore.mutateCalls
	if totalRPCs != maxHostCallsBudget {
		t.Fatalf("expected RPC budget cap at %d calls, got %d", maxHostCallsBudget, totalRPCs)
	}

	// PermissionDenied inside batch must abort immediately without processing remaining parents.
	deniedStore := newFakeDeclarativeStore()
	deniedStore.put("app", "orders", "ORD-1", 1, map[string]string{"total": "0"})
	deniedStore.put("app", "orders", "ORD-2", 1, map[string]string{"total": "0"})
	deniedStore.onGet = func(_ int, _ sdk.RecordsGetParams) (sdk.RecordsGetResult, bool, error) {
		return sdk.RecordsGetResult{}, true, sdk.NewToolError(sdk.CodePermissionDenied, "table not authorized")
	}
	_, err = executeRecomputeBatch(context.Background(), deniedStore, recomputeBatchRequest{
		ParentKeys: []string{"ORD-1", "ORD-2"},
		commonRollupInput: commonRollupInput{
			AppID: "app", ParentTable: "orders", TargetField: "total",
			ChildTable: "items", RelationField: "order_key",
			Op: opCount, TargetKind: targetKindInteger,
		},
	})
	assertToolErrorCode(t, err, sdk.CodePermissionDenied)
	if deniedStore.getCalls != 1 {
		t.Fatalf("expected batch to abort immediately after first PermissionDenied (getCalls=1), got %d", deniedStore.getCalls)
	}
}

func TestInputValidationGuards(t *testing.T) {
	badReqs := []recomputeRequest{
		{ParentKey: "P-1", commonRollupInput: commonRollupInput{AppID: "a", ParentTable: "p", TargetField: "t", ChildTable: "c", RelationField: "r", Op: "median", SourceField: "s"}},
		{ParentKey: "P-1", commonRollupInput: commonRollupInput{AppID: "a", ParentTable: "p", TargetField: "t", ChildTable: "c", RelationField: "r", Op: opSum}},
		{ParentKey: "P-1", commonRollupInput: commonRollupInput{AppID: "a", ParentTable: "p", TargetField: "t", ChildTable: "c", RelationField: "r", Op: opCount, MultiplyField: "m"}},
		{ParentKey: "P-1", commonRollupInput: commonRollupInput{AppID: "a", ParentTable: "p", TargetField: "t", ChildTable: "c", RelationField: "r", Op: opCount, TargetKind: "float"}},
		{ParentKey: "P-1", commonRollupInput: commonRollupInput{AppID: "a", ParentTable: "p", TargetField: "t", ChildTable: "c", RelationField: "r", Op: opCount, TargetKind: targetKindMoney, Scale: intPtr(3)}},
		{ParentKey: "P-1", commonRollupInput: commonRollupInput{AppID: "a", ParentTable: "p", TargetField: "t", ChildTable: "c", RelationField: "r", Op: opCount, FilterValue: strPtr("active")}},
		{ParentKey: "P-1", commonRollupInput: commonRollupInput{AppID: "a", ParentTable: "p", TargetField: "t", ChildTable: "c", RelationField: "r", Op: opCount, MaxRetries: intPtr(9)}},
		{ParentKey: "P-1", commonRollupInput: commonRollupInput{AppID: "a", ParentTable: "p", TargetField: "t", ChildTable: "c", RelationField: "r", Op: opCount, OperationID: "bad op id!"}},
		{ParentKey: " ", commonRollupInput: commonRollupInput{AppID: "a", ParentTable: "p", TargetField: "t", ChildTable: "c", RelationField: "r", Op: opCount}},
	}
	for i, req := range badReqs {
		_, err := executeRecompute(context.Background(), newFakeDeclarativeStore(), req)
		assertToolErrorCode(t, err, sdk.CodeInvalidInput)
		if err == nil {
			t.Fatalf("case %d unexpectedly succeeded", i)
		}
	}
}

func TestManifestValidationAndWireProtocolRoundTrip(t *testing.T) {
	rawManifest, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var m sdk.Manifest
	if err := sdk.DecodeStrict(rawManifest, &m); err != nil {
		t.Fatalf("decode manifest.json: %v", err)
	}
	m.Platform = sdk.PlatformWindowsAMD64
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest validation failed: %v", err)
	}
	if !m.AllowsDeclarativeRead() || !m.AllowsDeclarativeWriteCAS() || m.AllowsDeclarativeMediaRead() || m.AllowsNetwork() || m.AllowsStorage(sdk.StoragePermissionKV) || m.AllowsStorage(sdk.StoragePermissionFiles) {
		t.Fatalf("unexpected manifest permissions: %+v", m.Permissions)
	}

	rawVectors, err := os.ReadFile("vectors.json")
	if err != nil {
		t.Fatalf("read vectors.json: %v", err)
	}
	var vectors []sdk.TestVector
	if err := sdk.DecodeStrict(rawVectors, &vectors); err != nil {
		t.Fatalf("decode vectors.json: %v", err)
	}
	if len(vectors) < 3 {
		t.Fatalf("expected at least 3 vectors, got %d", len(vectors))
	}

	// 1. Validate vectors through sdk.TestExchange (synthetic peer schema check).
	for i, vec := range vectors {
		if err := sdk.TestExchange(context.Background(), m, vec, nil); err != nil {
			t.Fatalf("sdk.TestExchange vector %d failed: %v", i+1, err)
		}
	}

	// 2. Validate every vector end-to-end against REAL handlers over sdk.ServeWithOptions + sdk.ExchangeWithOptions!
	actionByID := map[string]sdk.Action{}
	for _, a := range m.Actions {
		actionByID[a.ID] = a
	}

	for idx, vec := range vectors {
		store := buildVectorStore(idx)
		action := actionByID[vec.Action]
		got := runWireExchange(t, m, action, vec.Input, store.asHostCallHandler())
		var wantObj, gotObj map[string]any
		if err := json.Unmarshal(vec.Output, &wantObj); err != nil {
			t.Fatalf("unmarshal want vector %d: %v", idx+1, err)
		}
		if err := json.Unmarshal(got, &gotObj); err != nil {
			t.Fatalf("unmarshal got vector %d: %v", idx+1, err)
		}
		wantBytes, _ := json.Marshal(wantObj)
		gotBytes, _ := json.Marshal(gotObj)
		if string(wantBytes) != string(gotBytes) {
			t.Fatalf("wire vector %d output mismatch:\n got: %s\nwant: %s", idx+1, string(gotBytes), string(wantBytes))
		}
	}

	// 3. Verify nil HostCall handler fails closed over wire with CodePermissionDenied.
	requests, send := io.Pipe()
	receive, responses := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := sdk.ServeWithOptions(context.Background(), requests, responses, handlers, sdk.ServeOptions{MaxFrameBytes: maxFrameBytes})
		_ = requests.CloseWithError(err)
		_ = responses.CloseWithError(err)
		done <- err
	}()
	_, err = sdk.ExchangeWithOptions(
		context.Background(), receive, send, actionByID["rollup.recompute"],
		"0123456789abcdef0123456789abcdef", vectors[0].Input,
		sdk.ExchangeOptions{MaxFrameBytes: m.EffectiveMaxFrameBytes(), HostCall: nil},
	)
	_ = send.CloseWithError(err)
	_ = receive.CloseWithError(err)
	<-done
	assertToolErrorCode(t, err, sdk.CodePermissionDenied)
}

func buildVectorStore(idx int) *fakeDeclarativeStore {
	s := newFakeDeclarativeStore()
	switch idx {
	case 0:
		s.put("orders-app", "orders", "ORD-1001", 1, map[string]string{"total_amount": "0.00"})
		s.put("orders-app", "order_items", "LI-1", 1, map[string]string{
			"order_key": "ORD-1001", "status": "active", "quantity": "3", "unit_price": "19.995",
		})
		s.put("orders-app", "order_items", "LI-2", 1, map[string]string{
			"order_key": "ORD-1001", "status": "cancelled", "quantity": "5", "unit_price": "40.00",
		})
	case 1:
		s.put("orders-app", "orders", "ORD-1002", 4, map[string]string{"item_count": "2"})
		s.put("orders-app", "order_items", "LI-1", 1, map[string]string{"order_key": "ORD-1002"})
		s.put("orders-app", "order_items", "LI-2", 1, map[string]string{"order_key": "ORD-1002"})
	case 2:
		s.put("orders-app", "orders", "ORD-1001", 1, map[string]string{"total_amount": "0.00"})
		s.put("orders-app", "orders", "ORD-1002", 3, map[string]string{"total_amount": "15.50"})
		s.put("orders-app", "order_items", "LI-1", 1, map[string]string{"order_key": "ORD-1001", "amount": "10.00"})
		s.put("orders-app", "order_items", "LI-2", 1, map[string]string{"order_key": "ORD-1001", "amount": "20.00"})
		s.put("orders-app", "order_items", "LI-3", 1, map[string]string{"order_key": "ORD-1002", "amount": "15.50"})
	}
	return s
}

func runWireExchange(t *testing.T, m sdk.Manifest, action sdk.Action, input json.RawMessage, hostCall sdk.HostCallHandler) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	requests, send := io.Pipe()
	receive, responses := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := sdk.ServeWithOptions(ctx, requests, responses, handlers, sdk.ServeOptions{MaxFrameBytes: maxFrameBytes})
		_ = requests.CloseWithError(err)
		_ = responses.CloseWithError(err)
		done <- err
	}()
	got, err := sdk.ExchangeWithOptions(
		ctx, receive, send, action,
		"0123456789abcdef0123456789abcdef",
		input,
		sdk.ExchangeOptions{
			MaxFrameBytes: m.EffectiveMaxFrameBytes(),
			HostCall:      hostCall,
		},
	)
	_ = send.CloseWithError(err)
	_ = receive.CloseWithError(err)
	if serveErr := <-done; serveErr != nil {
		t.Fatalf("ServeWithOptions failed: %v", serveErr)
	}
	if err != nil {
		t.Fatalf("ExchangeWithOptions failed: %v", err)
	}
	if !strings.HasPrefix(string(got), "{") {
		t.Fatalf("unexpected non-object reply: %s", string(got))
	}
	return got
}
