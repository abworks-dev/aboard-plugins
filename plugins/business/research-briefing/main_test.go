package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

type memKVItem struct {
	value     []byte
	version   int64
	updatedAt string
}

type memKVBroker struct {
	mu      sync.Mutex
	allowed bool
	entries map[string]memKVItem
}

func newMemKVBroker(allowed bool) *memKVBroker {
	return &memKVBroker{
		allowed: allowed,
		entries: make(map[string]memKVItem),
	}
}

func (b *memKVBroker) Handle(_ context.Context, req sdk.HostCallRequest) (json.RawMessage, error) {
	if !b.allowed {
		return nil, sdk.NewToolError(sdk.CodePermissionDenied, "kv storage permission not declared")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch req.Method {
	case sdk.MethodKVPut:
		var p sdk.KVPutParams
		if err := sdk.DecodeStrict(req.Params, &p); err != nil {
			return nil, sdk.NewToolError(sdk.CodeInvalidInput, "bad kv.put params")
		}
		raw, err := base64.StdEncoding.DecodeString(p.ValueBase64)
		if err != nil {
			return nil, sdk.NewToolError(sdk.CodeInvalidInput, "bad base64")
		}
		cur, exists := b.entries[p.Key]
		if p.ExpectedVersion != nil {
			if (*p.ExpectedVersion == 0 && exists) || (*p.ExpectedVersion > 0 && (!exists || cur.version != *p.ExpectedVersion)) {
				return nil, sdk.NewToolError(sdk.CodeConflict, "kv version conflict")
			}
		}
		nextVer := cur.version + 1
		updatedAt := "2026-12-26T09:00:00Z"
		b.entries[p.Key] = memKVItem{value: raw, version: nextVer, updatedAt: updatedAt}
		return json.Marshal(sdk.KVPutResult{
			Key:       p.Key,
			Version:   nextVer,
			SizeBytes: int64(len(raw)),
			UpdatedAt: updatedAt,
		})
	case sdk.MethodKVGet:
		var p sdk.KVGetParams
		if err := sdk.DecodeStrict(req.Params, &p); err != nil {
			return nil, sdk.NewToolError(sdk.CodeInvalidInput, "bad kv.get params")
		}
		cur, exists := b.entries[p.Key]
		if !exists {
			return json.Marshal(sdk.KVGetResult{Found: false})
		}
		return json.Marshal(sdk.KVGetResult{
			Found:       true,
			Key:         p.Key,
			ValueBase64: base64.StdEncoding.EncodeToString(cur.value),
			Version:     cur.version,
			SizeBytes:   int64(len(cur.value)),
			UpdatedAt:   cur.updatedAt,
		})
	case sdk.MethodKVList:
		var p sdk.KVListParams
		if err := sdk.DecodeStrict(req.Params, &p); err != nil {
			return nil, sdk.NewToolError(sdk.CodeInvalidInput, "bad kv.list params")
		}
		keys := make([]string, 0, len(b.entries))
		for k := range b.entries {
			if strings.HasPrefix(k, p.Prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		items := make([]sdk.KVListItem, 0, len(keys))
		for _, k := range keys {
			if p.Limit > 0 && len(items) >= p.Limit {
				break
			}
			it := b.entries[k]
			items = append(items, sdk.KVListItem{
				Key:       k,
				Version:   it.version,
				SizeBytes: int64(len(it.value)),
				UpdatedAt: it.updatedAt,
			})
		}
		return json.Marshal(sdk.KVListResult{Items: items})
	default:
		return nil, sdk.NewToolError(sdk.CodePermissionDenied, "unsupported method")
	}
}

func loadManifest(t *testing.T) sdk.Manifest {
	t.Helper()
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m sdk.Manifest
	if err := sdk.DecodeStrict(raw, &m); err != nil {
		t.Fatalf("decode manifest.json: %v", err)
	}
	m.Platform = "windows-amd64"
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	return m
}

func invokeAction(t *testing.T, m sdk.Manifest, actionID string, input any, broker *memKVBroker) (json.RawMessage, error) {
	t.Helper()
	var action sdk.Action
	for _, a := range m.Actions {
		if a.ID == actionID {
			action = a
			break
		}
	}
	if action.ID == "" {
		t.Fatalf("action %q not found", actionID)
	}
	rawIn, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	requests, send := io.Pipe()
	receive, responses := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := sdk.ServeWithOptions(ctx, requests, responses, handlers, sdk.ServeOptions{MaxFrameBytes: maxBriefingFrame})
		_ = requests.CloseWithError(err)
		_ = responses.CloseWithError(err)
		done <- err
	}()
	opts := sdk.ExchangeOptions{MaxFrameBytes: m.EffectiveMaxFrameBytes()}
	if broker != nil {
		opts.HostCall = broker.Handle
	}
	out, exErr := sdk.ExchangeWithOptions(ctx, receive, send, action, "0123456789abcdef0123456789abcdef", rawIn, opts)
	_ = send.CloseWithError(exErr)
	_ = receive.CloseWithError(exErr)
	serveErr := <-done
	if exErr == nil && serveErr != nil {
		t.Fatalf("serve failed: %v", serveErr)
	}
	return out, exErr
}

func sampleBriefing() BriefingPayload {
	return BriefingPayload{
		Topic:   "Q4 知识检索增强与插件沙箱安全进展",
		Summary: "并行工作流与隔离插件微应用完成验证。",
		Sections: []BriefingSection{
			{
				Heading:    "混合检索与引用回溯",
				Highlights: []string{"词项与向量融合召回率提升", "每条结论绑定文档修订锚点"},
				Confidence: 0.92,
			},
			{
				Heading:    "双层沙箱与托管存储",
				Highlights: []string{"进程与浏览器 iframe 双重隔离", "支持乐观锁版本校验"},
				Confidence: 0.88,
			},
		},
		Citations: []BriefingCitation{
			{DocID: "DOC-ROADMAP-2026Q4", Title: "Q4 路线图", Score: 0.95},
			{DocID: "DOC-ARCH-SEC-2026", Title: "沙箱安全架构", Score: 0.90},
		},
	}
}

func TestSummarizeNestedSchemaAndDeterministicMetrics(t *testing.T) {
	m := loadManifest(t)
	outRaw, err := invokeAction(t, m, "briefing.summarize", SummarizeInput{Briefing: ptrBriefing(sampleBriefing())}, nil)
	if err != nil {
		t.Fatalf("briefing.summarize failed: %v", err)
	}
	var out SummarizeOutput
	if err := sdk.DecodeStrict(outRaw, &out); err != nil {
		t.Fatal(err)
	}
	if out.SectionCount != 2 || out.CitationCount != 2 || out.HighlightCount != 4 {
		t.Fatalf("unexpected counts: %+v", out)
	}
	if out.AverageConfidence != 0.9 {
		t.Fatalf("averageConfidence = %v, want 0.9", out.AverageConfidence)
	}
	if len(out.Digest) != 64 || !strings.Contains(out.Markdown, "DOC-ROADMAP-2026Q4") {
		t.Fatalf("unexpected digest/markdown: digest=%q", out.Digest)
	}
}

func TestBriefingKVSaveListGetAndOptimisticCAS(t *testing.T) {
	m := loadManifest(t)
	broker := newMemKVBroker(true)

	// 1. Create-only save (expectedVersion = 0)
	v0 := int64(0)
	saveRaw, err := invokeAction(t, m, "briefing.save", SaveInput{
		BriefingID:      "q4-weekly-01",
		ExpectedVersion: &v0,
		Briefing:        ptrBriefing(sampleBriefing()),
	}, broker)
	if err != nil {
		t.Fatalf("briefing.save create failed: %v", err)
	}
	var saved SaveOutput
	if err := sdk.DecodeStrict(saveRaw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Version != 1 || saved.Key != "briefing:q4-weekly-01" || saved.SizeBytes <= 0 {
		t.Fatalf("unexpected save output: %+v", saved)
	}

	// 2. Stale CAS save (expectedVersion = 0 again) must return structured CONFLICT ToolError
	_, err = invokeAction(t, m, "briefing.save", SaveInput{
		BriefingID:      "q4-weekly-01",
		ExpectedVersion: &v0,
		Briefing:        ptrBriefing(sampleBriefing()),
	}, broker)
	var toolErr *sdk.ToolError
	if !errors.As(err, &toolErr) || toolErr.Code != sdk.CodeConflict {
		t.Fatalf("expected CONFLICT ToolError on stale CAS, got %v", err)
	}

	// 3. List returns saved snapshot metadata
	listRaw, err := invokeAction(t, m, "briefing.list", ListInput{Limit: 10}, broker)
	if err != nil {
		t.Fatalf("briefing.list failed: %v", err)
	}
	var listed ListOutput
	if err := sdk.DecodeStrict(listRaw, &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Count != 1 || len(listed.Items) != 1 || listed.Items[0].BriefingID != "q4-weekly-01" || listed.Items[0].Version != 1 {
		t.Fatalf("unexpected list output: %+v", listed)
	}

	// 4. Get returns stored briefing content
	getRaw, err := invokeAction(t, m, "briefing.get", GetInput{BriefingID: "q4-weekly-01"}, broker)
	if err != nil {
		t.Fatalf("briefing.get failed: %v", err)
	}
	var got GetOutput
	if err := sdk.DecodeStrict(getRaw, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Found || got.Version != 1 || got.SectionCount != 2 || !strings.Contains(got.Markdown, "混合检索与引用回溯") {
		t.Fatalf("unexpected get output: %+v", got)
	}

	// 5. Denied KV permission fails closed with PERMISSION_DENIED
	deniedBroker := newMemKVBroker(false)
	_, err = invokeAction(t, m, "briefing.list", ListInput{}, deniedBroker)
	toolErr = nil
	if !errors.As(err, &toolErr) || toolErr.Code != sdk.CodePermissionDenied {
		t.Fatalf("expected PERMISSION_DENIED when KV unavailable, got %v", err)
	}
}

func TestUIAppHTMLBundleValidationAndPackRoundTrip(t *testing.T) {
	m := loadManifest(t)
	uiHTML, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if err := sdk.ValidateUIAppHTML(uiHTML, m.UIApp.EffectiveMaxBytes()); err != nil {
		t.Fatalf("ui/index.html failed ValidateUIAppHTML: %v", err)
	}
	if !strings.Contains(string(uiHTML), "aboard.isolated-app/1") || !strings.Contains(string(uiHTML), "action.request") {
		t.Fatal("ui/index.html must speak aboard.isolated-app/1 action.request protocol")
	}
	pkgBytes, err := sdk.PackWithUIApp(m, []byte("synthetic-worker-bytes"), uiHTML)
	if err != nil {
		t.Fatalf("PackWithUIApp failed: %v", err)
	}
	sum := sha256.Sum256(pkgBytes)
	gotManifest, _, gotUI, err := sdk.InspectWithUIApp(pkgBytes, hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatalf("InspectWithUIApp failed: %v", err)
	}
	if string(gotUI) != string(uiHTML) || gotManifest.UIAppSHA256 == "" {
		t.Fatal("InspectWithUIApp returned mismatched ui/index.html bytes")
	}
}

func ptrBriefing(b BriefingPayload) *BriefingPayload { return &b }
