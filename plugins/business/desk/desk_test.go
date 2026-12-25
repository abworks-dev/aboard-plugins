package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const testOperationID = "0123456789abcdef0123456789abcdef"

func loadManifestForTest(t *testing.T) sdk.Manifest {
	t.Helper()
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m sdk.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m.Platform = "windows-amd64"
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest validation failed: %v", err)
	}
	return m
}

func actionByID(t *testing.T, m sdk.Manifest, id string) sdk.Action {
	t.Helper()
	for _, a := range m.Actions {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("missing action %s in manifest", id)
	return sdk.Action{}
}

func exchangeAction(t *testing.T, action sdk.Action, input any) (json.RawMessage, error) {
	t.Helper()
	inBytes, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	hostToPluginR, hostToPluginW := io.Pipe()
	pluginToHostR, pluginToHostW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- sdk.Serve(context.Background(), hostToPluginR, pluginToHostW, handlers)
		_ = pluginToHostW.Close()
	}()
	out, err := sdk.Exchange(context.Background(), pluginToHostR, hostToPluginW, action, testOperationID, inBytes)
	_ = hostToPluginW.Close()
	_ = pluginToHostR.Close()
	serveErr := <-done
	if err == nil && serveErr != nil {
		t.Fatalf("serve failed after successful exchange: %v", serveErr)
	}
	return out, err
}

func mustJSONString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestManifestAndDeskPageLookup(t *testing.T) {
	manifest := loadManifestForTest(t)
	pageAction := actionByID(t, manifest, "business.desk.page")

	for _, tc := range []struct {
		templateKey     string
		wantFound       bool
		wantPageKey     string
		wantFieldsCount int
		wantSettings    int
	}{
		{"guest.v1", true, "guest.v1", 5, 0},
		{"xianyu.v1", true, "market.listing.v1", 11, 2},
		{"xianyu.v2", true, "market.listing.v1", 11, 2},
		{"research.v1", false, "", 0, 0},
		{"unknown.v9", false, "", 0, 0},
	} {
		raw, err := exchangeAction(t, pageAction, map[string]any{"templateKey": tc.templateKey})
		if err != nil {
			t.Fatalf("template %s failed: %v", tc.templateKey, err)
		}
		var out deskPageOutput
		if err := sdk.DecodeStrict(raw, &out); err != nil {
			t.Fatalf("decode page output: %v", err)
		}
		if out.Found != tc.wantFound || out.PageKey != tc.wantPageKey {
			t.Fatalf("template %s got found=%v pageKey=%q", tc.templateKey, out.Found, out.PageKey)
		}
		if !tc.wantFound {
			if out.PageJSON != "" {
				t.Fatalf("expected empty pageJson for missing template, got %q", out.PageJSON)
			}
			continue
		}
		var page DeskPage
		if err := json.Unmarshal([]byte(out.PageJSON), &page); err != nil {
			t.Fatalf("invalid pageJson: %v", err)
		}
		if page.Key != tc.wantPageKey || len(page.Fields) != tc.wantFieldsCount || len(page.Settings) != tc.wantSettings {
			t.Fatalf("unexpected page %+v", page)
		}
		if strings.Contains(out.PageJSON, `"choices":null`) || strings.Contains(out.PageJSON, `"settings":null`) {
			t.Fatalf("pageJson must never emit null slices: %s", out.PageJSON)
		}
	}
}

func TestGuestDeskEvaluationAndEdgeCases(t *testing.T) {
	manifest := loadManifestForTest(t)
	evalAction := actionByID(t, manifest, "business.desk.evaluate")

	// Default draft & seat calculation (13 newcomers + 7 regulars = 20, cap 6 -> 4 tables, 5 tables avail -> 1 unused, 4 seats left).
	baseValues := []DeskValue{
		{Key: "newcomers", Value: " 13 "},
		{Key: "regulars", Value: "7"},
		{Key: "tables", Value: "5"},
		{Key: "capacity", Value: "6"},
		{Key: "mode", Value: "单熟客带桌"},
	}

	for _, tc := range []struct {
		actionKey  string
		wantStatus string
		wantFormal bool
		wantTitle  string
	}{
		{"draft", "草稿", false, "分桌草稿"},
		{"seat", "已确认", true, "分桌已确认"},
	} {
		raw, err := exchangeAction(t, evalAction, map[string]any{
			"templateKey": "guest.v1",
			"actionKey":   tc.actionKey,
			"valuesJson":  mustJSONString(t, baseValues),
		})
		if err != nil {
			t.Fatalf("guest %s failed: %v", tc.actionKey, err)
		}
		var out deskEvaluateOutput
		if err := sdk.DecodeStrict(raw, &out); err != nil {
			t.Fatal(err)
		}
		if !out.Valid || out.PageKey != "guest.v1" || out.ActionKey != tc.actionKey || out.Status != tc.wantStatus || out.Formal != tc.wantFormal || out.Title != tc.wantTitle {
			t.Fatalf("unexpected guest output: %+v", out)
		}
		if out.IssuesJSON != "[]" {
			t.Fatalf("expected empty issues, got %s", out.IssuesJSON)
		}
		var canonical []DeskValue
		if err := json.Unmarshal([]byte(out.ValuesJSON), &canonical); err != nil || canonical[0].Value != "13" {
			t.Fatalf("expected trimmed canonical values, got %s", out.ValuesJSON)
		}
		var outputs []DeskOutput
		if err := json.Unmarshal([]byte(out.OutputsJSON), &outputs); err != nil || len(outputs) != 3 {
			t.Fatalf("expected 3 outputs, got %s", out.OutputsJSON)
		}
		// 20 / 24 = 83.33% -> rounded 83
		if outputs[0].Style != "bar" || outputs[0].Content != "83" || outputs[0].Detail != "20 人 / 24 个座位，四舍五入" {
			t.Fatalf("unexpected utilization bar: %+v", outputs[0])
		}
		// 7 regulars round-robin across 4 tables: [2, 2, 2, 1]; 13 newcomers balance to 5 per table:
		// fresh = [3, 3, 3, 4], total = [5, 5, 5, 5], empty = [1, 1, 1, 1].
		wantLines := strings.Join([]string{
			"第 1 桌 · 新人 3 人，熟客 2 人，共 5 人，空位 1 个",
			"第 2 桌 · 新人 3 人，熟客 2 人，共 5 人，空位 1 个",
			"第 3 桌 · 新人 3 人，熟客 2 人，共 5 人，空位 1 个",
			"第 4 桌 · 新人 4 人，熟客 1 人，共 5 人，空位 1 个",
		}, "\n")
		if outputs[1].Style != "list" || outputs[1].Content != wantLines {
			t.Fatalf("unexpected table list:\ngot:\n%s\nwant:\n%s", outputs[1].Content, wantLines)
		}
		if outputs[2].Style != "copy" || !strings.Contains(outputs[2].Content, tc.wantTitle) || !strings.Contains(outputs[2].Content, wantLines) {
			t.Fatalf("unexpected copy sheet: %+v", outputs[2])
		}
	}

	// Double-regular mode with insufficient regulars (4 tables need 8, only 7 present).
	doubleMode := []DeskValue{
		{Key: "newcomers", Value: "13"},
		{Key: "regulars", Value: "7"},
		{Key: "tables", Value: "5"},
		{Key: "capacity", Value: "6"},
		{Key: "mode", Value: "双熟客带桌"},
	}
	raw, err := exchangeAction(t, evalAction, map[string]any{
		"templateKey": "guest.v1",
		"actionKey":   "draft",
		"valuesJson":  mustJSONString(t, doubleMode),
	})
	if err != nil {
		t.Fatal(err)
	}
	var out deskEvaluateOutput
	if err := sdk.DecodeStrict(raw, &out); err != nil {
		t.Fatal(err)
	}
	var issues []DeskValue
	if err := json.Unmarshal([]byte(out.IssuesJSON), &issues); err != nil {
		t.Fatal(err)
	}
	if out.Valid || out.OutputsJSON != "[]" || len(issues) != 1 || issues[0].Key != "regulars" || !strings.Contains(issues[0].Value, "4 桌至少需要 8 位熟客，当前缺 1 位") {
		t.Fatalf("expected regulars shortage issue, got out=%+v issues=%+v", out, issues)
	}

	// Zero participants -> problem on newcomers.
	zeroValues := []DeskValue{
		{Key: "newcomers", Value: "0"},
		{Key: "regulars", Value: "0"},
		{Key: "tables", Value: "2"},
		{Key: "capacity", Value: "6"},
		{Key: "mode", Value: "单熟客带桌"},
	}
	raw, err = exchangeAction(t, evalAction, map[string]any{
		"templateKey": "guest.v1",
		"actionKey":   "draft",
		"valuesJson":  mustJSONString(t, zeroValues),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = sdk.DecodeStrict(raw, &out)
	_ = json.Unmarshal([]byte(out.IssuesJSON), &issues)
	if out.Valid || len(issues) != 1 || issues[0].Key != "newcomers" {
		t.Fatalf("expected zero participant issue, got %+v", issues)
	}

	// Insufficient tables -> problem on tables.
	tooManyValues := []DeskValue{
		{Key: "newcomers", Value: "10"},
		{Key: "regulars", Value: "5"},
		{Key: "tables", Value: "2"},
		{Key: "capacity", Value: "6"},
		{Key: "mode", Value: "单熟客带桌"},
	}
	raw, err = exchangeAction(t, evalAction, map[string]any{
		"templateKey": "guest.v1",
		"actionKey":   "draft",
		"valuesJson":  mustJSONString(t, tooManyValues),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = sdk.DecodeStrict(raw, &out)
	_ = json.Unmarshal([]byte(out.IssuesJSON), &issues)
	if out.Valid || len(issues) != 1 || issues[0].Key != "tables" || !strings.Contains(issues[0].Value, "至少需要 3 桌，请增加 1 桌") {
		t.Fatalf("expected tables shortage issue, got %+v", issues)
	}

	// Guest has no settings -> "settings" action must be rejected.
	if _, err := exchangeAction(t, evalAction, map[string]any{
		"templateKey": "guest.v1",
		"actionKey":   "settings",
		"valuesJson":  "[]",
	}); !errors.Is(err, sdk.ErrRejected) {
		t.Fatalf("expected sdk.ErrRejected for guest settings action, got %v", err)
	}
}

func TestResalePricingDisclosureSettingsAndValidation(t *testing.T) {
	manifest := loadManifestForTest(t)
	evalAction := actionByID(t, manifest, "business.desk.evaluate")

	for _, tpl := range []string{"xianyu.v1", "xianyu.v2"} {
		for _, tc := range []struct {
			cost, fees, asking, price, profit string
			wantWarn                          bool
			wantWarnPrefix                    string
		}{
			{"1200", "0", "", "¥1395", "¥180", false, ""},
			{"0.10", "0.20", "", "¥195.30", "¥180", false, ""},
			{"1200", "0", "1300", "¥1300", "¥85", true, "比目标少赚 ¥95"},
			{"1200", "0", "1000", "¥1000", "−¥215", true, "预计亏损 ¥215"},
		} {
			values := []DeskValue{
				{Key: "model", Value: "手机"},
				{Key: "condition", Value: "轻微使用痕迹"},
				{Key: "inspection", Value: "尚未检测"},
				{Key: "defects", Value: "右边框划痕\n屏幕无暗斑"},
				{Key: "delivery", Value: "包邮"},
				{Key: "extras", Value: "原盒"},
				{Key: "cost", Value: tc.cost},
				{Key: "fees", Value: tc.fees},
				{Key: "shipping", Value: "15"},
				{Key: "profit", Value: "180"},
				{Key: "asking", Value: tc.asking},
			}
			raw, err := exchangeAction(t, evalAction, map[string]any{
				"templateKey": tpl,
				"actionKey":   "approve",
				"valuesJson":  mustJSONString(t, values),
			})
			if err != nil {
				t.Fatalf("%s approve failed: %v", tpl, err)
			}
			var out deskEvaluateOutput
			if err := sdk.DecodeStrict(raw, &out); err != nil {
				t.Fatal(err)
			}
			var outputs []DeskOutput
			if err := json.Unmarshal([]byte(out.OutputsJSON), &outputs); err != nil {
				t.Fatal(err)
			}
			if !out.Valid || out.PageKey != "market.listing.v1" || !out.Formal || out.Status != "已定稿" || outputs[0].Content != tc.price || outputs[1].Content != tc.profit {
				t.Fatalf("%s unexpected output: %+v outputs=%+v", tpl, out, outputs)
			}
			copyOut := outputs[len(outputs)-1]
			if copyOut.Style != "copy" ||
				!strings.Contains(copyOut.Content, "尚未检测") ||
				!strings.Contains(copyOut.Content, "右边框划痕\n屏幕无暗斑") ||
				!strings.Contains(copyOut.Content, "随附配件 · 原盒") ||
				!strings.Contains(copyOut.Content, "配送方式 · 包邮") ||
				strings.Contains(copyOut.Content, "成本") ||
				strings.Contains(copyOut.Content, "利润") ||
				strings.Contains(copyOut.Content, "1200") {
				t.Fatalf("bad public copy content: %s", copyOut.Content)
			}
			if (len(outputs) == 5) != tc.wantWarn {
				t.Fatalf("expected warn=%v, got outputs=%+v", tc.wantWarn, outputs)
			}
			if tc.wantWarn && (outputs[3].Style != "warning" || outputs[3].Label != tc.wantWarnPrefix) {
				t.Fatalf("unexpected warning output: %+v", outputs[3])
			}
		}
	}

	// Unsafe money inputs must return field issue on cost.
	baseResale := []DeskValue{
		{Key: "model", Value: "手机"},
		{Key: "condition", Value: "轻微使用痕迹"},
		{Key: "inspection", Value: "尚未检测"},
		{Key: "defects", Value: "无"},
		{Key: "cost", Value: "1200"},
		{Key: "fees", Value: "0"},
		{Key: "shipping", Value: "15"},
		{Key: "profit", Value: "180"},
		{Key: "asking", Value: ""},
	}
	for _, bad := range []string{"01", "1e8", "-1", "30.001", "NaN", "1,000", "10000000"} {
		vals := append([]DeskValue(nil), baseResale...)
		vals[4].Value = bad
		raw, err := exchangeAction(t, evalAction, map[string]any{
			"templateKey": "xianyu.v2",
			"actionKey":   "approve",
			"valuesJson":  mustJSONString(t, vals),
		})
		if err != nil {
			t.Fatalf("unsafe amount %q caused protocol error: %v", bad, err)
		}
		var out deskEvaluateOutput
		_ = sdk.DecodeStrict(raw, &out)
		var issues []DeskValue
		_ = json.Unmarshal([]byte(out.IssuesJSON), &issues)
		if out.Valid || len(issues) != 1 || issues[0].Key != "cost" || issues[0].Value != "请填写非负金额，最多两位小数" {
			t.Fatalf("unsafe amount %q got out=%+v issues=%+v", bad, out, issues)
		}
	}

	// Disclosure contradiction: "无" (including padded whitespace) with 待维修 / 存在功能问题 / 明显磨损 must be rejected.
	for _, tc := range []struct{ condition, inspection, defects string }{
		{"待维修", "尚未检测", "无"},
		{"待维修", "尚未检测", "  无  "},
		{"轻微使用痕迹", "存在功能问题", "无"},
		{"明显磨损", "已测功能正常", "无"},
	} {
		vals := append([]DeskValue(nil), baseResale...)
		vals[1].Value = tc.condition
		vals[2].Value = tc.inspection
		vals[3].Value = tc.defects
		raw, err := exchangeAction(t, evalAction, map[string]any{
			"templateKey": "xianyu.v2",
			"actionKey":   "draft",
			"valuesJson":  mustJSONString(t, vals),
		})
		if err != nil {
			t.Fatal(err)
		}
		var out deskEvaluateOutput
		_ = sdk.DecodeStrict(raw, &out)
		var issues []DeskValue
		_ = json.Unmarshal([]byte(out.IssuesJSON), &issues)
		if out.Valid || len(issues) != 1 || issues[0].Key != "defects" {
			t.Fatalf("expected defects disclosure problem for %+v, got %+v", tc, issues)
		}
	}

	// Valid maximum asking boundary (9999999.99) and omitted optional extras line in buyer copy.
	maxAsk := append([]DeskValue(nil), baseResale...)
	maxAsk[8].Value = "9999999.99"
	rawMax, err := exchangeAction(t, evalAction, map[string]any{
		"templateKey": "xianyu.v2",
		"actionKey":   "draft",
		"valuesJson":  mustJSONString(t, maxAsk),
	})
	if err != nil {
		t.Fatal(err)
	}
	var outMax deskEvaluateOutput
	_ = sdk.DecodeStrict(rawMax, &outMax)
	var outputsMax []DeskOutput
	_ = json.Unmarshal([]byte(outMax.OutputsJSON), &outputsMax)
	if !outMax.Valid || outputsMax[0].Content != "¥9999999.99" || strings.Contains(outputsMax[len(outputsMax)-1].Content, "随附配件") {
		t.Fatalf("unexpected maxAsk output: %+v outputs=%+v", outMax, outputsMax)
	}

	// Ask price <= 0 and > 9999999.99 (cents > 999999999).
	zeroAsk := append([]DeskValue(nil), baseResale...)
	zeroAsk[4].Value = "0"
	zeroAsk[5].Value = "0"
	zeroAsk[6].Value = "0"
	zeroAsk[7].Value = "0"
	raw, err := exchangeAction(t, evalAction, map[string]any{
		"templateKey": "xianyu.v2",
		"actionKey":   "draft",
		"valuesJson":  mustJSONString(t, zeroAsk),
	})
	if err != nil {
		t.Fatal(err)
	}
	var out deskEvaluateOutput
	_ = sdk.DecodeStrict(raw, &out)
	var issues []DeskValue
	_ = json.Unmarshal([]byte(out.IssuesJSON), &issues)
	if out.Valid || len(issues) != 1 || issues[0].Key != "asking" {
		t.Fatalf("expected asking <= 0 issue, got %+v", issues)
	}

	overflowAsk := append([]DeskValue(nil), baseResale...)
	overflowAsk[4].Value = "9999999"
	overflowAsk[7].Value = "100"
	raw, err = exchangeAction(t, evalAction, map[string]any{
		"templateKey": "xianyu.v2",
		"actionKey":   "draft",
		"valuesJson":  mustJSONString(t, overflowAsk),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = sdk.DecodeStrict(raw, &out)
	_ = json.Unmarshal([]byte(out.IssuesJSON), &issues)
	if out.Valid || len(issues) != 1 || issues[0].Key != "asking" {
		t.Fatalf("expected asking overflow issue, got %+v", issues)
	}

	// Settings action on xianyu.v2.
	settingsRaw, err := exchangeAction(t, evalAction, map[string]any{
		"templateKey": "xianyu.v2",
		"actionKey":   "settings",
		"valuesJson":  mustJSONString(t, []DeskValue{{Key: "shipping", Value: "12.50"}, {Key: "profit", Value: "200"}}),
	})
	if err != nil {
		t.Fatalf("settings action failed: %v", err)
	}
	_ = sdk.DecodeStrict(settingsRaw, &out)
	if !out.Valid || out.Status != "已设置" || out.Formal || out.Title != "下次录入的默认值" || out.OutputsJSON != "[]" || out.IssuesJSON != "[]" {
		t.Fatalf("unexpected settings output: %+v", out)
	}

	// Invalid settings value returns field issue.
	badSettingsRaw, err := exchangeAction(t, evalAction, map[string]any{
		"templateKey": "xianyu.v2",
		"actionKey":   "settings",
		"valuesJson":  mustJSONString(t, []DeskValue{{Key: "shipping", Value: "-5"}, {Key: "profit", Value: ""}}),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = sdk.DecodeStrict(badSettingsRaw, &out)
	_ = json.Unmarshal([]byte(out.IssuesJSON), &issues)
	if out.Valid || len(issues) != 2 || issues[0].Key != "shipping" || issues[1].Key != "profit" {
		t.Fatalf("expected 2 settings issues, got %+v", issues)
	}
}

func TestDeskRejectsProtocolViolationsAndControlCharacters(t *testing.T) {
	manifest := loadManifestForTest(t)
	evalAction := actionByID(t, manifest, "business.desk.evaluate")

	base := []DeskValue{
		{Key: "model", Value: "手机"},
		{Key: "condition", Value: "近全新"},
		{Key: "inspection", Value: "已测功能正常"},
		{Key: "defects", Value: "无"},
		{Key: "cost", Value: "1000"},
		{Key: "fees", Value: "0"},
		{Key: "shipping", Value: "0"},
		{Key: "profit", Value: "100"},
	}

	// Reject duplicate key, unknown key, unknown action, unknown template, malformed/null valuesJson, >len(fields).
	for _, tc := range []struct {
		name        string
		templateKey string
		actionKey   string
		valuesJSON  string
	}{
		{"duplicate-key", "xianyu.v2", "approve", mustJSONString(t, append(append([]DeskValue(nil), base...), base[0]))},
		{"unknown-key", "xianyu.v2", "approve", mustJSONString(t, append(append([]DeskValue(nil), base...), DeskValue{Key: "grant", Value: "owner"}))},
		{"unknown-action", "xianyu.v2", "arbitrary", mustJSONString(t, base)},
		{"unknown-template", "missing.v1", "approve", mustJSONString(t, base)},
		{"null-values", "xianyu.v2", "approve", "null"},
		{"object-values", "xianyu.v2", "approve", `{"model":"x"}`},
		{"missing-value-field", "xianyu.v2", "approve", `[{"key":"model"}]`},
		{"extra-field-in-value", "xianyu.v2", "approve", `[{"key":"model","value":"x","extra":1}]`},
		{"too-many-values", "xianyu.v2", "settings", mustJSONString(t, []DeskValue{{Key: "shipping", Value: "0"}, {Key: "profit", Value: "0"}, {Key: "cost", Value: "0"}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exchangeAction(t, evalAction, map[string]any{
				"templateKey": tc.templateKey,
				"actionKey":   tc.actionKey,
				"valuesJson":  tc.valuesJSON,
			}); !errors.Is(err, sdk.ErrRejected) {
				t.Fatalf("%s expected sdk.ErrRejected, got %v", tc.name, err)
			}
		})
	}

	// Reject unicode.Cf (RLO / zero-width), newline in short, control chars in memo, rune length limits.
	for _, tc := range []struct {
		name    string
		key     string
		val     string
		wantBad bool
	}{
		{"short-rlo-cf", "model", "iPhone\u202e15", true},
		{"short-zwsp-cf", "model", "iPhone\u200b15", true},
		{"short-newline", "model", "line1\nline2", true},
		{"short-80-runes", "model", strings.Repeat("机", 80), false},
		{"short-81-runes", "model", strings.Repeat("机", 81), true},
		{"memo-newline-ok", "defects", "行一\n行二", false},
		{"memo-tab-bad", "defects", "行一\t行二", true},
		{"memo-1000-runes", "defects", strings.Repeat("瑕", 1000), false},
		{"memo-1001-runes", "defects", strings.Repeat("瑕", 1001), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vals := append([]DeskValue(nil), base...)
			for i := range vals {
				if vals[i].Key == tc.key {
					vals[i].Value = tc.val
				}
			}
			raw, err := exchangeAction(t, evalAction, map[string]any{
				"templateKey": "xianyu.v2",
				"actionKey":   "draft",
				"valuesJson":  mustJSONString(t, vals),
			})
			if err != nil {
				t.Fatal(err)
			}
			var out deskEvaluateOutput
			_ = sdk.DecodeStrict(raw, &out)
			if out.Valid == tc.wantBad {
				t.Fatalf("%s expected bad=%v, got valid=%v issues=%s", tc.name, tc.wantBad, out.Valid, out.IssuesJSON)
			}
		})
	}
}

func TestDateFieldValidationAndModuleNormalization(t *testing.T) {
	dateField := DeskField{Key: "when", Label: "日期", Control: "date", Required: true}
	if !validField(dateField, "2026-12-25") {
		t.Fatal("expected valid YYYY-MM-DD date")
	}
	for _, bad := range []string{"2026-02-30", "2026/12/25", "25-12-2026", "not-a-date", ""} {
		if validField(dateField, bad) {
			t.Fatalf("expected invalid date %q to fail", bad)
		}
	}
	if _, err := normalizeModule(Module{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty module, got %v", err)
	}
}
