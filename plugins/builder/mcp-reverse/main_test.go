package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/builder"
	"github.com/abworks-dev/aboard-host/pluginsdk/builder/testkit"
)

type syntheticMCPStub struct {
	files        map[string]string
	mcpResponses map[string]builder.MCPCallToolResult
	llmStudyOut  string
	llmSynthOut  string
	calledTools  []string
	llmCalls     int
}

func (s *syntheticMCPStub) handler() builder.HostCallHandler {
	return func(_ context.Context, req builder.HostCallRequest) (json.RawMessage, error) {
		switch req.Method {
		case builder.MethodSourceList:
			var p builder.SourceListParams
			if err := builder.DecodeStrict(req.Params, &p); err != nil {
				return nil, builder.NewBuilderError(builder.CodeInvalidInput, "bad source.list")
			}
			entries := make([]builder.SourceListEntry, 0, len(s.files))
			for k, v := range s.files {
				entries = append(entries, builder.SourceListEntry{Path: k, SizeBytes: int64(len(v))})
			}
			raw, _ := json.Marshal(builder.SourceListResult{SourceID: p.SourceID, Entries: entries})
			return raw, nil

		case builder.MethodSourceRead:
			var p builder.SourceReadParams
			if err := builder.DecodeStrict(req.Params, &p); err != nil {
				return nil, builder.NewBuilderError(builder.CodeInvalidInput, "bad source.read")
			}
			content, ok := s.files[p.Path]
			if !ok {
				return nil, builder.NewBuilderError(builder.CodeNotFound, "not found")
			}
			raw, _ := json.Marshal(builder.SourceReadResult{
				SourceID: p.SourceID, Path: p.Path, Content: content, BytesRead: len(content), TotalBytes: int64(len(content)),
			})
			return raw, nil

		case builder.MethodMCPCallTool:
			var p builder.MCPCallToolParams
			if err := builder.DecodeStrict(req.Params, &p); err != nil {
				return nil, builder.NewBuilderError(builder.CodeInvalidInput, "bad mcp.call_tool")
			}
			s.calledTools = append(s.calledTools, p.ConnectorID+":"+p.ToolName)
			resp, ok := s.mcpResponses[p.ToolName]
			if !ok {
				return nil, builder.NewBuilderError(builder.CodeNotFound, "unknown synthetic MCP tool")
			}
			raw, _ := json.Marshal(resp)
			return raw, nil

		case builder.MethodLLMComplete:
			var p builder.LLMCompleteParams
			if err := builder.DecodeStrict(req.Params, &p); err != nil {
				return nil, builder.NewBuilderError(builder.CodeInvalidInput, "bad llm.complete")
			}
			s.llmCalls++
			content := s.llmStudyOut
			if strings.Contains(p.SystemPrompt, "Blueprint Synthesizer") {
				content = s.llmSynthOut
			}
			raw, _ := json.Marshal(builder.LLMCompleteResult{Content: content, Model: "synthetic-local"})
			return raw, nil

		default:
			return nil, builder.NewBuilderError(builder.CodePermissionDenied, "unexpected host_call method")
		}
	}
}

func assertValidEvidenceTieredIR(t *testing.T, ir builder.ReverseSpecIR) {
	t.Helper()
	if err := ir.Validate(); err != nil {
		t.Fatalf("ReverseSpecIR.Validate failed: %v", err)
	}
	evMap := map[string]builder.ReverseSpecEvidence{}
	for _, ev := range ir.Evidence {
		evMap[ev.ID] = ev
	}
	check := func(kind, id string, refs []string) {
		if len(refs) == 0 {
			t.Fatalf("%s %q missing evidenceIds (Host requires >=1)", kind, id)
		}
		for _, rid := range refs {
			if _, ok := evMap[rid]; !ok {
				t.Fatalf("%s %q references missing evidenceId %q", kind, id, rid)
			}
		}
	}
	for _, e := range ir.Entities {
		check("entity", e.ID, e.EvidenceIDs)
	}
	for _, s := range ir.Surfaces {
		check("surface", s.ID, s.EvidenceIDs)
	}
	for _, w := range ir.Workflows {
		check("workflow", w.ID, w.EvidenceIDs)
	}
	for _, c := range ir.Capabilities {
		check("capability", c.ID, c.EvidenceIDs)
	}
}

func TestMCPReverseSDKConformance(t *testing.T) {
	t.Parallel()
	eng := newMCPReverseEngine()
	stub := &syntheticMCPStub{
		files: map[string]string{"README.md": "# Demo Tracker\nManages issues and triage workflows."},
	}
	err := testkit.VerifyEngine(context.Background(), eng, testkit.VerifyOptions{
		Mode:           builder.ModeReverse,
		Sources:        []builder.SourceKind{builder.SourceGitRepo},
		ValidOptions:   json.RawMessage(`{"profile":"rea-cleanroom","cleanRoomOnly":true,"allowDeepMode":false,"maxProbeSteps":4}`),
		InvalidOptions: json.RawMessage(`{"profile":"rea-cleanroom","cleanRoomOnly":true,"allowDeepMode":true}`),
		ExchangeOptions: builder.ExchangeOptions{
			MaxFrameBytes: maxMCPReverseFrameBytes,
			HostCall:      stub.handler(),
		},
	})
	if err != nil {
		t.Fatalf("VerifyEngine failed: %v", err)
	}
}

func TestREAProfileCleanRoomStudySynthesizeVerify(t *testing.T) {
	t.Parallel()
	eng := newMCPReverseEngine()
	stub := &syntheticMCPStub{
		files: map[string]string{
			"package.json": `{"name":"seller-helper","dependencies":{"react":"19.0.0"}}`,
		},
		mcpResponses: map[string]builder.MCPCallToolResult{
			"inspect_bundle": {
				Content: json.RawMessage(`{"modules":["item-catalog","buyer-inbox"],"routes":["/items","/inbox"]}`),
				Summary: "Observed item-catalog and buyer-inbox bundle modules",
			},
			"trace_protocol": {
				Content: json.RawMessage(`{"endpoints":["GET /api/items","POST /api/replies/draft"],"auth":"cookie"}`),
				Summary: "Observed read/draft HTTP protocol endpoints",
			},
		},
		llmStudyOut: `{
			"schemaVersion": "reverse-spec/1",
			"engineId": "aboard.builder.mcp-reverse",
			"mode": "replicate",
			"generatedAt": "2026-12-29T02:00:00Z",
			"targetSummary": {
				"title": "商品与买家咨询助手",
				"domain": "二手电商运营",
				"architectureStyle": "Web 管理后台 + 消息自动草稿",
				"detectedStack": ["React", "HTTP API"]
			},
			"entities": [
				{"id":"ent-item","name":"商品台账","description":"管理在售商品与库存","fields":["title","price","status"],"states":["draft","active","sold"],"evidenceIds":["ev-2"]}
			],
			"surfaces": [
				{"id":"surf-inbox","title":"买家咨询收件箱","kind":"workspace-page","summary":"集中查看并人工审阅回复草稿","actions":["查看对话","生成草稿","人工发送"],"evidenceIds":["ev-2","ev-3"]}
			],
			"workflows": [
				{"id":"wf-reply","name":"买家咨询草稿审批流","trigger":"incoming_message","steps":["检索商品信息","生成回复草稿","高风险改价人工审批"],"approvalPoints":["改价与退款审批"],"evidenceIds":["ev-3","ev-inf-1"]}
			],
			"capabilities": [
				{"id":"cap-auth","name":"账号认证与权限","kind":"platform","replaceWithAboardCore":true,"reason":"由 Aboard 底座主体替代","evidenceIds":["ev-3"]}
			],
			"evidence": [
				{"id":"ev-1","tier":"seen","sourceRef":"seller-helper/package.json","probe":"source.read","summary":"读取前端依赖清单"},
				{"id":"ev-2","tier":"seen","sourceRef":"mcp://rea-mcp/inspect_bundle","probe":"mcp.inspect_bundle","summary":"实测商品与收件箱路由"},
				{"id":"ev-3","tier":"seen","sourceRef":"mcp://rea-mcp/trace_protocol","probe":"mcp.trace_protocol","summary":"实测回复草稿接口"},
				{"id":"ev-inf-1","tier":"inferred","sourceRef":"mcp://rea-mcp/trace_protocol","probe":"llm.complete","summary":"推断改价回复需人工审批"},
				{"id":"ev-unk-1","tier":"unknown","sourceRef":"external/private-ws","probe":"llm.complete","summary":"上游私有推送鉴权细节未知"}
			],
			"compliance": {"cleanRoomVerified":true,"deepModeUsed":false,"licenses":["MIT"],"notices":[],"risks":["禁止复刻第三方抓包逻辑"]},
			"unresolvedQuestions": [{"id":"q-1","question":"首期是否仅开放草稿人工审批？","defaultChoice":"是"}]
		}`,
		llmSynthOut: `{
			"schemaVersion": "blueprint/1",
			"suggestedName": "商品与买家咨询助手",
			"goalSummary": "洁净室复刻商品台账与买家咨询审批闭环。",
			"enabledModules": ["business-app", "workflow", "connectors"],
			"pages": [{"id":"inbox","title":"买家咨询收件箱","section":"business","group":"客服","summary":"人工审阅回复草稿","objects":["商品台账"],"capabilityId":"business-app","enabled":true}],
			"modules": [
				{"id":"wf-reply","name":"买家咨询草稿审批流","resourceKind":"workflow","capabilityId":"workflow","strategy":"custom-build","rationale":"核心回复流程","deliveryTier":"immediate"},
				{"id":"cap-auth","name":"账号认证与权限","resourceKind":"plugin","capabilityId":"business-app","strategy":"replace-builtin","rationale":"Aboard 底座替代","deliveryTier":"immediate"}
			]
		}`,
	}

	var progressEvents []builder.ProgressEvent
	exOpts := builder.ExchangeOptions{
		MaxFrameBytes: maxMCPReverseFrameBytes,
		HostCall:      stub.handler(),
		OnProgress: func(ev builder.ProgressEvent) {
			progressEvents = append(progressEvents, ev)
		},
	}

	studyReq := builder.StudyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeReplicate,
		Brief:                "洁净室复刻商品与买家咨询助手",
		Sources:              []builder.SourceManifestItem{{SourceID: "src-1", Kind: builder.SourceBinaryOrBundle, Label: "seller-helper"}},
		Options:              json.RawMessage(`{"profile":"rea-cleanroom","mcpConnectorId":"rea-mcp","cleanRoomOnly":true,"allowDeepMode":false,"maxProbeSteps":4}`),
		DeepModeAuthorized:   false,
		AvailableModelBroker: builder.ModelBrokerLLM,
		MCPBindings: []builder.MCPToolBinding{
			{ConnectorID: "rea-mcp", DisplayName: "REA Read-Only MCP", AllowedTools: []string{"inspect_bundle", "trace_protocol", "decompile_module"}},
		},
	}

	studyResp, hErr, sErr := testkit.Study(context.Background(), eng, studyReq, exOpts)
	if hErr != nil || sErr != nil {
		t.Fatalf("REA Study failed: host=%v serve=%v", hErr, sErr)
	}
	assertValidEvidenceTieredIR(t, studyResp.ReverseSpec)
	if !studyResp.ReverseSpec.Compliance.CleanRoomVerified || studyResp.ReverseSpec.Compliance.DeepModeUsed {
		t.Fatalf("expected cleanRoomVerified=true deepModeUsed=false, got %+v", studyResp.ReverseSpec.Compliance)
	}
	// Verify decompile_module was NOT called in cleanRoomOnly mode!
	if slices.Contains(stub.calledTools, "rea-mcp:decompile_module") {
		t.Fatalf("deep tool decompile_module must NOT be called in clean-room mode")
	}
	if !slices.Contains(stub.calledTools, "rea-mcp:inspect_bundle") || !slices.Contains(stub.calledTools, "rea-mcp:trace_protocol") {
		t.Fatalf("expected rea clean-room probes to run, got %v", stub.calledTools)
	}
	if len(progressEvents) < 3 {
		t.Fatalf("expected streaming progress events, got %d", len(progressEvents))
	}

	// Verify all three evidence tiers (seen, inferred, unknown) exist.
	tiers := map[builder.EvidenceTier]int{}
	for _, ev := range studyResp.ReverseSpec.Evidence {
		tiers[ev.Tier]++
	}
	if tiers[builder.TierSeen] == 0 || tiers[builder.TierInferred] == 0 || tiers[builder.TierUnknown] == 0 {
		t.Fatalf("expected seen/inferred/unknown evidence tiers, got %+v", tiers)
	}

	// Synthesize & Verify
	synthResp, hErr, sErr := testkit.Synthesize(context.Background(), eng, builder.SynthesizeRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeReplicate,
		ReverseSpec:          &studyResp.ReverseSpec,
		InventorySnapshot:    json.RawMessage(`{"installedPlugins":[],"marketPlugins":[],"consoleConnectors":[]}`),
		Options:              studyReq.Options,
		AvailableModelBroker: builder.ModelBrokerLLM,
	}, exOpts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Synthesize failed: host=%v serve=%v", hErr, sErr)
	}

	verResp, hErr, sErr := testkit.Verify(context.Background(), eng, builder.VerifyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		ReverseSpec:          studyResp.ReverseSpec,
		Blueprint:            synthResp.Blueprint,
		Options:              studyReq.Options,
		AvailableModelBroker: builder.ModelBrokerLLM,
	}, exOpts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Verify failed: host=%v serve=%v", hErr, sErr)
	}
	if verResp.Report.CoverageScore != 100 {
		t.Fatalf("expected 100%% coverage score, got %+v", verResp.Report)
	}
}

func TestCraftAnythingProfileAndParityVerifyLoop(t *testing.T) {
	t.Parallel()
	eng := newMCPReverseEngine()
	stub := &syntheticMCPStub{
		mcpResponses: map[string]builder.MCPCallToolResult{
			"study_dom": {
				Content: json.RawMessage(`{"sections":["header","kanban-board","detail-drawer"]}`),
				Summary: "Captured clean-room DOM sections",
			},
			"inspect_layout": {
				Content: json.RawMessage(`{"layout":"sidebar+board","density":"compact"}`),
				Summary: "Captured layout hierarchy",
			},
			"check_parity": {
				Content: json.RawMessage(`{"parityScore":88,"missingFeatures":["键盘快捷键筛选"],"suggestions":["为看板补充按状态快速筛选条"]}`),
				Summary: "Completed read-only parity check",
			},
		},
	}
	exOpts := builder.ExchangeOptions{MaxFrameBytes: maxMCPReverseFrameBytes, HostCall: stub.handler()}
	optsJSON := json.RawMessage(`{"profile":"craft-anything-cleanroom","mcpConnectorId":"craft-mcp","targetUrl":"https://demo.example.com/board","cleanRoomOnly":true,"enableVerifyLoop":true}`)
	bindings := []builder.MCPToolBinding{
		{ConnectorID: "craft-mcp", DisplayName: "Craft-Anything MCP", AllowedTools: []string{"study_dom", "inspect_layout", "check_parity"}},
	}

	studyResp, hErr, sErr := testkit.Study(context.Background(), eng, builder.StudyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeReplicate,
		Brief:                "复刻看板应用交互布局",
		Sources:              []builder.SourceManifestItem{{SourceID: "web-1", Kind: builder.SourceWebURL, Label: "https://demo.example.com/board"}},
		Options:              optsJSON,
		AvailableModelBroker: builder.ModelBrokerNone, // tests deterministic fallback cleanly
		MCPBindings:          bindings,
	}, exOpts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Craft-Anything Study failed: host=%v serve=%v", hErr, sErr)
	}
	assertValidEvidenceTieredIR(t, studyResp.ReverseSpec)
	if !slices.Contains(stub.calledTools, "craft-mcp:study_dom") || !slices.Contains(stub.calledTools, "craft-mcp:inspect_layout") {
		t.Fatalf("expected study_dom and inspect_layout probes, got %v", stub.calledTools)
	}

	synthResp, hErr, sErr := testkit.Synthesize(context.Background(), eng, builder.SynthesizeRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeReplicate,
		ReverseSpec:          &studyResp.ReverseSpec,
		InventorySnapshot:    json.RawMessage(`{"installedPlugins":[],"marketPlugins":[],"consoleConnectors":[]}`),
		Options:              optsJSON,
		AvailableModelBroker: builder.ModelBrokerNone,
		MCPBindings:          bindings,
	}, exOpts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Synthesize failed: host=%v serve=%v", hErr, sErr)
	}

	verResp, hErr, sErr := testkit.Verify(context.Background(), eng, builder.VerifyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		ReverseSpec:          studyResp.ReverseSpec,
		Blueprint:            synthResp.Blueprint,
		Options:              optsJSON,
		AvailableModelBroker: builder.ModelBrokerNone,
		MCPBindings:          bindings,
	}, exOpts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Verify failed: host=%v serve=%v", hErr, sErr)
	}
	if !slices.Contains(stub.calledTools, "craft-mcp:check_parity") {
		t.Fatalf("expected craft-anything check_parity MCP tool to run in Verify, got %v", stub.calledTools)
	}
	foundParityHint := false
	for _, r := range verResp.Report.SuggestedRefinements {
		if strings.Contains(r, "键盘快捷键筛选") {
			foundParityHint = true
			break
		}
	}
	if !foundParityHint {
		t.Fatalf("expected parity missing feature hint merged into verification report, got %+v", verResp.Report.SuggestedRefinements)
	}
}

func TestGenericProfileCustomToolsAndFailClosedSecurityGuards(t *testing.T) {
	t.Parallel()
	eng := newMCPReverseEngine()

	// 1. Custom read-only probe tools work with zero Go code edits.
	stub := &syntheticMCPStub{
		mcpResponses: map[string]builder.MCPCallToolResult{
			"inspect_routes": {Content: json.RawMessage(`{"routes":["/orders"]}`), Summary: "Observed /orders route"},
		},
	}
	exOpts := builder.ExchangeOptions{MaxFrameBytes: maxMCPReverseFrameBytes, HostCall: stub.handler()}
	customOpts := json.RawMessage(`{"profile":"generic-mcp-probe","mcpConnectorId":"future-mcp","customProbeTools":"inspect_routes"}`)
	studyResp, hErr, sErr := testkit.Study(context.Background(), eng, builder.StudyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeReverse,
		Sources:              []builder.SourceManifestItem{},
		Options:              customOpts,
		AvailableModelBroker: builder.ModelBrokerNone,
		MCPBindings: []builder.MCPToolBinding{
			{ConnectorID: "future-mcp", DisplayName: "Future Reverse MCP", AllowedTools: []string{"inspect_routes"}},
		},
	}, exOpts)
	if hErr != nil || sErr != nil {
		t.Fatalf("custom probe tool Study failed: host=%v serve=%v", hErr, sErr)
	}
	assertValidEvidenceTieredIR(t, studyResp.ReverseSpec)
	if !slices.Contains(stub.calledTools, "future-mcp:inspect_routes") {
		t.Fatalf("expected custom probe tool future-mcp:inspect_routes to run, got %v", stub.calledTools)
	}

	// 2. Write / destructive MCP tools MUST fail closed in ValidateOptions, ProbeEnv, and guardReadOnlyMCPTool.
	for _, badTool := range []string{"delete_workspace", "exec_shell", "write_file", "drop_table", "run_command", "patch_config", "upload_artifact"} {
		if err := guardReadOnlyMCPTool(badTool); !errors.Is(err, builder.ErrRejected) {
			t.Fatalf("guardReadOnlyMCPTool(%q) did not fail closed: %v", badTool, err)
		}
		badOpts, _ := json.Marshal(map[string]any{
			"profile":          "generic-mcp-probe",
			"mcpConnectorId":   "future-mcp",
			"customProbeTools": badTool,
		})
		valResp, hErr, sErr := testkit.ValidateOptions(context.Background(), eng, testkit.SampleValidateOptionsRequest(builder.ModeReverse, []builder.SourceKind{builder.SourceBrief}, badOpts), exOpts)
		if hErr != nil || sErr != nil || valResp.Valid {
			t.Fatalf("ValidateOptions must reject write tool %q: resp=%+v hErr=%v sErr=%v", badTool, valResp, hErr, sErr)
		}
		probeResp, hErr, sErr := testkit.ProbeEnv(context.Background(), eng, builder.ProbeEnvRequest{Scope: builder.ScopeConsole, Options: badOpts}, exOpts)
		if hErr != nil || sErr != nil || probeResp.Available {
			t.Fatalf("ProbeEnv must report unavailable for write tool %q: resp=%+v", badTool, probeResp)
		}
	}

	// 3. Deep mode WITHOUT Host deepModeAuthorized=true MUST fail closed with CodeDeepModeDenied.
	deepOpts := json.RawMessage(`{"profile":"rea-cleanroom","mcpConnectorId":"rea-mcp","cleanRoomOnly":false,"allowDeepMode":true}`)
	_, hErr, _ = testkit.Study(context.Background(), eng, builder.StudyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeReverse,
		Sources:              []builder.SourceManifestItem{},
		Options:              deepOpts,
		DeepModeAuthorized:   false,
		AvailableModelBroker: builder.ModelBrokerNone,
	}, exOpts)
	var bErr *builder.BuilderError
	if !errors.As(hErr, &bErr) || bErr.Code != builder.CodeDeepModeDenied {
		t.Fatalf("expected CodeDeepModeDenied without host authorization, got %v", hErr)
	}

	// 4. Deep mode WITH Host deepModeAuthorized=true runs authorized deep probe and sets deepModeUsed=true.
	deepStub := &syntheticMCPStub{
		mcpResponses: map[string]builder.MCPCallToolResult{
			"decompile_module": {Content: json.RawMessage(`{"symbols":["initRouter"]}`), Summary: "Authorized deep module inspection"},
		},
	}
	deepResp, hErr, sErr := testkit.Study(context.Background(), eng, builder.StudyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeReverse,
		Sources:              []builder.SourceManifestItem{},
		Options:              deepOpts,
		DeepModeAuthorized:   true,
		AvailableModelBroker: builder.ModelBrokerNone,
		MCPBindings: []builder.MCPToolBinding{
			{ConnectorID: "rea-mcp", DisplayName: "REA MCP", AllowedTools: []string{"decompile_module"}},
		},
	}, builder.ExchangeOptions{MaxFrameBytes: maxMCPReverseFrameBytes, HostCall: deepStub.handler()})
	if hErr != nil || sErr != nil {
		t.Fatalf("authorized deep mode failed: host=%v serve=%v", hErr, sErr)
	}
	if !deepResp.ReverseSpec.Compliance.DeepModeUsed || deepResp.ReverseSpec.Compliance.CleanRoomVerified {
		t.Fatalf("expected deepModeUsed=true cleanRoomVerified=false, got %+v", deepResp.ReverseSpec.Compliance)
	}

	// 5. Credential-bearing or loopback targetUrl must fail closed in ValidateOptions.
	for _, badURL := range []string{"http://example.com", "https://user:pass@example.com", "https://127.0.0.1/admin", "https://169.254.169.254/latest"} {
		badURLOpts, _ := json.Marshal(map[string]any{"profile": "craft-anything-cleanroom", "targetUrl": badURL})
		valResp, hErr, sErr := testkit.ValidateOptions(context.Background(), eng, testkit.SampleValidateOptionsRequest(builder.ModeReplicate, []builder.SourceKind{builder.SourceWebURL}, badURLOpts), exOpts)
		if hErr != nil || sErr != nil || valResp.Valid {
			t.Fatalf("expected targetUrl %q to be rejected, got %+v", badURL, valResp)
		}
	}
}

func TestMCPReverseNativeWorkerSubprocess(t *testing.T) {
	worker := os.Getenv("ABOARD_BUILDER_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_BUILDER_TEST_WORKER to probe a packaged native worker binary")
	}

	desc := runBuilderSubprocess(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (builder.EngineDescriptor, error) {
		return builder.ExchangeDescribe(ctx, r, w, testkit.DefaultOperationID, builder.ExchangeOptions{MaxFrameBytes: maxMCPReverseFrameBytes})
	})
	if desc.EngineID != mcpReverseEngineID || desc.Scope != builder.ScopeConsole || desc.ModelBroker != builder.ModelBrokerLLMOrAgent {
		t.Fatalf("unexpected subprocess describe: %+v", desc)
	}

	probe := runBuilderSubprocess(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (builder.ProbeEnvResponse, error) {
		return builder.ExchangeProbeEnv(ctx, r, w, testkit.DefaultOperationID, builder.ProbeEnvRequest{
			Scope:   builder.ScopeConsole,
			Options: json.RawMessage(`{"profile":"rea-cleanroom","mcpConnectorId":"rea-mcp"}`),
		}, builder.ExchangeOptions{MaxFrameBytes: maxMCPReverseFrameBytes})
	})
	if !probe.Available {
		t.Fatalf("expected subprocess ProbeEnv available=true, got %+v", probe)
	}

	stub := &syntheticMCPStub{
		mcpResponses: map[string]builder.MCPCallToolResult{
			"inspect_bundle": {Content: json.RawMessage(`{"routes":["/orders"]}`), Summary: "Subprocess REA bundle probe"},
		},
	}
	studyResp := runBuilderSubprocess(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (builder.StudyResponse, error) {
		return builder.ExchangeStudy(ctx, r, w, testkit.DefaultOperationID, builder.StudyRequest{
			Scope:                builder.ScopeConsole,
			OperationID:          testkit.DefaultOperationID,
			Mode:                 builder.ModeReverse,
			Brief:                "子进程逆向探针实测",
			Sources:              []builder.SourceManifestItem{},
			Options:              json.RawMessage(`{"profile":"rea-cleanroom","mcpConnectorId":"rea-mcp","cleanRoomOnly":true}`),
			AvailableModelBroker: builder.ModelBrokerNone,
			MCPBindings:          []builder.MCPToolBinding{{ConnectorID: "rea-mcp", DisplayName: "REA", AllowedTools: []string{"inspect_bundle"}}},
		}, builder.ExchangeOptions{MaxFrameBytes: maxMCPReverseFrameBytes, HostCall: stub.handler()})
	})
	assertValidEvidenceTieredIR(t, studyResp.ReverseSpec)
}

func runBuilderSubprocess[T any](t *testing.T, worker string, call func(context.Context, io.Reader, io.Writer) (T, error)) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, worker)
	if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
		cmd.Env = []string{"SystemRoot=" + sysRoot}
	} else {
		cmd.Env = []string{}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	res, err := call(ctx, stdout, stdin)
	if err != nil {
		t.Fatalf("subprocess exchange failed: %v", err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := stdout.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("expected EOF after result, got n=%d err=%v", n, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("worker exit failed: %v", err)
	}
	return res
}
