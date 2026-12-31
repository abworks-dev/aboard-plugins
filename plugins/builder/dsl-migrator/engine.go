package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/builder"
)

const (
	migratorEngineID  = "aboard.builder.dsl-migrator"
	migratorVersion   = "1.1.0"
	maxFilesPerSource = 24
	maxBytesPerFile   = 256 * 1024
	maxTotalReadBytes = 2 * 1024 * 1024
)

type migratorOptions struct {
	SourceFormat      string `json:"sourceFormat,omitempty"`
	StrictUnsupported bool   `json:"strictUnsupported,omitempty"`
	IncludeDraftPages *bool  `json:"includeDraftPages,omitempty"`
	TargetScope       string `json:"targetScope,omitempty"`
}

func defaultMigratorOptions() migratorOptions {
	inc := true
	return migratorOptions{
		SourceFormat:      "auto",
		StrictUnsupported: false,
		IncludeDraftPages: &inc,
		TargetScope:       "mvp-loop",
	}
}

func decodeMigratorOptions(raw json.RawMessage) (migratorOptions, error) {
	opts := defaultMigratorOptions()
	if len(raw) == 0 {
		return opts, nil
	}
	var parsed migratorOptions
	if err := builder.DecodeStrict(raw, &parsed); err != nil {
		return opts, err
	}
	if parsed.SourceFormat != "" {
		opts.SourceFormat = parsed.SourceFormat
	}
	opts.StrictUnsupported = parsed.StrictUnsupported
	if parsed.IncludeDraftPages != nil {
		opts.IncludeDraftPages = parsed.IncludeDraftPages
	}
	if parsed.TargetScope != "" {
		opts.TargetScope = parsed.TargetScope
	}
	return opts, nil
}

func (o migratorOptions) includeDraftPages() bool {
	return o.IncludeDraftPages == nil || *o.IncludeDraftPages
}

type migratorEngine struct {
	desc builder.EngineDescriptor
	now  func() time.Time
}

func newMigratorEngine() *migratorEngine {
	return &migratorEngine{
		desc: builder.EngineDescriptor{
			EngineID:    migratorEngineID,
			DisplayName: "确定性 DSL 与 Schema 迁移引擎",
			Summary:     "无需模型的规则式空间构建器，离线解析 Dify（YAML/JSON）、n8n（JSON）、OpenAPI 与 SQL DDL 并输出实测证据规格与候选蓝图。",
			Version:     migratorVersion,
			Scope:       builder.ScopeConsole,
			Modes:       []builder.Mode{builder.ModeMigrate, builder.ModeDecompose},
			AcceptedSources: []builder.SourceKind{
				builder.SourceBrief,
				builder.SourceDSLFile,
				builder.SourceLocalDir,
				builder.SourceLocalArchive,
				builder.SourceGitRepo,
			},
			Stages:      []builder.Stage{builder.StageStudy, builder.StageSynthesize, builder.StageVerify},
			ModelBroker: builder.ModelBrokerNone,
			Capabilities: []string{
				builder.CapCleanRoom,
				builder.CapZeroToken,
				builder.CapDeterministic,
				builder.CapStreamingProgress,
				builder.CapVerifyDiff,
			},
			OptionsSchema: builder.OptionsSchema{
				Type: "object",
				Properties: map[string]builder.OptionProperty{
					"sourceFormat": {
						Type:        "enum",
						Title:       "源格式",
						Description: "指定解析格式，或保持 auto 自动识别 Dify / n8n / OpenAPI / SQL DDL。",
						Enum:        []string{"auto", "dify", "n8n", "openapi", "sql"},
						Default:     "auto",
					},
					"strictUnsupported": {
						Type:        "boolean",
						Title:       "严格阻断不支持节点",
						Description: "开启后遇到任意代码或命令执行节点时直接拒绝迁移，而不是记录告警。",
						Default:     false,
					},
					"includeDraftPages": {
						Type:        "boolean",
						Title:       "生成声明式页面草稿",
						Description: "将解析出的实体表或 OpenAPI Schema 同步编译为声明式应用草稿。",
						Default:     true,
					},
					"targetScope": {
						Type:        "enum",
						Title:       "目标范围",
						Description: "选择优先跑通核心闭环（mvp-loop）或映射全部模块（full-modules）。",
						Enum:        []string{"mvp-loop", "full-modules"},
						Default:     "mvp-loop",
					},
				},
				Required:             []string{},
				AdditionalProperties: false,
			},
		},
		now: func() time.Time { return time.Now().UTC() },
	}
}

func (e *migratorEngine) Describe() builder.EngineDescriptor {
	return e.desc
}

func (e *migratorEngine) ValidateOptions(_ context.Context, req builder.ValidateOptionsRequest) (builder.ValidateOptionsResponse, error) {
	var issues []builder.ValidationIssue
	if !e.desc.SupportsMode(req.Mode) {
		issues = append(issues, builder.ValidationIssue{
			Field:   "mode",
			Code:    "unsupported_mode",
			Message: "dsl-migrator only supports migrate and decompose modes",
		})
	}
	for _, src := range req.Sources {
		if !slices.Contains(e.desc.AcceptedSources, src) {
			issues = append(issues, builder.ValidationIssue{
				Field:   "sources",
				Code:    "unsupported_source",
				Message: fmt.Sprintf("source kind %q is not accepted by dsl-migrator", src),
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
	} else if _, err := decodeMigratorOptions(req.Options); err != nil {
		issues = append(issues, builder.ValidationIssue{
			Field:   "options",
			Code:    "invalid_options",
			Message: "failed to decode migrator options",
		})
	}
	if len(issues) > 0 {
		return builder.ValidateOptionsResponse{Valid: false, Issues: issues}, nil
	}
	var warnings []string
	if len(req.Sources) == 1 && req.Sources[0] == builder.SourceBrief {
		warnings = append(warnings, "仅提供了文本说明，未附带 DSL/OpenAPI/SQL 文件；如需完整结构迁移建议附加源文件。")
	}
	return builder.ValidateOptionsResponse{Valid: true, Warnings: warnings}, nil
}

func (e *migratorEngine) Study(ctx context.Context, req builder.StudyRequest) (builder.StudyResponse, error) {
	opts, err := decodeMigratorOptions(req.Options)
	if err != nil {
		return builder.StudyResponse{}, builder.NewBuilderError(builder.CodeInvalidInput, "invalid migrator options")
	}
	if !e.desc.SupportsMode(req.Mode) {
		return builder.StudyResponse{}, builder.NewBuilderError(builder.CodeInvalidInput, "unsupported builder mode for dsl-migrator")
	}
	hc := builder.HostFromContext(ctx)
	reportProgress(ctx, hc, builder.StageStudy, "scanning", 10, "正在扫描已脱敏来源中的 DSL、OpenAPI 与 SQL 定义", 1, 3)

	docs, readWarnings, err := collectStagedDocuments(ctx, hc, req.Sources)
	if err != nil {
		return builder.StudyResponse{}, err
	}
	if strings.TrimSpace(req.Brief) != "" {
		docs = append(docs, parsedDocument{SourceRef: "brief", Content: req.Brief})
	}

	reportProgress(ctx, hc, builder.StageStudy, "parsing", 55, fmt.Sprintf("正在确定性解析 %d 份候选文档（零 Token）", len(docs)), 2, 3)
	acc := newStudyAccumulator()
	parsedCount := 0
	for _, doc := range docs {
		if _, ok := detectAndParseDocument(doc, opts.SourceFormat, acc); ok {
			parsedCount++
		}
	}

	if opts.StrictUnsupported && len(acc.UnsupportedNodes) > 0 {
		return builder.StudyResponse{}, builder.NewBuilderError(
			builder.CodeInvalidInput,
			fmt.Sprintf("strictUnsupported blocked %d unsupported node(s): %s", len(acc.UnsupportedNodes), cleanSingleLine(strings.Join(acc.UnsupportedNodes, ", "), 256)),
		)
	}

	if len(acc.StrippedCredPaths) > 0 {
		acc.addNotice(fmt.Sprintf("已自动剥离 %d 处内嵌凭据路径（未保留任何密钥明文）: %s",
			len(acc.StrippedCredPaths),
			cleanSingleLine(strings.Join(acc.StrippedCredPaths[:min(len(acc.StrippedCredPaths), 6)], ", "), 280),
		))
	}

	// Deterministic fallback when only a natural-language brief was supplied (e.g.
	// brief-only invocation or synthetic conformance harness without staged DSL files).
	if parsedCount == 0 {
		evBrief := acc.addEvidence(
			builder.TierSeen,
			"brief",
			"brief",
			"未在来源中发现 Dify/n8n/OpenAPI/SQL 结构化文件，已基于需求说明生成基础迁移骨架",
			cleanSingleLine(req.Brief, 240),
		)
		acc.Title = cleanSingleLine(firstNonEmpty(req.Brief, "DSL 迁移空间"), 80)
		acc.Domain = "工作流与结构迁移"
		acc.addStack("Brief")
		acc.addArch("待补充源契约")
		acc.addWorkflow("brief-loop", "初始迁移闭环流程", "manual", []string{"导入源定义", "人工核验映射"}, []string{"迁移方案确认"}, []string{evBrief})
		acc.addSurface("brief-home", "迁移概览页", "workspace-page", "用于承载待补充的 DSL 与数据表结构", []string{"上传源定义", "核验草稿"}, []string{evBrief})
		acc.addQuestion("q-source", "请上传或粘贴 Dify YAML/JSON、n8n JSON、OpenAPI 契约或 SQL DDL 以启用完整确定性迁移。", "当前仅根据自然语言说明生成基础骨架", "补充源 DSL 文件后重新运行 Study")
		readWarnings = append(readWarnings, "未检测到标准 Dify/n8n/OpenAPI/SQL 文件，已生成基础骨架与补充提示。")
	}

	if acc.Title == "" {
		acc.Title = "确定性迁移空间"
	}
	if acc.Domain == "" {
		acc.Domain = "工作流与数据迁移"
	}
	arch := strings.Join(acc.ArchitectureStyles, " + ")
	if arch == "" {
		arch = "确定性结构迁移"
	}

	ir := builder.ReverseSpecIR{
		SchemaVersion: builder.ReverseSpecSchemaVersion,
		EngineID:      migratorEngineID,
		Mode:          req.Mode,
		GeneratedAt:   e.now().UTC().Format(time.RFC3339),
		TargetSummary: builder.TargetSummary{
			Title:             cleanSingleLine(acc.Title, 256),
			Domain:            cleanSingleLine(acc.Domain, 256),
			ArchitectureStyle: cleanSingleLine(arch, 256),
			DetectedStack:     acc.DetectedStack,
		},
		Entities:     acc.Entities,
		Surfaces:     acc.Surfaces,
		Workflows:    acc.Workflows,
		Capabilities: acc.Capabilities,
		Evidence:     acc.Evidence,
		Compliance: builder.ReverseSpecCompliance{
			CleanRoomVerified: true,
			DeepModeUsed:      false,
			Licenses:          acc.Licenses,
			Notices:           acc.Notices,
			Risks:             acc.Risks,
		},
		UnresolvedQuestions: acc.Questions,
	}
	if err := ir.Validate(); err != nil {
		return builder.StudyResponse{}, builder.NewBuilderError(builder.CodePluginError, fmt.Sprintf("assembled ReverseSpecIR failed validation: %v", err))
	}

	reportProgress(ctx, hc, builder.StageStudy, "completed", 100, fmt.Sprintf("已完成零 Token 确定性拆解（%d 条实测证据）", len(ir.Evidence)), 3, 3)
	return builder.StudyResponse{
		ReverseSpec: ir,
		Warnings:    trimWarnings(readWarnings),
	}, nil
}

func (e *migratorEngine) Synthesize(ctx context.Context, req builder.SynthesizeRequest) (builder.SynthesizeResponse, error) {
	opts, err := decodeMigratorOptions(req.Options)
	if err != nil {
		return builder.SynthesizeResponse{}, builder.NewBuilderError(builder.CodeInvalidInput, "invalid migrator options")
	}
	hc := builder.HostFromContext(ctx)
	reportProgress(ctx, hc, builder.StageSynthesize, "compiling", 35, "正在根据已核验的结构生成空间蓝图", 1, 2)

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
		})
		if studyErr != nil {
			return builder.SynthesizeResponse{}, studyErr
		}
		ir = studyResp.ReverseSpec
		emittedIR = &ir
		warnings = append(warnings, studyResp.Warnings...)
	}

	bpRaw, err := synthesizeCandidateBlueprint(ir, req.InventorySnapshot, opts)
	if err != nil {
		return builder.SynthesizeResponse{}, err
	}
	reportProgress(ctx, hc, builder.StageSynthesize, "completed", 100, "已生成待审阅的空间蓝图和应用草稿", 2, 2)
	return builder.SynthesizeResponse{
		Blueprint:   bpRaw,
		ReverseSpec: emittedIR,
		Warnings:    trimWarnings(warnings),
	}, nil
}

func (e *migratorEngine) Verify(ctx context.Context, req builder.VerifyRequest) (builder.VerifyResponse, error) {
	if _, err := decodeMigratorOptions(req.Options); err != nil {
		return builder.VerifyResponse{}, builder.NewBuilderError(builder.CodeInvalidInput, "invalid migrator options")
	}
	hc := builder.HostFromContext(ctx)
	reportProgress(ctx, hc, builder.StageVerify, "verifying", 50, "正在对照 ReverseSpecIR/1 核验蓝图覆盖率", 1, 2)
	rep, err := computeDeterministicVerifyReport(req.ReverseSpec, req.Blueprint)
	if err != nil {
		return builder.VerifyResponse{}, err
	}
	reportProgress(ctx, hc, builder.StageVerify, "completed", 100, fmt.Sprintf("已完成覆盖率核验（得分 %d）", rep.CoverageScore), 2, 2)
	return builder.VerifyResponse{Report: rep}, nil
}

func collectStagedDocuments(ctx context.Context, hc *builder.HostClient, sources []builder.SourceManifestItem) ([]parsedDocument, []string, error) {
	if hc == nil || len(sources) == 0 {
		return nil, nil, nil
	}
	docs := make([]parsedDocument, 0, len(sources))
	var warnings []string
	totalRead := 0

	for _, src := range sources {
		if src.Kind == builder.SourceBrief {
			continue
		}
		cursor := ""
		filesRead := 0
		for page := 0; page < 4 && filesRead < maxFilesPerSource && totalRead < maxTotalReadBytes; page++ {
			listRes, err := hc.SourceList(ctx, builder.SourceListParams{
				SourceID: src.SourceID,
				Cursor:   cursor,
				Limit:    64,
			})
			if err != nil {
				if isUnavailableOrNotFound(err) {
					warnings = append(warnings, fmt.Sprintf("未能列出来源 %s，已跳过该来源。", cleanSingleLine(src.Label, 80)))
					break
				}
				return nil, nil, err
			}
			for _, entry := range listRes.Entries {
				if entry.IsDir || !isCandidateDSLPath(entry.Path) {
					continue
				}
				if filesRead >= maxFilesPerSource || totalRead >= maxTotalReadBytes {
					break
				}
				readRes, readErr := hc.SourceRead(ctx, builder.SourceReadParams{
					SourceID: src.SourceID,
					Path:     entry.Path,
					MaxBytes: min(maxBytesPerFile, maxTotalReadBytes-totalRead),
				})
				if readErr != nil {
					if isUnavailableOrNotFound(readErr) {
						continue
					}
					return nil, nil, readErr
				}
				totalRead += len(readRes.Content)
				filesRead++
				docs = append(docs, parsedDocument{
					SourceRef: cleanSingleLine(src.Label+"/"+entry.Path, 400),
					Content:   readRes.Content,
				})
			}
			if listRes.NextCursor == "" || !listRes.Truncated {
				break
			}
			cursor = listRes.NextCursor
		}
	}
	return docs, warnings, nil
}

func isCandidateDSLPath(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".yaml", ".yml", ".json", ".sql", ".ddl", ".txt":
		return true
	default:
		return false
	}
}

func isUnavailableOrNotFound(err error) bool {
	var be *builder.BuilderError
	if errors.As(err, &be) && be != nil {
		return be.Code == builder.CodeBrokerUnavailable || be.Code == builder.CodeNotFound
	}
	return false
}

func reportProgress(ctx context.Context, hc *builder.HostClient, stage builder.Stage, phase string, pct int, msg string, step, total int) {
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

func trimWarnings(warnings []string) []string {
	out := make([]string, 0, min(len(warnings), builder.MaxWarnings))
	for _, w := range warnings {
		if len(out) >= builder.MaxWarnings {
			break
		}
		if c := cleanSingleLine(w, 400); c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

func nonNilSources(s []builder.SourceManifestItem) []builder.SourceManifestItem {
	if s == nil {
		return []builder.SourceManifestItem{}
	}
	return s
}
