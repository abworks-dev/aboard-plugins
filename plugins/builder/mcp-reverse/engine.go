package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/builder"
)

const (
	mcpReverseEngineID = "aboard.builder.mcp-reverse"
	mcpReverseVersion  = "1.0.0"
	maxSourceFilesRead = 16
	maxSourceFileBytes = 64 * 1024
	maxTotalSourceByte = 512 * 1024
)

type mcpReverseEngine struct {
	desc builder.EngineDescriptor
	now  func() time.Time
}

func newMCPReverseEngine() *mcpReverseEngine {
	minSteps := minMaxProbeSteps
	maxSteps := maxMaxProbeSteps
	return &mcpReverseEngine{
		desc: builder.EngineDescriptor{
			EngineID:    mcpReverseEngineID,
			DisplayName: "通用 MCP 逆向与洁净室复刻引擎",
			Summary:     "通过宿主受控只读 MCP 探针与模型代理完成多步逆向取证、洁净室行为级复刻、候选蓝图合成与覆盖率核验。",
			Version:     mcpReverseVersion,
			Scope:       builder.ScopeConsole,
			Modes: []builder.Mode{
				builder.ModeReverse,
				builder.ModeDecompose,
				builder.ModeMigrate,
				builder.ModeRefactor,
				builder.ModeReplicate,
			},
			AcceptedSources: []builder.SourceKind{
				builder.SourceBrief,
				builder.SourceGitRepo,
				builder.SourceLocalDir,
				builder.SourceLocalArchive,
				builder.SourceWebURL,
				builder.SourceBinaryOrBundle,
			},
			Stages:      []builder.Stage{builder.StageStudy, builder.StageSynthesize, builder.StageVerify},
			ModelBroker: builder.ModelBrokerLLMOrAgent,
			Capabilities: []string{
				builder.CapCleanRoom,
				builder.CapDeepMode,
				builder.CapMCPBridge,
				builder.CapStreamingProgress,
				builder.CapProbeEnv,
				builder.CapVerifyDiff,
			},
			OptionsSchema: builder.OptionsSchema{
				Type: "object",
				Properties: map[string]builder.OptionProperty{
					"profile": {
						Type:        "enum",
						Title:       "逆向预设 Profile",
						Description: "内置 rea-cleanroom、craft-anything-cleanroom 与通用 generic-mcp-probe。",
						Enum:        []string{profileREACleanRoom, profileCraftAnythingClean, profileGenericMCPProbe},
						Default:     profileREACleanRoom,
					},
					"mcpConnectorId": {
						Type:        "string",
						Title:       "MCP 连接器 ID",
						Description: "控制台已绑定的只读 MCP 逆向服务连接器 ID（留空时仅分析脱敏来源）。",
						MaxLength:   128,
					},
					"targetUrl": {
						Type:        "string",
						Title:       "目标 HTTPS 地址",
						Description: "可选：供网页洁净室探针（如 craft-anything）参考的目标 HTTPS 地址。",
						MaxLength:   512,
					},
					"cleanRoomOnly": {
						Type:        "boolean",
						Title:       "强制洁净室模式",
						Description: "默认开启：仅提取行为规格与实测证据，不搬运专有源码或版权素材。",
						Default:     true,
					},
					"allowDeepMode": {
						Type:        "boolean",
						Title:       "允许深度分析模式",
						Description: "须先关闭 cleanRoomOnly 并由宿主显式二次授权后方可启用深层探针。",
						Default:     false,
					},
					"maxProbeSteps": {
						Type:        "integer",
						Title:       "最大探针步数",
						Description: "单次 Study 允许执行的只读 MCP 探针调用上限（1..16）。",
						Minimum:     &minSteps,
						Maximum:     &maxSteps,
						Default:     defaultMaxProbeSteps,
					},
					"enableVerifyLoop": {
						Type:        "boolean",
						Title:       "启用覆盖率核验闭环",
						Description: "在 Verify 阶段执行覆盖率比对与可选只读一致性探针（如 check_parity）。",
						Default:     true,
					},
					"customProbeTools": {
						Type:        "string",
						Title:       "自定义只读探针工具",
						Description: "逗号分隔的只读 MCP 工具名白名单，自动拦截写/破坏性工具。",
						MaxLength:   512,
					},
				},
				Required:             []string{},
				AdditionalProperties: false,
			},
			ExternalToolchain: &builder.ExternalToolchainSpec{
				Name:     "Aboard Console MCP Reverse Server (rea / craft-anything / custom)",
				Kind:     "mcp",
				Optional: true,
				Notes:    "通过宿主控制台只读 MCP 连接器经 host_call mcp.call_tool 调用，插件零直连网络。",
			},
		},
		now: func() time.Time { return time.Now().UTC() },
	}
}

func (e *mcpReverseEngine) Describe() builder.EngineDescriptor {
	return e.desc
}

// ProbeEnv performs strictly read-only, zero-network readiness checks (C-05).
func (e *mcpReverseEngine) ProbeEnv(_ context.Context, req builder.ProbeEnvRequest) (builder.ProbeEnvResponse, error) {
	opts, err := decodeReverseOptions(req.Options)
	if err != nil {
		return builder.ProbeEnvResponse{
			Available: false,
			Checks: []builder.EnvCheckItem{
				{Name: "options_schema", Status: builder.EnvCheckError, Detail: "invalid engine options JSON"},
			},
		}, nil
	}
	issues, warnings := validateReverseOptionsSemantic(opts)
	if len(issues) > 0 {
		checks := make([]builder.EnvCheckItem, 0, len(issues))
		for _, is := range issues {
			checks = append(checks, builder.EnvCheckItem{
				Name:   is.Field,
				Status: builder.EnvCheckError,
				Detail: cleanSingleLine(is.Message, 256),
			})
		}
		return builder.ProbeEnvResponse{
			Available:        false,
			ToolchainVersion: "profile:" + cleanSingleLine(opts.Profile, 48) + "/1",
			Checks:           checks,
			Warnings:         warnings,
		}, nil
	}

	prof := builtinProfiles[opts.Profile]
	checks := []builder.EnvCheckItem{
		{
			Name:   "profile",
			Status: builder.EnvCheckOK,
			Detail: fmt.Sprintf("%s ready (%d clean-room probe tools)", prof.ID, len(prof.CleanTools)),
		},
		{
			Name:   "clean_room_guard",
			Status: builder.EnvCheckOK,
			Detail: fmt.Sprintf("cleanRoomOnly=%t allowDeepMode=%t", opts.cleanRoomOnly(), opts.allowDeepMode()),
		},
	}
	if opts.MCPConnectorID == "" {
		checks = append(checks, builder.EnvCheckItem{
			Name:   "mcp_connector",
			Status: builder.EnvCheckWarn,
			Detail: "no mcpConnectorId selected; source + LLM clean-room analysis remains available",
		})
	} else {
		checks = append(checks, builder.EnvCheckItem{
			Name:   "mcp_connector",
			Status: builder.EnvCheckOK,
			Detail: fmt.Sprintf("configured console MCP connector %s (brokered read-only via host_call)", opts.MCPConnectorID),
		})
	}
	if custom, _ := parseCustomProbeTools(opts.CustomProbeTools); len(custom) > 0 {
		checks = append(checks, builder.EnvCheckItem{
			Name:   "custom_probe_tools",
			Status: builder.EnvCheckOK,
			Detail: fmt.Sprintf("validated %d read-only custom probe tool(s)", len(custom)),
		})
	}
	return builder.ProbeEnvResponse{
		Available:        true,
		ToolchainVersion: "profile:" + prof.ID + "/1",
		Checks:           checks,
		Warnings:         warnings,
	}, nil
}

func (e *mcpReverseEngine) ValidateOptions(_ context.Context, req builder.ValidateOptionsRequest) (builder.ValidateOptionsResponse, error) {
	var issues []builder.ValidationIssue
	if !e.desc.SupportsMode(req.Mode) {
		issues = append(issues, builder.ValidationIssue{
			Field:   "mode",
			Code:    "unsupported_mode",
			Message: "mcp-reverse supports reverse, decompose, migrate, refactor, and replicate modes",
		})
	}
	for _, src := range req.Sources {
		if !slices.Contains(e.desc.AcceptedSources, src) {
			issues = append(issues, builder.ValidationIssue{
				Field:   "sources",
				Code:    "unsupported_source",
				Message: fmt.Sprintf("source kind %q is not accepted by mcp-reverse", src),
			})
			break
		}
	}
	if err := e.desc.OptionsSchema.ValidateOptions(req.Options); err != nil {
		issues = append(issues, builder.ValidationIssue{
			Field:   "options",
			Code:    "invalid_schema",
			Message: "options do not match closed optionsSchema",
		})
		return builder.ValidateOptionsResponse{Valid: false, Issues: issues}, nil
	}
	opts, err := decodeReverseOptions(req.Options)
	if err != nil {
		issues = append(issues, builder.ValidationIssue{
			Field:   "options",
			Code:    "invalid_options",
			Message: "failed to decode mcp-reverse options",
		})
		return builder.ValidateOptionsResponse{Valid: false, Issues: issues}, nil
	}
	semIssues, warnings := validateReverseOptionsSemantic(opts)
	issues = append(issues, semIssues...)
	if len(issues) > 0 {
		return builder.ValidateOptionsResponse{Valid: false, Issues: issues}, nil
	}
	return builder.ValidateOptionsResponse{Valid: true, Warnings: warnings}, nil
}

type probeObservation struct {
	Evidence builder.ReverseSpecEvidence
	Payload  string
}

func (e *mcpReverseEngine) Study(ctx context.Context, req builder.StudyRequest) (builder.StudyResponse, error) {
	opts, err := decodeReverseOptions(req.Options)
	if err != nil {
		return builder.StudyResponse{}, builder.NewBuilderError(builder.CodeInvalidInput, "invalid mcp-reverse options")
	}
	if issues, _ := validateReverseOptionsSemantic(opts); len(issues) > 0 {
		return builder.StudyResponse{}, builder.NewBuilderError(builder.CodeInvalidInput, issues[0].Message)
	}
	if opts.allowDeepMode() && !req.DeepModeAuthorized {
		return builder.StudyResponse{}, builder.NewBuilderError(builder.CodeDeepModeDenied, "deep mode requires explicit host authorization")
	}
	prof := builtinProfiles[opts.Profile]
	hc := builder.HostFromContext(ctx)

	emitProgress(ctx, hc, builder.StageStudy, "probing_sources", 15, "正在读取脱敏来源清单与关键文件片段", 1, 4)
	observations := make([]probeObservation, 0, 16)
	var warnings []string
	evSeq := 0
	nextEvID := func() string {
		evSeq++
		return fmt.Sprintf("ev-%d", evSeq)
	}

	// Step 1: Collect sanitized source files through Host host_call source.list/source.read.
	srcObs, srcWarn, err := collectSourceObservations(ctx, hc, req.Sources, nextEvID)
	if err != nil {
		return builder.StudyResponse{}, err
	}
	observations = append(observations, srcObs...)
	warnings = append(warnings, srcWarn...)

	// Step 2: Execute allowlisted read-only MCP probes through Host host_call mcp.call_tool.
	emitProgress(ctx, hc, builder.StageStudy, "probing_mcp", 45, fmt.Sprintf("正在按 Profile %s 执行只读 MCP 逆向探针", prof.ID), 2, 4)
	deepUsed := false
	mcpObs, mcpDeepUsed, mcpWarn, err := runMCPStudyProbes(ctx, hc, req, opts, prof, nextEvID)
	if err != nil {
		return builder.StudyResponse{}, err
	}
	observations = append(observations, mcpObs...)
	warnings = append(warnings, mcpWarn...)
	if mcpDeepUsed {
		deepUsed = true
	}

	if len(observations) == 0 {
		observations = append(observations, probeObservation{
			Evidence: builder.ReverseSpecEvidence{
				ID:        nextEvID(),
				Tier:      builder.TierSeen,
				SourceRef: "brief",
				Probe:     "brief",
				Summary:   cleanSingleLine(firstNonEmpty(req.Brief, "用户输入的目标说明"), 512),
			},
			Payload: cleanSingleLine(req.Brief, 1024),
		})
	}

	// Step 3: Synthesize evidence-tiered ReverseSpecIR/1 via Host llm.complete (or deterministic fallback).
	emitProgress(ctx, hc, builder.StageStudy, "synthesizing_ir", 75, "正在整合实测证据并生成分级 ReverseSpecIR/1", 3, 4)
	var ir builder.ReverseSpecIR
	var usedLLM bool
	if hc != nil && req.AvailableModelBroker != builder.ModelBrokerNone {
		llmIR, ok, llmErr := synthesizeIRWithLLM(ctx, hc, req, opts, prof, observations, deepUsed, e.now().UTC())
		if llmErr != nil {
			// Secret leaks or budget errors MUST fail closed immediately.
			if errors.Is(llmErr, builder.ErrSecretLeak) || errors.Is(llmErr, builder.ErrBudgetExceeded) {
				return builder.StudyResponse{}, llmErr
			}
			warnings = append(warnings, "模型归并阶段未返回合法 ReverseSpecIR/1，已退回实测证据确定性汇总。")
		} else if ok {
			ir = llmIR
			usedLLM = true
		}
	}
	if !usedLLM {
		ir = buildDeterministicIRFromObservations(req, opts, prof, observations, deepUsed, e.now().UTC())
	}

	// Enforce compliance invariants fail-closed.
	if opts.cleanRoomOnly() {
		ir.Compliance.CleanRoomVerified = true
		ir.Compliance.DeepModeUsed = false
	} else {
		ir.Compliance.DeepModeUsed = deepUsed
		if deepUsed {
			ir.Compliance.CleanRoomVerified = false
		}
	}
	if err := ir.Validate(); err != nil {
		return builder.StudyResponse{}, builder.NewBuilderError(builder.CodePluginError, fmt.Sprintf("assembled ReverseSpecIR failed validation: %v", err))
	}

	emitProgress(ctx, hc, builder.StageStudy, "completed", 100, fmt.Sprintf("已完成逆向研究（%d 条证据）", len(ir.Evidence)), 4, 4)
	return builder.StudyResponse{
		ReverseSpec: ir,
		Warnings:    trimWarnings(warnings),
	}, nil
}

func (e *mcpReverseEngine) Synthesize(ctx context.Context, req builder.SynthesizeRequest) (builder.SynthesizeResponse, error) {
	opts, err := decodeReverseOptions(req.Options)
	if err != nil {
		return builder.SynthesizeResponse{}, builder.NewBuilderError(builder.CodeInvalidInput, "invalid mcp-reverse options")
	}
	hc := builder.HostFromContext(ctx)
	emitProgress(ctx, hc, builder.StageSynthesize, "synthesizing", 35, "正在根据当前目录生成空间蓝图", 1, 2)

	var ir builder.ReverseSpecIR
	var emittedIR *builder.ReverseSpecIR
	var warnings []string
	if req.ReverseSpec != nil {
		ir = *req.ReverseSpec
	} else {
		studyResp, studyErr := e.Study(ctx, builder.StudyRequest{
			Scope:                req.Scope,
			OperationID:          req.OperationID,
			Mode:                 req.Mode,
			Brief:                req.Brief,
			Sources:              nonNilSources(req.Sources),
			Options:              req.Options,
			DeepModeAuthorized:   false,
			AvailableModelBroker: req.AvailableModelBroker,
			MCPBindings:          req.MCPBindings,
		})
		if studyErr != nil {
			return builder.SynthesizeResponse{}, studyErr
		}
		ir = studyResp.ReverseSpec
		emittedIR = &ir
		warnings = append(warnings, studyResp.Warnings...)
	}

	var blueprint json.RawMessage
	if hc != nil && req.AvailableModelBroker != builder.ModelBrokerNone {
		llmBP, ok, llmErr := synthesizeBlueprintWithLLM(ctx, hc, req, ir, opts)
		if llmErr != nil {
			if errors.Is(llmErr, builder.ErrSecretLeak) || errors.Is(llmErr, builder.ErrBudgetExceeded) {
				return builder.SynthesizeResponse{}, llmErr
			}
			warnings = append(warnings, "模型合成蓝图未通过结构校验，已使用基于 IR 的确定性候选蓝图。")
		} else if ok {
			blueprint = llmBP
		}
	}
	if len(blueprint) == 0 {
		bp, err := buildDeterministicCandidateBlueprint(ir, req.InventorySnapshot)
		if err != nil {
			return builder.SynthesizeResponse{}, err
		}
		blueprint = bp
	}

	emitProgress(ctx, hc, builder.StageSynthesize, "completed", 100, "已生成待审阅的空间蓝图", 2, 2)
	return builder.SynthesizeResponse{
		Blueprint:   blueprint,
		ReverseSpec: emittedIR,
		Warnings:    trimWarnings(warnings),
	}, nil
}

func (e *mcpReverseEngine) Verify(ctx context.Context, req builder.VerifyRequest) (builder.VerifyResponse, error) {
	opts, err := decodeReverseOptions(req.Options)
	if err != nil {
		return builder.VerifyResponse{}, builder.NewBuilderError(builder.CodeInvalidInput, "invalid mcp-reverse options")
	}
	hc := builder.HostFromContext(ctx)
	emitProgress(ctx, hc, builder.StageVerify, "diffing", 35, "正在核验候选蓝图对 ReverseSpecIR/1 的覆盖度", 1, 2)

	rep, err := computeCoverageReport(req.ReverseSpec, req.Blueprint)
	if err != nil {
		return builder.VerifyResponse{}, err
	}
	var warnings []string

	// Optional read-only parity probe (e.g., craft-anything check_parity).
	prof := builtinProfiles[opts.Profile]
	if opts.enableVerifyLoop() && hc != nil && len(prof.VerifyTools) > 0 {
		if binding, ok := selectMCPBinding(req.MCPBindings, opts.MCPConnectorID); ok {
			for _, vTool := range prof.VerifyTools {
				if !slices.Contains(binding.AllowedTools, vTool) {
					continue
				}
				if err := guardReadOnlyMCPTool(vTool); err != nil {
					return builder.VerifyResponse{}, err
				}
				argsRaw, _ := json.Marshal(map[string]any{
					"profile":   prof.ID,
					"targetUrl": opts.TargetURL,
					"title":     req.ReverseSpec.TargetSummary.Title,
					"surfaces":  len(req.ReverseSpec.Surfaces),
					"workflows": len(req.ReverseSpec.Workflows),
				})
				res, callErr := hc.MCPCallTool(ctx, builder.MCPCallToolParams{
					ConnectorID: binding.ConnectorID,
					ToolName:    vTool,
					Arguments:   argsRaw,
				})
				if callErr != nil {
					if errors.Is(callErr, builder.ErrSecretLeak) || errors.Is(callErr, builder.ErrBudgetExceeded) {
						return builder.VerifyResponse{}, callErr
					}
					warnings = append(warnings, fmt.Sprintf("可选一致性探针 %s 未返回结果，已保留确定性覆盖率报告。", vTool))
					continue
				}
				if !res.IsError {
					mergeParityProbeHints(&rep, res)
				}
			}
		}
	}

	if err := rep.ValidateAgainstIR(req.ReverseSpec); err != nil {
		return builder.VerifyResponse{}, builder.NewBuilderError(builder.CodePluginError, fmt.Sprintf("verification report invalid: %v", err))
	}
	emitProgress(ctx, hc, builder.StageVerify, "completed", 100, fmt.Sprintf("已完成覆盖率核验（得分 %d）", rep.CoverageScore), 2, 2)
	return builder.VerifyResponse{
		Report:   rep,
		Warnings: trimWarnings(warnings),
	}, nil
}

// ---------------------------------------------------------------------------
// Source & Read-Only MCP Probe Execution
// ---------------------------------------------------------------------------

func collectSourceObservations(ctx context.Context, hc *builder.HostClient, sources []builder.SourceManifestItem, nextEvID func() string) ([]probeObservation, []string, error) {
	if hc == nil || len(sources) == 0 {
		return nil, nil, nil
	}
	var out []probeObservation
	var warnings []string
	totalRead := 0
	filesRead := 0

	for _, src := range sources {
		if src.Kind == builder.SourceBrief || src.Kind == builder.SourceWebURL {
			continue
		}
		if filesRead >= maxSourceFilesRead || totalRead >= maxTotalSourceByte {
			break
		}
		listRes, err := hc.SourceList(ctx, builder.SourceListParams{SourceID: src.SourceID, Limit: 32})
		if err != nil {
			if isSoftBrokerError(err) {
				warnings = append(warnings, fmt.Sprintf("来源 %s 无法列出文件，已跳过源码读取。", cleanSingleLine(src.Label, 80)))
				continue
			}
			return nil, nil, err
		}
		for _, entry := range listRes.Entries {
			if entry.IsDir || filesRead >= maxSourceFilesRead || totalRead >= maxTotalSourceByte {
				continue
			}
			readRes, readErr := hc.SourceRead(ctx, builder.SourceReadParams{
				SourceID: src.SourceID,
				Path:     entry.Path,
				MaxBytes: min(maxSourceFileBytes, maxTotalSourceByte-totalRead),
			})
			if readErr != nil {
				if isSoftBrokerError(readErr) {
					continue
				}
				return nil, nil, readErr
			}
			totalRead += len(readRes.Content)
			filesRead++
			snippet := cleanSingleLine(readRes.Content, 360)
			out = append(out, probeObservation{
				Evidence: builder.ReverseSpecEvidence{
					ID:        nextEvID(),
					Tier:      builder.TierSeen,
					SourceRef: cleanSingleLine(src.Label+"/"+entry.Path, 400),
					Probe:     "source.read",
					Summary:   cleanSingleLine(fmt.Sprintf("读取脱敏来源文件 %s (%d 字节)", entry.Path, readRes.BytesRead), 300),
					Excerpt:   snippet,
				},
				Payload: snippet,
			})
		}
	}
	return out, warnings, nil
}

func runMCPStudyProbes(
	ctx context.Context,
	hc *builder.HostClient,
	req builder.StudyRequest,
	opts reverseOptions,
	prof engineProfile,
	nextEvID func() string,
) ([]probeObservation, bool, []string, error) {
	if hc == nil {
		return nil, false, nil, nil
	}
	binding, ok := selectMCPBinding(req.MCPBindings, opts.MCPConnectorID)
	if !ok {
		if opts.MCPConnectorID != "" {
			return nil, false, []string{fmt.Sprintf("未在本次请求绑定中找到连接器 %s，已回退至来源与模型分析。", cleanSingleLine(opts.MCPConnectorID, 80))}, nil
		}
		return nil, false, nil, nil
	}

	customTools, err := parseCustomProbeTools(opts.CustomProbeTools)
	if err != nil {
		return nil, false, nil, builder.NewBuilderError(builder.CodePermissionDenied, err.Error())
	}

	// Build ordered candidate tool list: profile clean tools + custom tools + authorized deep tools.
	type plannedTool struct {
		name   string
		isDeep bool
	}
	planned := make([]plannedTool, 0, len(prof.CleanTools)+len(customTools)+len(prof.DeepTools))
	seen := map[string]bool{}
	addTool := func(name string, isDeep bool) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		planned = append(planned, plannedTool{name: name, isDeep: isDeep})
	}
	for _, t := range prof.CleanTools {
		addTool(t, false)
	}
	for _, t := range customTools {
		addTool(t, false)
	}
	if opts.allowDeepMode() && req.DeepModeAuthorized && !opts.cleanRoomOnly() {
		for _, t := range prof.DeepTools {
			addTool(t, true)
		}
	}

	var out []probeObservation
	var warnings []string
	deepUsed := false
	stepsUsed := 0
	maxSteps := opts.maxProbeSteps()

	for _, pt := range planned {
		if stepsUsed >= maxSteps {
			break
		}
		if !slices.Contains(binding.AllowedTools, pt.name) {
			continue
		}
		// Mandatory fail-closed read-only check right before every host_call mcp.call_tool!
		if err := guardReadOnlyMCPTool(pt.name); err != nil {
			return nil, false, nil, err
		}
		argsObj := map[string]any{
			"profile":       prof.ID,
			"mode":          string(req.Mode),
			"cleanRoomOnly": opts.cleanRoomOnly(),
		}
		if opts.TargetURL != "" {
			argsObj["targetUrl"] = opts.TargetURL
		}
		if len(req.Sources) > 0 {
			argsObj["sourceLabel"] = req.Sources[0].Label
		}
		argsRaw, _ := json.Marshal(argsObj)
		res, callErr := hc.MCPCallTool(ctx, builder.MCPCallToolParams{
			ConnectorID: binding.ConnectorID,
			ToolName:    pt.name,
			Arguments:   argsRaw,
		})
		if callErr != nil {
			if errors.Is(callErr, builder.ErrSecretLeak) || errors.Is(callErr, builder.ErrBudgetExceeded) {
				return nil, false, nil, callErr
			}
			var be *builder.BuilderError
			if errors.As(callErr, &be) && be.Code == builder.CodePermissionDenied {
				return nil, false, nil, callErr
			}
			warnings = append(warnings, fmt.Sprintf("MCP 探针 %s 执行失败，已继续其余探针。", pt.name))
			continue
		}
		stepsUsed++
		if pt.isDeep {
			deepUsed = true
		}
		payloadText := cleanSingleLine(string(res.Content), 600)
		summary := cleanSingleLine(firstNonEmpty(res.Summary, fmt.Sprintf("MCP 只读探针 %s 返回结构化观测", pt.name)), 360)
		out = append(out, probeObservation{
			Evidence: builder.ReverseSpecEvidence{
				ID:        nextEvID(),
				Tier:      builder.TierSeen,
				SourceRef: cleanSingleLine(fmt.Sprintf("mcp://%s/%s", binding.ConnectorID, pt.name), 400),
				Probe:     cleanSingleLine("mcp."+pt.name, 128),
				Summary:   summary,
				Excerpt:   payloadText,
			},
			Payload: payloadText,
		})
	}
	return out, deepUsed, warnings, nil
}

func selectMCPBinding(bindings []builder.MCPToolBinding, wantID string) (builder.MCPToolBinding, bool) {
	if len(bindings) == 0 {
		return builder.MCPToolBinding{}, false
	}
	if wantID != "" {
		for _, b := range bindings {
			if b.ConnectorID == wantID {
				return b, true
			}
		}
		return builder.MCPToolBinding{}, false
	}
	return bindings[0], true
}

// ---------------------------------------------------------------------------
// LLM Synthesis & Strict Sanitization
// ---------------------------------------------------------------------------

func synthesizeIRWithLLM(
	ctx context.Context,
	hc *builder.HostClient,
	req builder.StudyRequest,
	opts reverseOptions,
	prof engineProfile,
	obs []probeObservation,
	deepUsed bool,
	now time.Time,
) (builder.ReverseSpecIR, bool, error) {
	var obsSummary strings.Builder
	for _, o := range obs {
		fmt.Fprintf(&obsSummary, "- [%s | tier=%s | probe=%s | ref=%s] %s | %s\n",
			o.Evidence.ID, o.Evidence.Tier, o.Evidence.Probe, o.Evidence.SourceRef, o.Evidence.Summary, o.Payload)
	}
	systemPrompt := fmt.Sprintf(`You are Aboard's MCP Reverse-Engineering Study Synthesizer (profile=%s).
Return ONLY a single valid JSON object matching ReverseSpecIR/1.
Rules:
1. Preserve EVERY observed evidence ID listed below in "evidence[]" with tier "seen". You may add "inferred" or "unknown" evidence items with new IDs.
2. EVERY item in entities, surfaces, workflows, and capabilities MUST include >= 1 valid evidenceId referencing evidence[].
3. Clean-Room enforcement: cleanRoomOnly=%t, deepModeUsed=%t. Never copy proprietary source code or emit raw credentials/API keys/angle brackets (<>).
4. Mark platform concerns (auth/users/audit/notifications) in capabilities with replaceWithAboardCore=true.`, prof.ID, opts.cleanRoomOnly(), deepUsed)

	userPrompt := fmt.Sprintf("Mode: %s\nBrief: %s\nTargetURL: %s\nObserved Read-Only Probe Evidence:\n%s",
		req.Mode, cleanSingleLine(req.Brief, 1024), cleanSingleLine(opts.TargetURL, 256), obsSummary.String())

	res, err := hc.LLMComplete(ctx, builder.LLMCompleteParams{
		SystemPrompt:    systemPrompt,
		Messages:        []builder.LLMMessage{{Role: "user", Content: userPrompt}},
		MaxOutputTokens: 3072,
		JSONMode:        true,
	})
	if err != nil {
		return builder.ReverseSpecIR{}, false, err
	}
	if err := builder.CheckNoSecretLeak(res.Content, nil); err != nil {
		return builder.ReverseSpecIR{}, false, err
	}
	cleaned := extractJSONObject(res.Content)
	if cleaned == "" {
		return builder.ReverseSpecIR{}, false, nil
	}
	var ir builder.ReverseSpecIR
	if err := builder.DecodeStrictWithLimit([]byte(cleaned), &ir, maxMCPReverseFrameBytes); err != nil {
		return builder.ReverseSpecIR{}, false, nil
	}
	ir.SchemaVersion = builder.ReverseSpecSchemaVersion
	ir.EngineID = mcpReverseEngineID
	ir.Mode = req.Mode
	if ir.GeneratedAt == "" {
		ir.GeneratedAt = now.UTC().Format(time.RFC3339)
	}
	ir = normalizeAndEnsureEvidence(ir, obs, opts, deepUsed)
	if err := ir.Validate(); err != nil {
		return builder.ReverseSpecIR{}, false, nil
	}
	return ir, true, nil
}

func normalizeAndEnsureEvidence(ir builder.ReverseSpecIR, obs []probeObservation, opts reverseOptions, deepUsed bool) builder.ReverseSpecIR {
	if ir.TargetSummary.DetectedStack == nil {
		ir.TargetSummary.DetectedStack = []string{}
	}
	if ir.Entities == nil {
		ir.Entities = []builder.ReverseSpecEntity{}
	}
	if ir.Surfaces == nil {
		ir.Surfaces = []builder.ReverseSpecSurface{}
	}
	if ir.Workflows == nil {
		ir.Workflows = []builder.ReverseSpecWorkflow{}
	}
	if ir.Capabilities == nil {
		ir.Capabilities = []builder.ReverseSpecCapability{}
	}
	if ir.Evidence == nil {
		ir.Evidence = []builder.ReverseSpecEvidence{}
	}
	if ir.Compliance.Licenses == nil {
		ir.Compliance.Licenses = []string{}
	}
	if ir.Compliance.Notices == nil {
		ir.Compliance.Notices = []string{}
	}
	if ir.Compliance.Risks == nil {
		ir.Compliance.Risks = []string{}
	}
	if ir.UnresolvedQuestions == nil {
		ir.UnresolvedQuestions = []builder.UnresolvedQuestion{}
	}

	evPresent := make(map[string]bool, len(ir.Evidence)+len(obs))
	for i := range ir.Evidence {
		ir.Evidence[i].SourceRef = cleanSingleLine(ir.Evidence[i].SourceRef, 512)
		ir.Evidence[i].Probe = cleanSingleLine(ir.Evidence[i].Probe, 128)
		ir.Evidence[i].Summary = cleanSingleLine(ir.Evidence[i].Summary, 512)
		ir.Evidence[i].Excerpt = cleanSingleLine(ir.Evidence[i].Excerpt, 512)
		evPresent[ir.Evidence[i].ID] = true
	}
	for _, o := range obs {
		if !evPresent[o.Evidence.ID] && len(ir.Evidence) < builder.MaxIREvidenceItems {
			ir.Evidence = append(ir.Evidence, o.Evidence)
			evPresent[o.Evidence.ID] = true
		}
	}
	fallbackEvID := ""
	if len(ir.Evidence) > 0 {
		fallbackEvID = ir.Evidence[0].ID
	}
	fixRefs := func(refs []string) []string {
		valid := make([]string, 0, len(refs))
		for _, id := range refs {
			if evPresent[id] && !slices.Contains(valid, id) {
				valid = append(valid, id)
			}
		}
		if len(valid) == 0 && fallbackEvID != "" {
			valid = []string{fallbackEvID}
		}
		return valid
	}

	ir.TargetSummary.Title = cleanSingleLine(firstNonEmpty(ir.TargetSummary.Title, "MCP 逆向复刻空间"), 160)
	ir.TargetSummary.Domain = cleanSingleLine(ir.TargetSummary.Domain, 160)
	ir.TargetSummary.ArchitectureStyle = cleanSingleLine(ir.TargetSummary.ArchitectureStyle, 200)
	for i := range ir.Entities {
		ir.Entities[i].Name = cleanSingleLine(ir.Entities[i].Name, 140)
		ir.Entities[i].Description = cleanSingleLine(ir.Entities[i].Description, 512)
		if ir.Entities[i].Fields == nil {
			ir.Entities[i].Fields = []string{}
		}
		if ir.Entities[i].States == nil {
			ir.Entities[i].States = []string{}
		}
		ir.Entities[i].EvidenceIDs = fixRefs(ir.Entities[i].EvidenceIDs)
	}
	for i := range ir.Surfaces {
		ir.Surfaces[i].Title = cleanSingleLine(ir.Surfaces[i].Title, 140)
		ir.Surfaces[i].Kind = cleanSingleLine(firstNonEmpty(ir.Surfaces[i].Kind, "workspace-page"), 48)
		ir.Surfaces[i].Summary = cleanSingleLine(ir.Surfaces[i].Summary, 512)
		if ir.Surfaces[i].Actions == nil {
			ir.Surfaces[i].Actions = []string{}
		}
		ir.Surfaces[i].EvidenceIDs = fixRefs(ir.Surfaces[i].EvidenceIDs)
	}
	for i := range ir.Workflows {
		ir.Workflows[i].Name = cleanSingleLine(ir.Workflows[i].Name, 140)
		ir.Workflows[i].Trigger = cleanSingleLine(ir.Workflows[i].Trigger, 180)
		if ir.Workflows[i].Steps == nil {
			ir.Workflows[i].Steps = []string{}
		}
		if ir.Workflows[i].ApprovalPoints == nil {
			ir.Workflows[i].ApprovalPoints = []string{}
		}
		ir.Workflows[i].EvidenceIDs = fixRefs(ir.Workflows[i].EvidenceIDs)
	}
	for i := range ir.Capabilities {
		ir.Capabilities[i].Name = cleanSingleLine(ir.Capabilities[i].Name, 140)
		ir.Capabilities[i].Kind = cleanSingleLine(firstNonEmpty(ir.Capabilities[i].Kind, "domain"), 48)
		ir.Capabilities[i].Reason = cleanSingleLine(ir.Capabilities[i].Reason, 512)
		ir.Capabilities[i].EvidenceIDs = fixRefs(ir.Capabilities[i].EvidenceIDs)
	}
	ir.Compliance.CleanRoomVerified = opts.cleanRoomOnly() && !deepUsed
	ir.Compliance.DeepModeUsed = deepUsed
	return ir
}

func buildDeterministicIRFromObservations(
	req builder.StudyRequest,
	opts reverseOptions,
	prof engineProfile,
	obs []probeObservation,
	deepUsed bool,
	now time.Time,
) builder.ReverseSpecIR {
	evidence := make([]builder.ReverseSpecEvidence, 0, len(obs)+2)
	seenIDs := make([]string, 0, len(obs))
	for _, o := range obs {
		evidence = append(evidence, o.Evidence)
		seenIDs = append(seenIDs, o.Evidence.ID)
	}
	inferredID := fmt.Sprintf("ev-%d", len(evidence)+1)
	evidence = append(evidence, builder.ReverseSpecEvidence{
		ID:        inferredID,
		Tier:      builder.TierInferred,
		SourceRef: "profile:" + prof.ID,
		Probe:     "profile.cleanroom",
		Summary:   "推断需在关键业务变更节点保留人工审阅与 Aboard 底座权限替换。",
	})
	unknownID := fmt.Sprintf("ev-%d", len(evidence)+1)
	evidence = append(evidence, builder.ReverseSpecEvidence{
		ID:        unknownID,
		Tier:      builder.TierUnknown,
		SourceRef: "external/private-integration",
		Probe:     "profile.cleanroom",
		Summary:   "私有上游鉴权与外部服务凭据不在洁净室分析范围内，须在空间创建后按需配置连接器。",
	})

	primaryRef := seenIDs[:min(len(seenIDs), 3)]
	title := cleanSingleLine(firstNonEmpty(req.Brief, prof.DisplayName+" 复刻空间"), 120)
	if len(req.Sources) > 0 && req.Sources[0].Label != "" && req.Brief == "" {
		title = cleanSingleLine(req.Sources[0].Label+" 逆向拆解空间", 120)
	}

	return builder.ReverseSpecIR{
		SchemaVersion: builder.ReverseSpecSchemaVersion,
		EngineID:      mcpReverseEngineID,
		Mode:          req.Mode,
		GeneratedAt:   now.UTC().Format(time.RFC3339),
		TargetSummary: builder.TargetSummary{
			Title:             title,
			Domain:            "MCP 逆向与洁净室行为复刻",
			ArchitectureStyle: prof.DisplayName,
			DetectedStack:     []string{"MCP Read-Only Probe", prof.ID},
		},
		Entities: []builder.ReverseSpecEntity{
			{
				ID:          "ent-target-record",
				Name:        "核心业务记录",
				Description: "基于只读探针实测结果提取的洁净室业务台账对象",
				Fields:      []string{"title", "status", "owner"},
				States:      []string{"draft", "active", "archived"},
				EvidenceIDs: primaryRef,
			},
		},
		Surfaces: []builder.ReverseSpecSurface{
			{
				ID:          "surf-primary-workbench",
				Title:       "核心操作与复核工作台",
				Kind:        "workspace-page",
				Summary:     "承接洁净室复刻后的主要交互视图与状态看板",
				Actions:     []string{"查看列表", "新建记录", "人工复核"},
				EvidenceIDs: primaryRef,
			},
		},
		Workflows: []builder.ReverseSpecWorkflow{
			{
				ID:             "wf-cleanroom-loop",
				Name:           "洁净室业务闭环流程",
				Trigger:        "manual_or_event",
				Steps:          []string{"收集输入", "只读分析与草案生成", "人工审批确认"},
				ApprovalPoints: []string{"发布前人工复核"},
				EvidenceIDs:    append(slices.Clone(primaryRef), inferredID),
			},
		},
		Capabilities: []builder.ReverseSpecCapability{
			{
				ID:                    "cap-aboard-auth",
				Name:                  "账号认证与空间权限",
				Kind:                  "platform",
				ReplaceWithAboardCore: true,
				Reason:                "由 Aboard 底座主体与空间权限体系原生替代",
				EvidenceIDs:           []string{inferredID},
			},
			{
				ID:                    "cap-external-connector",
				Name:                  "外部上游连接器配置",
				Kind:                  "integration",
				ReplaceWithAboardCore: false,
				Reason:                "未公开的私有上游鉴权需在创建后由管理员配置控制台连接器",
				EvidenceIDs:           []string{unknownID},
			},
		},
		Evidence: evidence,
		Compliance: builder.ReverseSpecCompliance{
			CleanRoomVerified: opts.cleanRoomOnly() && !deepUsed,
			DeepModeUsed:      deepUsed,
			Licenses:          []string{},
			Notices:           []string{fmt.Sprintf("已按 Profile %s 执行只读洁净室行为拆解（%d 条实测证据）。", prof.ID, len(seenIDs))},
			Risks:             []string{"禁止搬运原目标专有源码、版权素材或绕过第三方平台鉴权风控的逻辑。"},
		},
		UnresolvedQuestions: []builder.UnresolvedQuestion{
			{
				ID:            "q-scope",
				Question:      "首期是否先跑通核心应用与主闭环流程，其余外部集成留作后续连接器接入？",
				Impact:        "影响首期模块范围与人工审批节点配置",
				DefaultChoice: "先跑通核心业务闭环",
			},
		},
	}
}

type rawCandidateBlueprint struct {
	SchemaVersion       string          `json:"schemaVersion,omitempty"`
	SuggestedName       string          `json:"suggestedName"`
	GoalSummary         string          `json:"goalSummary"`
	RecommendedTemplate json.RawMessage `json:"recommendedTemplate,omitempty"`
	EnabledModules      []string        `json:"enabledModules"`
	Pages               json.RawMessage `json:"pages"`
	Modules             json.RawMessage `json:"modules"`
	MigrationDecisions  json.RawMessage `json:"migrationDecisions,omitempty"`
	LicenseNotices      json.RawMessage `json:"licenseNotices,omitempty"`
}

func synthesizeBlueprintWithLLM(
	ctx context.Context,
	hc *builder.HostClient,
	req builder.SynthesizeRequest,
	ir builder.ReverseSpecIR,
	opts reverseOptions,
) (json.RawMessage, bool, error) {
	irRaw, _ := json.Marshal(ir)
	systemPrompt := `You are Aboard's Workspace Blueprint Synthesizer.
Return ONLY a single valid JSON object matching Host's rawModelBlueprint schema (keys: schemaVersion="blueprint/1", suggestedName, goalSummary, enabledModules, pages, modules, migrationDecisions, licenseNotices).
Never invent plugin/resource/connector IDs not present in InventorySnapshot. Map replaceWithAboardCore capabilities to strategy="replace-builtin". Never emit secrets or angle brackets (<>).`

	var user strings.Builder
	fmt.Fprintf(&user, "Profile: %s\nMode: %s\nApproved ReverseSpecIR/1:\n%s\n\nHost InventorySnapshot:\n%s\n",
		opts.Profile, req.Mode, string(irRaw), string(req.InventorySnapshot))
	if req.VerificationReport != nil {
		vrRaw, _ := json.Marshal(req.VerificationReport)
		fmt.Fprintf(&user, "\nPrevious VerificationDiffReport:\n%s\n", string(vrRaw))
	}
	if req.RefinementNote != "" {
		fmt.Fprintf(&user, "\nRefinement Note: %s\n", cleanSingleLine(req.RefinementNote, 512))
	}

	res, err := hc.LLMComplete(ctx, builder.LLMCompleteParams{
		SystemPrompt:    systemPrompt,
		Messages:        []builder.LLMMessage{{Role: "user", Content: user.String()}},
		MaxOutputTokens: 3072,
		JSONMode:        true,
	})
	if err != nil {
		return nil, false, err
	}
	if err := builder.CheckNoSecretLeak(res.Content, nil); err != nil {
		return nil, false, err
	}
	cleaned := extractJSONObject(res.Content)
	if cleaned == "" || strings.ContainsAny(cleaned, "<>") {
		return nil, false, nil
	}
	var check rawCandidateBlueprint
	dec := json.NewDecoder(bytes.NewReader([]byte(cleaned)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&check); err != nil {
		return nil, false, nil
	}
	if check.SuggestedName == "" || len(check.EnabledModules) == 0 {
		return nil, false, nil
	}
	return json.RawMessage(cleaned), true, nil
}

func buildDeterministicCandidateBlueprint(ir builder.ReverseSpecIR, _ json.RawMessage) (json.RawMessage, error) {
	pages := make([]map[string]any, 0, len(ir.Surfaces))
	for i, s := range ir.Surfaces {
		pages = append(pages, map[string]any{
			"id":           fmt.Sprintf("page-%d", i+1),
			"title":        cleanSingleLine(s.Title, 44),
			"section":      "business",
			"group":        "核心业务",
			"summary":      cleanSingleLine(s.Summary, 240),
			"objects":      s.Actions[:min(len(s.Actions), 6)],
			"capabilityId": "business-app",
			"enabled":      true,
		})
	}
	modules := make([]map[string]any, 0, len(ir.Workflows)+len(ir.Capabilities)+1)
	for i, w := range ir.Workflows {
		modules = append(modules, map[string]any{
			"id":                  fmt.Sprintf("wf-%d", i+1),
			"name":                cleanSingleLine(w.Name, 60),
			"resourceKind":        "workflow",
			"capabilityId":        "workflow",
			"strategy":            "custom-build",
			"recommendedStrategy": "custom-build",
			"rationale":           "由洁净室 ReverseSpecIR/1 生成的首期工作流草稿",
			"deliveryTier":        "immediate",
			"sourceModule":        cleanSingleLine(w.Name, 120),
			"workflowDraft": map[string]any{
				"schemaVersion": "workflow/2",
				"title":         cleanSingleLine(w.Name, 100),
				"description":   "由 MCP 逆向洁净室引擎生成的未发布工作流草稿",
				"nodes": []map[string]any{
					{"id": "start", "label": "开始", "kind": "start"},
					{
						"id": "step_1", "label": "执行业务处理", "kind": "call",
						"call": map[string]any{"capability": "agent.run", "inputs": map[string]any{"query": "{{input.request}}"}, "timeoutMs": 30000},
					},
					{"id": "end", "label": "完成", "kind": "end", "end": map[string]any{"outputs": map[string]any{"status": "completed"}}},
				},
				"edges": []map[string]any{
					{"from": "start", "to": "step_1"},
					{"from": "step_1", "to": "end"},
				},
			},
		})
	}
	for i, c := range ir.Capabilities {
		strat := "custom-build"
		tier := "follow-up-custom"
		if c.ReplaceWithAboardCore {
			strat = "replace-builtin"
			tier = "immediate"
		}
		modules = append(modules, map[string]any{
			"id":                  fmt.Sprintf("cap-%d", i+1),
			"name":                cleanSingleLine(c.Name, 60),
			"resourceKind":        "plugin",
			"capabilityId":        "business-app",
			"strategy":            strat,
			"recommendedStrategy": strat,
			"rationale":           cleanSingleLine(c.Reason, 480),
			"deliveryTier":        tier,
			"sourceModule":        cleanSingleLine(c.Name, 120),
		})
	}
	doc := map[string]any{
		"schemaVersion":  "blueprint/1",
		"suggestedName":  cleanSingleLine(ir.TargetSummary.Title, 60),
		"goalSummary":    cleanSingleLine("基于只读 MCP 探针和洁净室规范生成的候选空间蓝图。", 256),
		"enabledModules": []string{"workflow", "business-app", "connectors"},
		"pages":          pages,
		"modules":        modules,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// ---------------------------------------------------------------------------
// Coverage Diff & Parity Verification
// ---------------------------------------------------------------------------

func computeCoverageReport(ir builder.ReverseSpecIR, rawBP json.RawMessage) (builder.VerificationDiffReport, error) {
	haystack := strings.ToLower(string(rawBP))
	items := make([]builder.VerificationDiffItem, 0, len(ir.Entities)+len(ir.Surfaces)+len(ir.Workflows)+len(ir.Capabilities))
	refinements := make([]string, 0, 16)
	addHint := func(msg string) {
		c := cleanSingleLine(msg, 256)
		if c != "" && len(refinements) < builder.MaxIRRefinements && !slices.Contains(refinements, c) {
			refinements = append(refinements, c)
		}
	}
	check := func(id, label, kind string, evIDs []string, hint string) {
		st := builder.VerifyMissing
		note := "候选蓝图尚未覆盖该项。"
		if strings.Contains(haystack, strings.ToLower(label)) || (len(id) >= 4 && strings.Contains(haystack, strings.ToLower(id))) {
			st = builder.VerifyCovered
			note = "已在候选蓝图页面、模块或草稿中覆盖。"
		} else {
			addHint(hint)
		}
		items = append(items, builder.VerificationDiffItem{
			TargetID: id, TargetKind: kind, Status: st, Note: note, EvidenceIDs: slices.Clone(evIDs),
		})
	}
	for _, e := range ir.Entities {
		check(e.ID, e.Name, builder.TargetKindEntity, e.EvidenceIDs, fmt.Sprintf("为实体「%s」补充台账表或页面对象。", e.Name))
	}
	for _, s := range ir.Surfaces {
		check(s.ID, s.Title, builder.TargetKindSurface, s.EvidenceIDs, fmt.Sprintf("为界面「%s」补充对应页面。", s.Title))
	}
	for _, w := range ir.Workflows {
		check(w.ID, w.Name, builder.TargetKindWorkflow, w.EvidenceIDs, fmt.Sprintf("为流程「%s」补充 workflow/2 草稿。", w.Name))
	}
	for _, c := range ir.Capabilities {
		check(c.ID, c.Name, builder.TargetKindCapability, c.EvidenceIDs, fmt.Sprintf("为能力「%s」补充底座替代或连接器模块。", c.Name))
	}

	covered, missing := 0, 0
	for _, it := range items {
		if it.Status == builder.VerifyCovered {
			covered++
		} else if it.Status == builder.VerifyMissing {
			missing++
		}
	}
	score := 100
	if len(items) > 0 {
		score = (covered*100 + len(items)/2) / len(items)
	}
	return builder.VerificationDiffReport{
		SchemaVersion:        builder.VerifyReportSchemaVersion,
		CoverageScore:        score,
		MatchedCount:         covered,
		MissingCount:         missing,
		Items:                items,
		SuggestedRefinements: refinements,
	}, nil
}

func mergeParityProbeHints(rep *builder.VerificationDiffReport, res builder.MCPCallToolResult) {
	var parsed struct {
		MissingFeatures []string `json:"missingFeatures"`
		Suggestions     []string `json:"suggestions"`
		ParityScore     *int     `json:"parityScore"`
	}
	if err := json.Unmarshal(res.Content, &parsed); err != nil {
		return
	}
	for _, m := range parsed.MissingFeatures {
		hint := cleanSingleLine("一致性探针提示缺项: "+m, 256)
		if hint != "" && len(rep.SuggestedRefinements) < builder.MaxIRRefinements && !slices.Contains(rep.SuggestedRefinements, hint) {
			rep.SuggestedRefinements = append(rep.SuggestedRefinements, hint)
		}
	}
	for _, s := range parsed.Suggestions {
		hint := cleanSingleLine(s, 256)
		if hint != "" && len(rep.SuggestedRefinements) < builder.MaxIRRefinements && !slices.Contains(rep.SuggestedRefinements, hint) {
			rep.SuggestedRefinements = append(rep.SuggestedRefinements, hint)
		}
	}
	if parsed.ParityScore != nil && *parsed.ParityScore >= 0 && *parsed.ParityScore <= 100 {
		rep.CoverageScore = (rep.CoverageScore + *parsed.ParityScore) / 2
	}
}

func extractJSONObject(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "```") {
		if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
			body := trimmed[nl+1:]
			if end := strings.LastIndex(body, "```"); end >= 0 {
				trimmed = strings.TrimSpace(body[:end])
			}
		}
	}
	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start < 0 || end <= start {
		return ""
	}
	return strings.TrimSpace(trimmed[start : end+1])
}

func isSoftBrokerError(err error) bool {
	var be *builder.BuilderError
	if errors.As(err, &be) && be != nil {
		return be.Code == builder.CodeBrokerUnavailable || be.Code == builder.CodeNotFound
	}
	return false
}

func emitProgress(ctx context.Context, hc *builder.HostClient, stage builder.Stage, phase string, pct int, msg string, step, total int) {
	if hc == nil {
		return
	}
	_ = hc.ReportProgress(ctx, builder.ProgressEvent{
		Stage:   stage,
		Phase:   phase,
		Percent: pct,
		Message: cleanSingleLine(msg, 256),
		Step:    step,
		Total:   total,
	})
}

func trimWarnings(in []string) []string {
	out := make([]string, 0, min(len(in), builder.MaxWarnings))
	for _, w := range in {
		if len(out) >= builder.MaxWarnings {
			break
		}
		if c := cleanSingleLine(w, 400); c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func nonNilSources(s []builder.SourceManifestItem) []builder.SourceManifestItem {
	if s == nil {
		return []builder.SourceManifestItem{}
	}
	return s
}
