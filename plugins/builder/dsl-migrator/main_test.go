package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/builder"
	"github.com/abworks-dev/aboard-host/pluginsdk/builder/testkit"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/dsl"
)

func syntheticSourceHostHandler(files map[string]string) builder.HostCallHandler {
	return func(_ context.Context, req builder.HostCallRequest) (json.RawMessage, error) {
		switch req.Method {
		case builder.MethodSourceList:
			var p builder.SourceListParams
			if err := builder.DecodeStrict(req.Params, &p); err != nil {
				return nil, builder.NewBuilderError(builder.CodeInvalidInput, "bad source.list")
			}
			entries := make([]builder.SourceListEntry, 0, len(files))
			for path, content := range files {
				entries = append(entries, builder.SourceListEntry{
					Path:      path,
					SizeBytes: int64(len(content)),
					IsDir:     false,
				})
			}
			raw, _ := json.Marshal(builder.SourceListResult{SourceID: p.SourceID, Entries: entries})
			return raw, nil
		case builder.MethodSourceRead:
			var p builder.SourceReadParams
			if err := builder.DecodeStrict(req.Params, &p); err != nil {
				return nil, builder.NewBuilderError(builder.CodeInvalidInput, "bad source.read")
			}
			content, ok := files[p.Path]
			if !ok {
				return nil, builder.NewBuilderError(builder.CodeNotFound, "missing file")
			}
			raw, _ := json.Marshal(builder.SourceReadResult{
				SourceID:   p.SourceID,
				Path:       p.Path,
				Content:    content,
				BytesRead:  len(content),
				TotalBytes: int64(len(content)),
			})
			return raw, nil
		default:
			return nil, builder.NewBuilderError(builder.CodePermissionDenied, "dsl-migrator must not call non-source methods")
		}
	}
}

func assertAllItemsHaveSeenEvidence(t *testing.T, ir builder.ReverseSpecIR) {
	t.Helper()
	if err := ir.Validate(); err != nil {
		t.Fatalf("ReverseSpecIR.Validate failed: %v", err)
	}
	evMap := make(map[string]builder.ReverseSpecEvidence, len(ir.Evidence))
	for _, ev := range ir.Evidence {
		evMap[ev.ID] = ev
	}
	check := func(kind, id string, refs []string) {
		if len(refs) == 0 {
			t.Fatalf("%s %q missing evidenceIds (Host requires >=1)", kind, id)
		}
		for _, rid := range refs {
			ev, ok := evMap[rid]
			if !ok {
				t.Fatalf("%s %q references unknown evidenceId %q", kind, id, rid)
			}
			if ev.Tier != builder.TierSeen {
				t.Fatalf("%s %q expected seen tier from deterministic parser, got %q", kind, id, ev.Tier)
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

func assertStrictCandidateBlueprint(t *testing.T, raw json.RawMessage) candidateBlueprint {
	t.Helper()
	if err := builder.CheckNoSecretLeak(string(raw), nil); err != nil {
		t.Fatalf("blueprint leaked secret pattern: %v", err)
	}
	if strings.ContainsAny(string(raw), "<>") {
		t.Fatalf("blueprint contains forbidden angle brackets: %s", string(raw))
	}
	var bp candidateBlueprint
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&bp); err != nil {
		t.Fatalf("candidateBlueprint strict decode failed: %v\nraw=%s", err, string(raw))
	}
	if bp.SchemaVersion != "blueprint/1" || bp.SuggestedName == "" || len(bp.EnabledModules) == 0 {
		t.Fatalf("unexpected blueprint header: %+v", bp)
	}
	return bp
}

func TestDSLMigratorSDKConformance(t *testing.T) {
	t.Parallel()
	eng := newMigratorEngine()
	files := map[string]string{
		"schema.sql": `CREATE TABLE tickets (
			id INTEGER PRIMARY KEY,
			title TEXT NOT NULL,
			status TEXT CHECK (status IN ('open', 'in_progress', 'closed')),
			assignee TEXT
		);`,
	}
	var progressCount int
	err := testkit.VerifyEngine(context.Background(), eng, testkit.VerifyOptions{
		Mode:           builder.ModeMigrate,
		Sources:        []builder.SourceKind{builder.SourceDSLFile},
		ValidOptions:   json.RawMessage(`{"sourceFormat":"auto","includeDraftPages":true,"targetScope":"mvp-loop"}`),
		InvalidOptions: json.RawMessage(`{"sourceFormat":"unknown_format"}`),
		ExchangeOptions: builder.ExchangeOptions{
			MaxFrameBytes: maxMigratorFrameBytes,
			HostCall:      syntheticSourceHostHandler(files),
			OnProgress: func(_ builder.ProgressEvent) {
				progressCount++
			},
		},
	})
	if err != nil {
		t.Fatalf("VerifyEngine failed: %v", err)
	}
	if progressCount < 3 {
		t.Fatalf("expected streaming progress events across study/synthesize/verify, got %d", progressCount)
	}
}

func TestDifyYAMLStudyStripsCredentialsAndStrictUnsupportedBlocks(t *testing.T) {
	t.Parallel()
	const leakedSecret = "sk-dify-live-secret-9988776655"
	difyYAML := `app:
  name: 客服知识问答流
  mode: workflow
workflow:
  graph:
    nodes:
      - id: n1
        data:
          type: start
          title: 开始
          variables:
            - variable: customer_question
              label: 客户问题
      - id: n2
        data:
          type: knowledge-retrieval
          title: 检索帮助文档
          api_key: ` + leakedSecret + `
      - id: n3
        data:
          type: human-input
          title: 敏感退款人工审批
      - id: n4
        data:
          type: code
          title: 自定义Python脚本
      - id: n5
        data:
          type: end
          title: 结束
`
	eng := newMigratorEngine()
	opts := builder.ExchangeOptions{
		MaxFrameBytes: maxMigratorFrameBytes,
		HostCall:      syntheticSourceHostHandler(map[string]string{"dify-flow.yaml": difyYAML}),
		SecretValues:  map[string]string{"difyKey": leakedSecret},
	}

	req := builder.StudyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeMigrate,
		Sources:              []builder.SourceManifestItem{{SourceID: "src-dify", Kind: builder.SourceDSLFile, Label: "dify-export"}},
		Options:              json.RawMessage(`{"sourceFormat":"dify","strictUnsupported":false}`),
		AvailableModelBroker: builder.ModelBrokerNone,
	}
	studyResp, hErr, sErr := testkit.Study(context.Background(), eng, req, opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Study failed: host=%v serve=%v", hErr, sErr)
	}
	assertAllItemsHaveSeenEvidence(t, studyResp.ReverseSpec)
	if len(studyResp.ReverseSpec.Workflows) != 1 || len(studyResp.ReverseSpec.Workflows[0].ApprovalPoints) != 1 {
		t.Fatalf("expected 1 workflow with 1 approval point, got %+v", studyResp.ReverseSpec.Workflows)
	}
	if len(studyResp.ReverseSpec.Compliance.Notices) == 0 {
		t.Fatalf("expected stripped credential path notice")
	}
	irBytes, _ := json.Marshal(studyResp.ReverseSpec)
	if strings.Contains(string(irBytes), leakedSecret) {
		t.Fatalf("raw secret leaked into ReverseSpecIR")
	}

	// Synthesize + Verify full pipeline
	synthResp, hErr, sErr := testkit.Synthesize(context.Background(), eng, builder.SynthesizeRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeMigrate,
		ReverseSpec:          &studyResp.ReverseSpec,
		InventorySnapshot:    json.RawMessage(`{"installedPlugins":[],"marketPlugins":[],"consoleConnectors":[]}`),
		Options:              json.RawMessage(`{"sourceFormat":"dify","includeDraftPages":true,"targetScope":"full-modules"}`),
		AvailableModelBroker: builder.ModelBrokerNone,
	}, opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Synthesize failed: host=%v serve=%v", hErr, sErr)
	}
	bp := assertStrictCandidateBlueprint(t, synthResp.Blueprint)
	if len(bp.Modules) == 0 {
		t.Fatalf("expected synthesized modules")
	}

	verResp, hErr, sErr := testkit.Verify(context.Background(), eng, builder.VerifyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		ReverseSpec:          studyResp.ReverseSpec,
		Blueprint:            synthResp.Blueprint,
		Options:              json.RawMessage(`{}`),
		AvailableModelBroker: builder.ModelBrokerNone,
	}, opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Verify failed: host=%v serve=%v", hErr, sErr)
	}
	if verResp.Report.CoverageScore < 80 {
		t.Fatalf("expected high deterministic coverage score, got %+v", verResp.Report)
	}

	// strictUnsupported: true must reject fail-closed when code node is present.
	strictReq := req
	strictReq.Options = json.RawMessage(`{"sourceFormat":"dify","strictUnsupported":true}`)
	_, hErr, _ = testkit.Study(context.Background(), eng, strictReq, opts)
	if !errors.Is(hErr, builder.ErrRejected) {
		t.Fatalf("expected fail-closed rejection with strictUnsupported=true, got %v", hErr)
	}
}

func TestExternalStepSummariesAreNotExecutableGraphs(t *testing.T) {
	for _, prefix := range []string{"wf-n8n-test", "wf-dify-test", "wf-n8n", "wf-dify"} {
		ir := builder.ReverseSpecIR{Workflows: []builder.ReverseSpecWorkflow{{
			ID: prefix, Name: "sample", Steps: []string{"conditional", "approve", "reject"},
		}}}
		raw, err := synthesizeCandidateBlueprint(ir, nil, migratorOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var bp candidateBlueprint
		if err := json.Unmarshal(raw, &bp); err != nil {
			t.Fatal(err)
		}
		if len(bp.Modules) != 1 || bp.Modules[0].WorkflowDraft != nil || bp.Modules[0].DeliveryTier != "follow-up-custom" || bp.Modules[0].GapNote == "" {
			t.Fatalf("%s source graph missing: summary must remain a review item without executable calls", prefix)
		}
	}
}

func TestN8nOpenAPIAndSQLParsers(t *testing.T) {
	t.Parallel()
	const n8nToken = "Bearer secret_n8n_bearer_token_123456"
	files := map[string]string{
		"flow.json": `{
			"name": "订单同步自动化",
			"nodes": [
				{"name": "Webhook Trigger", "type": "n8n-nodes-base.webhook"},
				{"name": "CRM Sync", "type": "n8n-nodes-base.httpRequest", "credentials": {"authorization": "` + n8nToken + `"}},
				{"name": "Notify Team", "type": "n8n-nodes-base.slack"}
			],
			"connections": {"Webhook Trigger": {"main": [[{"node": "CRM Sync"}]]}}
		}`,
		"api.yaml": `openapi: 3.0.3
info:
  title: Order Center API
  license:
    name: MIT
paths:
  /api/v1/orders:
    get:
      summary: 查询订单列表
    post:
      summary: 创建新订单
components:
  securitySchemes:
    bearerAuth:
      type: http
      scheme: bearer
  schemas:
    Order:
      description: 客户订单对象
      properties:
        order_no:
          type: string
        amount:
          type: number
        status:
          type: string
          enum: [draft, paid, shipped]
`,
		"schema.sql": `CREATE TABLE users (
			id INTEGER PRIMARY KEY,
			email TEXT NOT NULL,
			password_hash TEXT NOT NULL
		);
		CREATE TABLE inventory_items (
			id INTEGER PRIMARY KEY,
			sku TEXT NOT NULL,
			price DECIMAL(10,2),
			stock_qty INTEGER,
			status TEXT CHECK (status IN ('available', 'reserved', 'sold'))
		);`,
	}

	eng := newMigratorEngine()
	opts := builder.ExchangeOptions{
		MaxFrameBytes: maxMigratorFrameBytes,
		HostCall:      syntheticSourceHostHandler(files),
		SecretValues:  map[string]string{"n8n": n8nToken},
	}

	studyResp, hErr, sErr := testkit.Study(context.Background(), eng, builder.StudyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeDecompose,
		Sources:              []builder.SourceManifestItem{{SourceID: "src-multi", Kind: builder.SourceLocalDir, Label: "multi-dsl"}},
		Options:              json.RawMessage(`{"sourceFormat":"auto","targetScope":"full-modules"}`),
		AvailableModelBroker: builder.ModelBrokerNone,
	}, opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("multi-format Study failed: host=%v serve=%v", hErr, sErr)
	}
	ir := studyResp.ReverseSpec
	assertAllItemsHaveSeenEvidence(t, ir)
	if len(ir.Entities) < 2 || len(ir.Workflows) < 2 || len(ir.Surfaces) < 2 {
		t.Fatalf("expected entities/workflows/surfaces from n8n+openapi+sql, got ent=%d wf=%d surf=%d", len(ir.Entities), len(ir.Workflows), len(ir.Surfaces))
	}
	hasReplaceCore := false
	for _, c := range ir.Capabilities {
		if c.ReplaceWithAboardCore {
			hasReplaceCore = true
			break
		}
	}
	if !hasReplaceCore {
		t.Fatalf("expected auth/users/notify capabilities marked replaceWithAboardCore=true")
	}

	inv := json.RawMessage(`{
		"installedPlugins": [],
		"marketPlugins": [],
		"consoleConnectors": [{"connectorId": "conn-http-1", "displayName": "外部服务 API 连接", "enabled": true}]
	}`)
	synthResp, hErr, sErr := testkit.Synthesize(context.Background(), eng, builder.SynthesizeRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeDecompose,
		ReverseSpec:          &ir,
		InventorySnapshot:    inv,
		Options:              json.RawMessage(`{"includeDraftPages":true,"targetScope":"full-modules"}`),
		AvailableModelBroker: builder.ModelBrokerNone,
	}, opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Synthesize failed: host=%v serve=%v", hErr, sErr)
	}
	bp := assertStrictCandidateBlueprint(t, synthResp.Blueprint)
	hasDeclDraft, hasWFDraft, hasConnectorRef := false, false, false
	for _, m := range bp.Modules {
		if m.DeclarativeAppDraft != nil {
			hasDeclDraft = true
			if m.DeclarativeAppDraft.SchemaVersion != "aboard.declarative-app/1" || len(m.DeclarativeAppDraft.Spec.Tables) == 0 {
				t.Fatalf("invalid declarative app draft: %+v", m.DeclarativeAppDraft)
			}
		}
		if m.WorkflowDraft != nil {
			hasWFDraft = true
			if err := dsl.ValidateWorkflow2(*m.WorkflowDraft); err != nil {
				t.Fatalf("synthesized workflow/2 draft failed shared dsl.ValidateWorkflow2: %v", err)
			}
		}
		if m.ClaimedRef != nil && m.ClaimedRef.Kind == "console_connector" && m.ClaimedRef.ConnectorID == "conn-http-1" {
			hasConnectorRef = true
		}
	}
	if !hasDeclDraft || !hasWFDraft || !hasConnectorRef {
		t.Fatalf("expected declarative draft (%v), workflow draft (%v), and grounded connector ref (%v)", hasDeclDraft, hasWFDraft, hasConnectorRef)
	}
}

func TestEmbeddedURLAndHeaderCredentialsStrippedBySharedDSL(t *testing.T) {
	t.Parallel()
	const (
		urlPass      = "canary-url-pass-7744"
		urlQueryKey  = "canary-query-key-8855"
		headerSecret = "Bearer canary-header-tok-9966"
	)
	files := map[string]string{
		"hook-flow.json": `{
			"name": "Webhook 脱敏测试流",
			"nodes": [
				{"name": "Webhook", "type": "n8n-nodes-base.webhook"},
				{
					"name": "Call API",
					"type": "n8n-nodes-base.httpRequest",
					"parameters": {
						"url": "https://svc:` + urlPass + `@api.example.invalid/hook?api_key=` + urlQueryKey + `&mode=sync",
						"jsonHeaders": "{\"Authorization\":\"` + headerSecret + `\"}"
					}
				}
			],
			"connections": {"Webhook": {"main": [[{"node": "Call API"}]]}}
		}`,
	}
	eng := newMigratorEngine()
	opts := builder.ExchangeOptions{
		MaxFrameBytes: maxMigratorFrameBytes,
		HostCall:      syntheticSourceHostHandler(files),
		SecretValues: map[string]string{
			"urlPass":      urlPass,
			"urlQueryKey":  urlQueryKey,
			"headerSecret": headerSecret,
		},
	}
	studyResp, hErr, sErr := testkit.Study(context.Background(), eng, builder.StudyRequest{
		Scope:                builder.ScopeConsole,
		OperationID:          testkit.DefaultOperationID,
		Mode:                 builder.ModeMigrate,
		Sources:              []builder.SourceManifestItem{{SourceID: "src-url", Kind: builder.SourceDSLFile, Label: "hook-export"}},
		Options:              json.RawMessage(`{"sourceFormat":"n8n"}`),
		AvailableModelBroker: builder.ModelBrokerNone,
	}, opts)
	if hErr != nil || sErr != nil {
		t.Fatalf("Study failed: host=%v serve=%v", hErr, sErr)
	}
	irBytes, _ := json.Marshal(studyResp.ReverseSpec)
	irText := string(irBytes)
	for _, secret := range []string{urlPass, urlQueryKey, headerSecret} {
		if strings.Contains(irText, secret) {
			t.Fatalf("credential %q leaked into ReverseSpecIR", secret)
		}
	}
	if len(studyResp.ReverseSpec.Compliance.Notices) == 0 ||
		!strings.Contains(strings.Join(studyResp.ReverseSpec.Compliance.Notices, " "), "nodes[1].parameters.url") ||
		!strings.Contains(strings.Join(studyResp.ReverseSpec.Compliance.Notices, " "), "nodes[1].parameters.jsonHeaders") {
		t.Fatalf("expected stripped URL & jsonHeaders paths in compliance notices, got %+v", studyResp.ReverseSpec.Compliance.Notices)
	}
}

func TestDSLMigratorNativeWorkerSubprocess(t *testing.T) {
	worker := os.Getenv("ABOARD_BUILDER_TEST_WORKER")
	if worker == "" {
		t.Skip("set ABOARD_BUILDER_TEST_WORKER to probe a packaged native worker binary")
	}

	desc := runBuilderSubprocess(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (builder.EngineDescriptor, error) {
		return builder.ExchangeDescribe(ctx, r, w, testkit.DefaultOperationID, builder.ExchangeOptions{MaxFrameBytes: maxMigratorFrameBytes})
	})
	if desc.EngineID != migratorEngineID || desc.Scope != builder.ScopeConsole || desc.ModelBroker != builder.ModelBrokerNone {
		t.Fatalf("unexpected subprocess describe: %+v", desc)
	}

	exOpts := builder.ExchangeOptions{
		MaxFrameBytes: maxMigratorFrameBytes,
		HostCall: syntheticSourceHostHandler(map[string]string{
			"orders.sql": "CREATE TABLE orders (id INT PRIMARY KEY, title TEXT, status TEXT CHECK (status IN ('open','closed')));",
		}),
	}
	studyResp := runBuilderSubprocess(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (builder.StudyResponse, error) {
		return builder.ExchangeStudy(ctx, r, w, testkit.DefaultOperationID, builder.StudyRequest{
			Scope:                builder.ScopeConsole,
			OperationID:          testkit.DefaultOperationID,
			Mode:                 builder.ModeMigrate,
			Sources:              []builder.SourceManifestItem{{SourceID: "src-1", Kind: builder.SourceDSLFile, Label: "orders"}},
			Options:              json.RawMessage(`{"sourceFormat":"sql"}`),
			AvailableModelBroker: builder.ModelBrokerNone,
		}, exOpts)
	})
	assertAllItemsHaveSeenEvidence(t, studyResp.ReverseSpec)

	synthResp := runBuilderSubprocess(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (builder.SynthesizeResponse, error) {
		return builder.ExchangeSynthesize(ctx, r, w, testkit.DefaultOperationID, builder.SynthesizeRequest{
			Scope:                builder.ScopeConsole,
			OperationID:          testkit.DefaultOperationID,
			Mode:                 builder.ModeMigrate,
			ReverseSpec:          &studyResp.ReverseSpec,
			InventorySnapshot:    json.RawMessage(`{"installedPlugins":[],"marketPlugins":[],"consoleConnectors":[]}`),
			Options:              json.RawMessage(`{"includeDraftPages":true}`),
			AvailableModelBroker: builder.ModelBrokerNone,
		}, exOpts)
	})
	assertStrictCandidateBlueprint(t, synthResp.Blueprint)

	verResp := runBuilderSubprocess(t, worker, func(ctx context.Context, r io.Reader, w io.Writer) (builder.VerifyResponse, error) {
		return builder.ExchangeVerify(ctx, r, w, testkit.DefaultOperationID, builder.VerifyRequest{
			Scope:                builder.ScopeConsole,
			OperationID:          testkit.DefaultOperationID,
			ReverseSpec:          studyResp.ReverseSpec,
			Blueprint:            synthResp.Blueprint,
			Options:              json.RawMessage(`{}`),
			AvailableModelBroker: builder.ModelBrokerNone,
		}, exOpts)
	})
	if verResp.Report.CoverageScore < 90 {
		t.Fatalf("expected high subprocess verify score, got %+v", verResp.Report)
	}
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
