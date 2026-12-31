package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/abworks-dev/aboard-host/pluginsdk/builder"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/dsl"
)

type parsedDocument struct {
	SourceRef string
	Content   string
}

type studyAccumulator struct {
	Title              string
	Domain             string
	ArchitectureStyles []string
	DetectedStack      []string
	Entities           []builder.ReverseSpecEntity
	Surfaces           []builder.ReverseSpecSurface
	Workflows          []builder.ReverseSpecWorkflow
	Capabilities       []builder.ReverseSpecCapability
	Evidence           []builder.ReverseSpecEvidence
	Licenses           []string
	Notices            []string
	Risks              []string
	Questions          []builder.UnresolvedQuestion
	UnsupportedNodes   []string
	StrippedCredPaths  []string

	seenEntityID map[string]bool
	seenSurfID   map[string]bool
	seenWFID     map[string]bool
	seenCapID    map[string]bool
	seenQID      map[string]bool
	evSeq        int
}

func newStudyAccumulator() *studyAccumulator {
	return &studyAccumulator{
		ArchitectureStyles: []string{},
		DetectedStack:      []string{},
		Entities:           []builder.ReverseSpecEntity{},
		Surfaces:           []builder.ReverseSpecSurface{},
		Workflows:          []builder.ReverseSpecWorkflow{},
		Capabilities:       []builder.ReverseSpecCapability{},
		Evidence:           []builder.ReverseSpecEvidence{},
		Licenses:           []string{},
		Notices:            []string{},
		Risks:              []string{},
		Questions:          []builder.UnresolvedQuestion{},
		UnsupportedNodes:   []string{},
		StrippedCredPaths:  []string{},
		seenEntityID:       map[string]bool{},
		seenSurfID:         map[string]bool{},
		seenWFID:           map[string]bool{},
		seenCapID:          map[string]bool{},
		seenQID:            map[string]bool{},
	}
}

func (a *studyAccumulator) addEvidence(tier builder.EvidenceTier, sourceRef, probe, summary, excerpt string) string {
	a.evSeq++
	id := fmt.Sprintf("ev-%d", a.evSeq)
	cleanExcerpt := ""
	if strings.TrimSpace(excerpt) != "" {
		cleanExcerpt = cleanMultiline(excerpt, 512)
	}
	ev := builder.ReverseSpecEvidence{
		ID:        id,
		Tier:      tier,
		SourceRef: cleanSingleLine(sourceRef, 512),
		Probe:     cleanSingleLine(probe, 128),
		Summary:   cleanSingleLine(summary, 512),
		Excerpt:   cleanExcerpt,
	}
	if ev.SourceRef == "" {
		ev.SourceRef = "source"
	}
	if ev.Probe == "" {
		ev.Probe = "source.read"
	}
	if ev.Summary == "" {
		ev.Summary = "Observed source definition"
	}
	a.Evidence = append(a.Evidence, ev)
	return id
}

func (a *studyAccumulator) addStack(item string) {
	c := cleanSingleLine(item, 64)
	if c != "" && !slices.Contains(a.DetectedStack, c) && len(a.DetectedStack) < builder.MaxIRStackEntries {
		a.DetectedStack = append(a.DetectedStack, c)
	}
}

func (a *studyAccumulator) addArch(item string) {
	c := cleanSingleLine(item, 96)
	if c != "" && !slices.Contains(a.ArchitectureStyles, c) {
		a.ArchitectureStyles = append(a.ArchitectureStyles, c)
	}
}

func (a *studyAccumulator) addLicense(item string) {
	c := cleanSingleLine(item, 96)
	if c != "" && !slices.Contains(a.Licenses, c) && len(a.Licenses) < builder.MaxIRComplianceEntries {
		a.Licenses = append(a.Licenses, c)
	}
}

func (a *studyAccumulator) addNotice(item string) {
	c := cleanSingleLine(item, 400)
	if c != "" && !slices.Contains(a.Notices, c) && len(a.Notices) < builder.MaxIRComplianceEntries {
		a.Notices = append(a.Notices, c)
	}
}

func (a *studyAccumulator) addRisk(item string) {
	c := cleanSingleLine(item, 400)
	if c != "" && !slices.Contains(a.Risks, c) && len(a.Risks) < builder.MaxIRComplianceEntries {
		a.Risks = append(a.Risks, c)
	}
}

func (a *studyAccumulator) addEntity(rawID, name, desc string, fields, states, evIDs []string) {
	if len(a.Entities) >= builder.MaxIRItemsPerSection || len(evIDs) == 0 {
		return
	}
	id := allocateIRID("ent", rawID, a.seenEntityID)
	cleanFields := cleanStringSlice(fields, builder.MaxIRFieldsPerEntity, 120)
	if len(cleanFields) == 0 {
		cleanFields = []string{"title", "status"}
	}
	a.Entities = append(a.Entities, builder.ReverseSpecEntity{
		ID:          id,
		Name:        cleanSingleLine(firstNonEmpty(name, rawID, "Record"), 120),
		Description: cleanSingleLine(firstNonEmpty(desc, "Parsed domain entity"), 512),
		Fields:      cleanFields,
		States:      cleanStringSlice(states, 24, 64),
		EvidenceIDs: dedupeStrings(evIDs),
	})
}

func (a *studyAccumulator) addSurface(rawID, title, kind, summary string, actions, evIDs []string) {
	if len(a.Surfaces) >= builder.MaxIRItemsPerSection || len(evIDs) == 0 {
		return
	}
	id := allocateIRID("surf", rawID, a.seenSurfID)
	a.Surfaces = append(a.Surfaces, builder.ReverseSpecSurface{
		ID:          id,
		Title:       cleanSingleLine(firstNonEmpty(title, rawID, "应用页面"), 120),
		Kind:        cleanSingleLine(firstNonEmpty(kind, "workspace-page"), 48),
		Summary:     cleanSingleLine(firstNonEmpty(summary, "Migrated workspace surface"), 512),
		Actions:     cleanStringSlice(actions, 24, 120),
		EvidenceIDs: dedupeStrings(evIDs),
	})
}

func (a *studyAccumulator) addWorkflow(rawID, name, trigger string, steps, approvals, evIDs []string) {
	if len(a.Workflows) >= builder.MaxIRItemsPerSection || len(evIDs) == 0 {
		return
	}
	id := allocateIRID("wf", rawID, a.seenWFID)
	cleanSteps := cleanStringSlice(steps, builder.MaxIRStepsPerWorkflow, 180)
	if len(cleanSteps) == 0 {
		cleanSteps = []string{"execute_step"}
	}
	a.Workflows = append(a.Workflows, builder.ReverseSpecWorkflow{
		ID:             id,
		Name:           cleanSingleLine(firstNonEmpty(name, rawID, "Migrated Workflow"), 120),
		Trigger:        cleanSingleLine(firstNonEmpty(trigger, "manual"), 180),
		Steps:          cleanSteps,
		ApprovalPoints: cleanStringSlice(approvals, 24, 180),
		EvidenceIDs:    dedupeStrings(evIDs),
	})
}

func (a *studyAccumulator) addCapability(rawID, name, kind string, replaceCore bool, reason string, evIDs []string) {
	if len(a.Capabilities) >= builder.MaxIRItemsPerSection || len(evIDs) == 0 {
		return
	}
	id := allocateIRID("cap", rawID, a.seenCapID)
	a.Capabilities = append(a.Capabilities, builder.ReverseSpecCapability{
		ID:                    id,
		Name:                  cleanSingleLine(firstNonEmpty(name, rawID, "Capability"), 120),
		Kind:                  cleanSingleLine(firstNonEmpty(kind, "domain"), 48),
		ReplaceWithAboardCore: replaceCore,
		Reason:                cleanSingleLine(firstNonEmpty(reason, "Detected capability requirement"), 512),
		EvidenceIDs:           dedupeStrings(evIDs),
	})
}

func (a *studyAccumulator) addQuestion(rawID, question, impact, defaultChoice string) {
	if len(a.Questions) >= builder.MaxIRQuestions {
		return
	}
	q := cleanSingleLine(question, 400)
	if q == "" {
		return
	}
	id := allocateIRID("q", rawID, a.seenQID)
	a.Questions = append(a.Questions, builder.UnresolvedQuestion{
		ID:            id,
		Question:      q,
		Impact:        cleanSingleLine(impact, 300),
		DefaultChoice: cleanSingleLine(defaultChoice, 180),
	})
}

// detectAndParseDocument dispatches a single staged text document against the
// requested format ("auto", "dify", "n8n", "openapi", "sql").
func detectAndParseDocument(doc parsedDocument, requestedFormat string, acc *studyAccumulator) (string, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(doc.Content, "\ufeff"))
	if trimmed == "" {
		return "", false
	}
	ext := strings.ToLower(filepath.Ext(doc.SourceRef))
	want := strings.ToLower(strings.TrimSpace(requestedFormat))
	if want == "" {
		want = "auto"
	}

	if want == "sql" || (want == "auto" && (ext == ".sql" || ext == ".ddl" || looksLikeSQLDDL(trimmed))) {
		if parseSQLDDL(doc.SourceRef, trimmed, acc) {
			return "sql", true
		}
		if want == "sql" {
			return "", false
		}
	}

	obj, err := dsl.ParseYAMLOrJSON(trimmed)
	if err != nil {
		if want == "auto" && looksLikeSQLDDL(trimmed) && parseSQLDDL(doc.SourceRef, trimmed, acc) {
			return "sql", true
		}
		return "", false
	}

	cleanObj, stripped := dsl.StripSecretsWithOptions(obj, dsl.StripOptions{
		DropUnsafePortableFields: true,
		SanitizeURLsInPlace:      true,
		RedactRawCredentials:     true,
		MaxDepth:                 dsl.DefaultMaxStripDepth,
		MaxPathRunes:             200,
	})
	for _, p := range stripped {
		pathRef := doc.SourceRef + ":" + p
		if !slices.Contains(acc.StrippedCredPaths, pathRef) {
			acc.StrippedCredPaths = append(acc.StrippedCredPaths, pathRef)
		}
	}

	if want == "openapi" || (want == "auto" && isOpenAPIDoc(cleanObj)) {
		if parseOpenAPIDoc(doc.SourceRef, cleanObj, acc) {
			return "openapi", true
		}
	}
	if want == "dify" || (want == "auto" && isDifyDoc(cleanObj)) {
		if parseDifyDoc(doc.SourceRef, cleanObj, acc) {
			return "dify", true
		}
	}
	if want == "n8n" || (want == "auto" && isN8nDoc(cleanObj)) {
		if parseN8nDoc(doc.SourceRef, cleanObj, acc) {
			return "n8n", true
		}
	}
	return "", false
}

// ---------------------------------------------------------------------------
// 1. Dify YAML/JSON Parser
// ---------------------------------------------------------------------------

func isDifyDoc(doc map[string]any) bool {
	if wf := asMap(doc["workflow"]); wf != nil {
		if g := asMap(wf["graph"]); g != nil && len(asSlice(g["nodes"])) > 0 {
			return true
		}
	}
	if g := asMap(doc["graph"]); g != nil && len(asSlice(g["nodes"])) > 0 {
		return true
	}
	if app := asMap(doc["app"]); app != nil && asString(app["mode"]) != "" {
		return true
	}
	return false
}

func parseDifyDoc(sourceRef string, doc map[string]any, acc *studyAccumulator) bool {
	appMap := asMap(doc["app"])
	wfMap := asMap(doc["workflow"])
	graphMap := asMap(wfMap["graph"])
	if graphMap == nil {
		graphMap = asMap(doc["graph"])
	}
	rawNodes := asSlice(graphMap["nodes"])
	if len(rawNodes) == 0 {
		return false
	}

	title := cleanSingleLine(firstNonEmpty(asString(appMap["name"]), asString(doc["name"]), "Dify 迁移工作流"), 120)
	if acc.Title == "" {
		acc.Title = title
	}
	if acc.Domain == "" {
		acc.Domain = "工作流自动化"
	}
	acc.addStack("Dify DSL")
	acc.addArch("Dify 有向工作流编排")

	evID := acc.addEvidence(
		builder.TierSeen,
		sourceRef,
		"dsl.parse.dify",
		fmt.Sprintf("解析到 Dify 工作流「%s」，包含 %d 个源节点", title, len(rawNodes)),
		fmt.Sprintf("workflow=%s nodes=%d", title, len(rawNodes)),
	)

	var steps, approvals, inputFields []string
	hasKnowledge, hasLLM, hasHTTP := false, false, false
	for _, raw := range rawNodes {
		nm := asMap(raw)
		if nm == nil {
			continue
		}
		data := asMap(nm["data"])
		if data == nil {
			data = nm
		}
		nodeType := strings.ToLower(strings.TrimSpace(firstNonEmpty(asString(data["type"]), asString(nm["type"]))))
		nodeTitle := cleanSingleLine(firstNonEmpty(asString(data["title"]), asString(nm["title"]), nodeType), 96)
		switch nodeType {
		case "start":
			for _, v := range asSlice(data["variables"]) {
				if vm := asMap(v); vm != nil {
					if vn := cleanSingleLine(firstNonEmpty(asString(vm["variable"]), asString(vm["label"])), 64); vn != "" {
						inputFields = append(inputFields, vn)
					}
				}
			}
		case "knowledge-retrieval":
			hasKnowledge = true
			steps = append(steps, "知识检索: "+nodeTitle)
		case "llm", "agent":
			hasLLM = true
			steps = append(steps, "智能体推理: "+nodeTitle)
		case "human-input", "approval":
			approvals = append(approvals, nodeTitle)
			steps = append(steps, "人工审批: "+nodeTitle)
		case "http-request", "tool":
			hasHTTP = true
			steps = append(steps, "工具调用: "+nodeTitle)
		case "if-else", "question-classifier":
			steps = append(steps, "条件分支: "+nodeTitle)
		case "iteration":
			steps = append(steps, "批量迭代: "+nodeTitle)
		case "code", "template-transform":
			if nodeType == "code" {
				acc.UnsupportedNodes = append(acc.UnsupportedNodes, fmt.Sprintf("dify:%s(%s)", nodeTitle, nodeType))
				acc.addRisk(fmt.Sprintf("Dify 节点「%s」使用任意脚本执行（code），迁移后需替换为受控插件或规则节点。", nodeTitle))
			}
			steps = append(steps, "数据整理: "+nodeTitle)
		case "end", "answer", "note", "iteration-start":
		default:
			if nodeTitle != "" {
				steps = append(steps, nodeTitle)
			}
		}
	}

	acc.addWorkflow("dify-"+slugToken(title), title, "manual_or_input_trigger", steps, approvals, []string{evID})
	if len(inputFields) > 0 {
		acc.addEntity("dify-input-"+slugToken(title), title+"运行台账", "记录工作流输入参数与执行状态", append(inputFields, "status"), []string{"pending", "running", "completed"}, []string{evID})
	}
	acc.addSurface("dify-console-"+slugToken(title), title+"运行与审阅台", "workspace-page", "用于发起并审阅从 Dify 迁移的工作流运行记录", []string{"发起运行", "查看状态", "人工审批"}, []string{evID})
	if hasKnowledge {
		acc.addCapability("dify-knowledge", "空间知识库检索", "platform", true, "由 Aboard 底座知识库检索能力原生替代", []string{evID})
	}
	if hasLLM {
		acc.addCapability("dify-agent", "托管模型与智能体执行", "platform", true, "由 Aboard 底座智能体与受控模型网关原生替代", []string{evID})
	}
	if hasHTTP {
		acc.addCapability("dify-connector", "外部 HTTP/工具集成", "integration", false, "需通过 Aboard MCP 连接器或受控插件动作接入", []string{evID})
	}
	return true
}

// ---------------------------------------------------------------------------
// 2. n8n JSON Parser
// ---------------------------------------------------------------------------

func isN8nDoc(doc map[string]any) bool {
	nodes := asSlice(doc["nodes"])
	if len(nodes) == 0 {
		return false
	}
	if _, hasConn := doc["connections"]; hasConn {
		return true
	}
	for _, n := range nodes {
		if nm := asMap(n); nm != nil {
			t := strings.ToLower(asString(nm["type"]))
			if strings.Contains(t, "n8n-nodes") || strings.Contains(t, "@n8n/") {
				return true
			}
		}
	}
	return false
}

func parseN8nDoc(sourceRef string, doc map[string]any, acc *studyAccumulator) bool {
	rawNodes := asSlice(doc["nodes"])
	if len(rawNodes) == 0 {
		return false
	}
	title := cleanSingleLine(firstNonEmpty(asString(doc["name"]), "n8n 迁移工作流"), 120)
	if acc.Title == "" {
		acc.Title = title
	}
	if acc.Domain == "" {
		acc.Domain = "自动化编排"
	}
	acc.addStack("n8n JSON")
	acc.addArch("n8n 事件驱动自动化工作流")

	evID := acc.addEvidence(
		builder.TierSeen,
		sourceRef,
		"dsl.parse.n8n",
		fmt.Sprintf("解析到 n8n 工作流「%s」，包含 %d 个源节点", title, len(rawNodes)),
		fmt.Sprintf("n8n=%s nodes=%d", title, len(rawNodes)),
	)

	trigger := "manual"
	var steps, approvals []string
	hasExternal, hasAI, hasNotify := false, false, false
	for _, raw := range rawNodes {
		nm := asMap(raw)
		if nm == nil {
			continue
		}
		name := cleanSingleLine(firstNonEmpty(asString(nm["name"]), "step"), 96)
		typ := strings.ToLower(strings.TrimSpace(asString(nm["type"])))
		switch {
		case strings.Contains(typ, "trigger") || strings.Contains(typ, "webhook") || strings.Contains(typ, "cron"):
			trigger = name
		case strings.Contains(typ, "executecommand") || strings.Contains(typ, ".ssh") || strings.Contains(typ, "readwritefile") || strings.HasSuffix(typ, ".code") || strings.HasSuffix(typ, ".function"):
			acc.UnsupportedNodes = append(acc.UnsupportedNodes, fmt.Sprintf("n8n:%s(%s)", name, typ))
			acc.addRisk(fmt.Sprintf("n8n 高危节点「%s」(%s) 已拦截，需改为受控工作流或审核节点。", name, typ))
			steps = append(steps, "受控改造项: "+name)
		case strings.Contains(typ, "wait") || strings.Contains(typ, "approval") || strings.Contains(typ, "human"):
			approvals = append(approvals, name)
			steps = append(steps, "人工审批: "+name)
		case strings.Contains(typ, "langchain") || strings.Contains(typ, "openai") || strings.Contains(typ, "agent"):
			hasAI = true
			steps = append(steps, "智能体处理: "+name)
		case strings.Contains(typ, "slack") || strings.Contains(typ, "email") || strings.Contains(typ, "telegram") || strings.Contains(typ, "feishu"):
			hasNotify = true
			steps = append(steps, "外发通知: "+name)
		default:
			if strings.Contains(typ, "httprequest") {
				hasExternal = true
			}
			steps = append(steps, name)
		}
	}

	acc.addWorkflow("n8n-"+slugToken(title), title, trigger, steps, approvals, []string{evID})
	acc.addEntity("n8n-run-"+slugToken(title), title+"执行记录", "记录 n8n 迁移工作流触发事件与处理结果", []string{"trigger_source", "summary", "status"}, []string{"queued", "approved", "done"}, []string{evID})
	acc.addSurface("n8n-board-"+slugToken(title), title+"运行看板", "workspace-page", "展示从 n8n 迁移的自动化流程触发状态与人工审核项", []string{"手动触发", "查看运行", "审阅输出"}, []string{evID})
	if hasAI {
		acc.addCapability("n8n-ai", "大模型与智能体执行", "platform", true, "由 Aboard 底座智能体与受控模型网关替代", []string{evID})
	}
	if hasNotify {
		acc.addCapability("n8n-notify", "通知渠道外发", "platform", true, "由 Aboard 通知渠道插件替代并统一脱敏", []string{evID})
	}
	if hasExternal {
		acc.addCapability("n8n-http", "外部服务 API 连接", "integration", false, "通过 Aboard MCP 连接器或受控工具插件替代直连 HTTP 凭据", []string{evID})
	}
	return true
}

// ---------------------------------------------------------------------------
// 3. OpenAPI 3.x / Swagger 2.0 Parser (JSON & YAML)
// ---------------------------------------------------------------------------

func isOpenAPIDoc(doc map[string]any) bool {
	if asString(doc["openapi"]) != "" || asString(doc["swagger"]) != "" {
		return true
	}
	return asMap(doc["paths"]) != nil && asMap(doc["info"]) != nil
}

func parseOpenAPIDoc(sourceRef string, doc map[string]any, acc *studyAccumulator) bool {
	info := asMap(doc["info"])
	paths := asMap(doc["paths"])
	var schemas map[string]any
	if comp := asMap(doc["components"]); comp != nil {
		schemas = asMap(comp["schemas"])
		if sec := asMap(comp["securitySchemes"]); len(sec) > 0 {
			evSec := acc.addEvidence(builder.TierSeen, sourceRef+"#components.securitySchemes", "dsl.parse.openapi", "检测到 OpenAPI 认证方案声明，可由 Aboard 底座权限替代", "")
			acc.addCapability("openapi-auth", "接口认证与主体鉴权", "platform", true, "由 Aboard 底座主体与空间权限体系替代", []string{evSec})
		}
	}
	if schemas == nil {
		schemas = asMap(doc["definitions"])
	}
	if len(paths) == 0 && len(schemas) == 0 {
		return false
	}

	title := cleanSingleLine(firstNonEmpty(asString(info["title"]), "OpenAPI 业务系统"), 120)
	if acc.Title == "" {
		acc.Title = title
	}
	if acc.Domain == "" {
		acc.Domain = "业务数据与接口管理"
	}
	if lic := asMap(info["license"]); lic != nil {
		if ln := asString(lic["name"]); ln != "" {
			acc.addLicense(ln)
		}
	}
	acc.addStack("OpenAPI")
	acc.addArch("REST API 与领域对象模型")

	rootEv := acc.addEvidence(
		builder.TierSeen,
		sourceRef,
		"dsl.parse.openapi",
		fmt.Sprintf("解析到 OpenAPI 契约「%s」（%d 个路径、%d 个对象 Schema）", title, len(paths), len(schemas)),
		fmt.Sprintf("openapi=%s paths=%d schemas=%d", title, len(paths), len(schemas)),
	)

	// Extract schemas -> entities.
	schemaKeys := sortedMapKeys(schemas)
	for _, name := range schemaKeys {
		sm := asMap(schemas[name])
		if sm == nil {
			continue
		}
		props := asMap(sm["properties"])
		var fields, states []string
		for _, pk := range sortedMapKeys(props) {
			fields = append(fields, pk)
			if pm := asMap(props[pk]); pm != nil {
				for _, ev := range asSlice(pm["enum"]) {
					if es := cleanSingleLine(asString(ev), 48); es != "" && !slices.Contains(states, es) {
						states = append(states, es)
					}
				}
			}
		}
		evID := acc.addEvidence(
			builder.TierSeen,
			fmt.Sprintf("%s#components.schemas.%s", sourceRef, name),
			"dsl.parse.openapi",
			fmt.Sprintf("从 OpenAPI Schema 提取实体「%s」，含 %d 个字段", name, len(fields)),
			"",
		)
		if isAuthOrPlatformName(name) {
			acc.addCapability("openapi-core-"+slugToken(name), name+"基础能力", "platform", true, "属于通用账号/审计基础对象，由 Aboard 底座替代", []string{evID})
			continue
		}
		acc.addEntity("oa-"+slugToken(name), name, asString(sm["description"]), fields, states, []string{evID})
	}

	// Group paths by top-level resource segment -> surfaces & mutation workflows.
	grouped := map[string][]string{}
	var mutations []string
	for _, p := range sortedMapKeys(paths) {
		pm := asMap(paths[p])
		if pm == nil {
			continue
		}
		res := primaryPathResource(p)
		for _, method := range []string{"get", "post", "put", "patch", "delete"} {
			op := asMap(pm[method])
			if op == nil {
				continue
			}
			label := cleanSingleLine(firstNonEmpty(asString(op["summary"]), asString(op["operationId"]), strings.ToUpper(method)+" "+p), 96)
			grouped[res] = append(grouped[res], label)
			if method != "get" {
				mutations = append(mutations, label)
			}
		}
	}
	for _, res := range sortedMapKeys(grouped) {
		evID := acc.addEvidence(
			builder.TierSeen,
			fmt.Sprintf("%s#paths./%s", sourceRef, res),
			"dsl.parse.openapi",
			fmt.Sprintf("从 OpenAPI 路径分组 /%s 提取 %d 个业务操作", res, len(grouped[res])),
			"",
		)
		acc.addSurface("oa-surf-"+slugToken(res), res+"管理页", "workspace-page", fmt.Sprintf("对应 OpenAPI /%s 资源操作面板", res), grouped[res], []string{evID})
	}
	if len(mutations) > 0 {
		acc.addWorkflow("oa-wf-"+slugToken(title), title+"变更审批流", "api_mutation_request", mutations, []string{"高风险变更复核"}, []string{rootEv})
	}
	return true
}

// ---------------------------------------------------------------------------
// 4. SQL DDL Parser (Pure Stdlib)
// ---------------------------------------------------------------------------

var (
	sqlCreateTableRe = regexp.MustCompile(`(?is)CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:["` + "`" + `\[]?([a-zA-Z0-9_]+)["` + "`" + `\]]?\.)?["` + "`" + `\[]?([a-zA-Z0-9_]+)["` + "`" + `\]]?\s*\(`)
	sqlEnumValuesRe  = regexp.MustCompile(`(?is)(?:ENUM|IN)\s*\(([^)]+)\)`)
	sqlQuotedValRe   = regexp.MustCompile(`'([^']+)'`)
)

func looksLikeSQLDDL(text string) bool {
	return sqlCreateTableRe.MatchString(text)
}

func parseSQLDDL(sourceRef string, content string, acc *studyAccumulator) bool {
	matches := sqlCreateTableRe.FindAllStringSubmatchIndex(content, -1)
	if len(matches) == 0 {
		return false
	}
	acc.addStack("SQL DDL")
	acc.addArch("关系型台账与声明式数据表")

	found := 0
	for _, m := range matches {
		tableName := content[m[4]:m[5]]
		openParen := m[1] - 1
		body, ok := extractBalancedParens(content, openParen)
		if !ok {
			continue
		}
		found++
		if acc.Title == "" {
			acc.Title = cleanSingleLine(tableName+" 数据管理空间", 120)
		}
		if acc.Domain == "" {
			acc.Domain = "业务台账管理"
		}

		fields, states := parseSQLColumns(body)
		evID := acc.addEvidence(
			builder.TierSeen,
			fmt.Sprintf("%s#table:%s", sourceRef, tableName),
			"dsl.parse.sql",
			fmt.Sprintf("从 SQL DDL 解析到数据表「%s」（%d 个字段）", tableName, len(fields)),
			fmt.Sprintf("CREATE TABLE %s (%s)", tableName, strings.Join(fields, ", ")),
		)
		if isAuthOrPlatformName(tableName) {
			acc.addCapability("sql-core-"+slugToken(tableName), tableName+"账号与审计基础表", "platform", true, "账号、会话与审计表由 Aboard 底座原生替代", []string{evID})
			continue
		}
		acc.addEntity("sql-"+slugToken(tableName), tableName, fmt.Sprintf("由 SQL 表 %s 迁移的业务实体", tableName), fields, states, []string{evID})
		acc.addSurface("sql-surf-"+slugToken(tableName), tableName+"台账页", "workspace-page", fmt.Sprintf("管理 %s 记录的列表与状态流转", tableName), []string{"查询列表", "新增记录", "更新状态"}, []string{evID})
	}
	return found > 0
}

func extractBalancedParens(s string, openIdx int) (string, bool) {
	if openIdx < 0 || openIdx >= len(s) || s[openIdx] != '(' {
		return "", false
	}
	depth := 0
	inSingle := false
	for i := openIdx; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[openIdx+1 : i], true
			}
		}
	}
	return "", false
}

func parseSQLColumns(body string) ([]string, []string) {
	var fields, states []string
	for _, clause := range splitTopLevelCommas(body) {
		line := strings.TrimSpace(stripSQLComments(clause))
		if line == "" {
			continue
		}
		upper := strings.ToUpper(line)
		if strings.HasPrefix(upper, "PRIMARY KEY") ||
			strings.HasPrefix(upper, "FOREIGN KEY") ||
			strings.HasPrefix(upper, "UNIQUE") ||
			strings.HasPrefix(upper, "CONSTRAINT") ||
			strings.HasPrefix(upper, "INDEX") ||
			strings.HasPrefix(upper, "KEY ") ||
			strings.HasPrefix(upper, "CHECK") {
			for _, st := range extractSQLEnumValues(line) {
				if !slices.Contains(states, st) {
					states = append(states, st)
				}
			}
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		col := strings.Trim(parts[0], "\"`[]")
		if col == "" || dsl.IsSecretKey(col) {
			continue
		}
		if !slices.Contains(fields, col) {
			fields = append(fields, col)
		}
		for _, st := range extractSQLEnumValues(line) {
			if !slices.Contains(states, st) {
				states = append(states, st)
			}
		}
	}
	return fields, states
}

func splitTopLevelCommas(s string) []string {
	var parts []string
	start, depth := 0, 0
	inSingle := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func stripSQLComments(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if idx := strings.Index(line, "--"); idx >= 0 {
			line = line[:idx]
		}
		out = append(out, line)
	}
	return strings.Join(out, " ")
}

func extractSQLEnumValues(clause string) []string {
	m := sqlEnumValuesRe.FindStringSubmatch(clause)
	if len(m) < 2 {
		return nil
	}
	var vals []string
	for _, qm := range sqlQuotedValRe.FindAllStringSubmatch(m[1], -1) {
		if len(qm) >= 2 {
			if c := cleanSingleLine(qm[1], 32); c != "" {
				vals = append(vals, c)
			}
		}
	}
	return vals
}

// ---------------------------------------------------------------------------
// Shared Sanitization & Helpers
// ---------------------------------------------------------------------------

func isAuthOrPlatformName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, tok := range []string{"user", "users", "session", "sessions", "auth", "role", "roles", "permission", "audit_log", "auditlog", "login", "token"} {
		if low == tok || strings.HasPrefix(low, tok+"_") || strings.HasSuffix(low, "_"+tok) {
			return true
		}
	}
	return false
}

func primaryPathResource(path string) string {
	for _, seg := range strings.Split(strings.Trim(path, "/"), "/") {
		low := strings.ToLower(strings.TrimSpace(seg))
		if low == "" || low == "api" || low == "v1" || low == "v2" || strings.HasPrefix(low, "{") {
			continue
		}
		return seg
	}
	return "api"
}

func allocateIRID(prefix, raw string, seen map[string]bool) string {
	base := slugToken(raw)
	if base == "" {
		base = "item"
	}
	cand := prefix + "-" + base
	if len(cand) > 64 {
		cand = cand[:64]
	}
	if !seen[cand] {
		seen[cand] = true
		return cand
	}
	for i := 2; ; i++ {
		next := fmt.Sprintf("%s-%d", cand, i)
		if !seen[next] {
			seen[next] = true
			return next
		}
	}
}

func slugToken(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func cleanSingleLine(s string, maxBytes int) string {
	if s == "" {
		return ""
	}
	redacted := builder.RedactDiagnosticText(s, maxBytes)
	redacted = strings.ReplaceAll(redacted, "<", "")
	redacted = strings.ReplaceAll(redacted, ">", "")
	redacted = strings.TrimSpace(redacted)
	return truncateUTF8(redacted, maxBytes)
}

func cleanMultiline(s string, maxBytes int) string {
	if s == "" {
		return ""
	}
	cleaned := cleanSingleLine(s, maxBytes)
	return cleaned
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

func cleanStringSlice(items []string, maxItems, maxBytes int) []string {
	out := make([]string, 0, min(len(items), maxItems))
	for _, it := range items {
		if len(out) >= maxItems {
			break
		}
		if c := cleanSingleLine(it, maxBytes); c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

func dedupeStrings(items []string) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if it != "" && !slices.Contains(out, it) {
			out = append(out, it)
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

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	default:
		return ""
	}
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func cleanDeclLabel(s string, fallback string) string {
	clean := cleanSingleLine(s, 96)
	var b strings.Builder
	runes := 0
	for _, r := range clean {
		if strings.ContainsRune("<>:/\\", r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if runes >= 28 {
			break
		}
		b.WriteRune(r)
		runes++
	}
	res := strings.TrimSpace(b.String())
	if res == "" {
		return fallback
	}
	return res
}

func cleanDeclID(raw string, fallback string) string {
	var b strings.Builder
	lastUnder := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnder = false
		} else if !lastUnder && b.Len() > 0 {
			b.WriteByte('_')
			lastUnder = true
		}
		if b.Len() >= 20 {
			break
		}
	}
	id := strings.Trim(b.String(), "_")
	if id == "" || id[0] < 'a' || id[0] > 'z' {
		id = fallback
	}
	switch id {
	case "key", "value", "constructor", "prototype":
		id = "f_" + id
	}
	if len(id) > 23 {
		id = id[:23]
	}
	return id
}
