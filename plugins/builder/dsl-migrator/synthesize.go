package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/builder"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/dsl"
)

// Candidate blueprint DTOs mirroring Host's strict rawModelBlueprint contract
// (zero unknown fields; Host performs authoritative Grounding and compiles
// bootstrapActions/boundaries deterministically).
type candidateBlueprint struct {
	SchemaVersion      string                   `json:"schemaVersion"`
	SuggestedName      string                   `json:"suggestedName"`
	GoalSummary        string                   `json:"goalSummary"`
	EnabledModules     []string                 `json:"enabledModules"`
	Pages              []candidatePage          `json:"pages"`
	Modules            []candidateModule        `json:"modules"`
	MigrationDecisions []candidateDecision      `json:"migrationDecisions,omitempty"`
	LicenseNotices     []candidateLicenseNotice `json:"licenseNotices,omitempty"`
}

type candidatePage struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Section      string   `json:"section"`
	Group        string   `json:"group"`
	Summary      string   `json:"summary"`
	Objects      []string `json:"objects,omitempty"`
	CapabilityID string   `json:"capabilityId"`
	Enabled      bool     `json:"enabled"`
}

type candidateClaimedRef struct {
	Kind        string `json:"kind"`
	PackageID   string `json:"packageId,omitempty"`
	Version     string `json:"version,omitempty"`
	ItemID      string `json:"itemId,omitempty"`
	ResourceID  string `json:"resourceId,omitempty"`
	ConnectorID string `json:"connectorId,omitempty"`
	TemplateID  string `json:"templateId,omitempty"`
}

type candidateModule struct {
	ID                  string               `json:"id"`
	Name                string               `json:"name"`
	ResourceKind        string               `json:"resourceKind"`
	CapabilityID        string               `json:"capabilityId"`
	Strategy            string               `json:"strategy"`
	RecommendedStrategy string               `json:"recommendedStrategy,omitempty"`
	ClaimedRef          *candidateClaimedRef `json:"claimedRef,omitempty"`
	Rationale           string               `json:"rationale"`
	GapNote             string               `json:"gapNote,omitempty"`
	DeliveryTier        string               `json:"deliveryTier,omitempty"`
	SourceModule        string               `json:"sourceModule,omitempty"`
	WorkflowDraft       *dsl.Workflow2Draft  `json:"workflowDraft,omitempty"`
	DeclarativeAppDraft *declAppDraft        `json:"declarativeAppDraft,omitempty"`
}

type candidateDecision struct {
	ID             string `json:"id,omitempty"`
	Topic          string `json:"topic"`
	Question       string `json:"question"`
	Recommendation string `json:"recommendation"`
	Impact         string `json:"impact,omitempty"`
}

type candidateLicenseNotice struct {
	SourceLabel   string `json:"sourceLabel"`
	License       string `json:"license"`
	HasNoticeFile bool   `json:"hasNoticeFile"`
	Note          string `json:"note"`
}

// aboard.declarative-app/1 draft structures matching Host declarativeapp.Draft.
type declAppDraft struct {
	SchemaVersion string      `json:"schemaVersion"`
	Label         string      `json:"label"`
	Description   string      `json:"description,omitempty"`
	Spec          declAppSpec `json:"spec"`
}

type declAppSpec struct {
	Tables []declTable `json:"tables"`
	Pages  []declPage  `json:"pages"`
}

type declTable struct {
	ID       string      `json:"id"`
	Label    string      `json:"label"`
	KeyLabel string      `json:"keyLabel"`
	Fields   []declField `json:"fields"`
}

type declField struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Kind     string   `json:"kind"`
	Required bool     `json:"required"`
	Indexed  bool     `json:"indexed"`
	Unique   bool     `json:"unique"`
	Relation string   `json:"relation"`
	Choices  []string `json:"choices"`
}

type declPage struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Table string `json:"table"`
	Kind  string `json:"kind"`
	Group string `json:"group"`
}

// Host InventorySnapshot read-only subset for grounded claimedRef lookup.
type invSnapshot struct {
	InstalledPlugins         []invInstalledPlugin `json:"installedPlugins"`
	MarketPlugins            []invMarketPlugin    `json:"marketPlugins"`
	ConsoleConnectors        []invConnector       `json:"consoleConnectors"`
	BuiltinWorkflowTemplates []invBuiltinWorkflow `json:"builtinWorkflowTemplates"`
}

type invInstalledPlugin struct {
	PackageID string   `json:"packageId"`
	Version   string   `json:"version"`
	Domains   []string `json:"domains"`
	Approved  bool     `json:"approved"`
}

type invMarketPlugin struct {
	ItemID  string `json:"itemId"`
	Version string `json:"version"`
	Title   string `json:"title"`
}

type invConnector struct {
	ConnectorID string `json:"connectorId"`
	DisplayName string `json:"displayName"`
	Enabled     bool   `json:"enabled"`
}

type invBuiltinWorkflow struct {
	TemplateID string `json:"templateId"`
	Title      string `json:"title"`
}

func synthesizeCandidateBlueprint(ir builder.ReverseSpecIR, rawInv json.RawMessage, opts migratorOptions) (json.RawMessage, error) {
	var inv invSnapshot
	if len(rawInv) > 0 {
		_ = json.Unmarshal(rawInv, &inv)
	}

	pageCap := 16
	modCap := 24
	if opts.TargetScope == "mvp-loop" {
		pageCap = 6
		modCap = 12
	}

	enabledSet := map[string]bool{}
	pages := make([]candidatePage, 0, min(len(ir.Surfaces)+len(ir.Entities), pageCap))
	modules := make([]candidateModule, 0, modCap)
	seenPageID := map[string]bool{}
	seenModID := map[string]bool{}

	// 1. Map surfaces to workspace pages.
	for i, surf := range ir.Surfaces {
		if len(pages) >= pageCap {
			break
		}
		pid := allocateSlugID(surf.ID, fmt.Sprintf("page-%d", i+1), seenPageID)
		capID := "business-app"
		if strings.Contains(strings.ToLower(surf.Title+surf.Summary), "工作流") || strings.Contains(strings.ToLower(surf.Title), "workflow") {
			capID = "workflow"
		}
		enabledSet[capID] = true
		objs := make([]string, 0, min(len(surf.Actions), 6))
		for _, act := range surf.Actions {
			if len(objs) >= 6 {
				break
			}
			objs = append(objs, cleanSingleLine(act, 32))
		}
		pages = append(pages, candidatePage{
			ID:           pid,
			Title:        cleanSingleLine(surf.Title, 44),
			Section:      "business",
			Group:        "核心业务",
			Summary:      cleanSingleLine(firstNonEmpty(surf.Summary, surf.Title), 240),
			Objects:      objs,
			CapabilityID: capID,
			Enabled:      true,
		})
	}

	// 2. Map entities to a grounded aboard.declarative-app/1 business page module.
	if opts.includeDraftPages() && len(ir.Entities) > 0 && len(modules) < modCap {
		draft := buildDeclarativeAppDraft(ir.TargetSummary.Title, ir.Entities, opts.TargetScope == "mvp-loop")
		if draft != nil {
			enabledSet["business-app"] = true
			modID := allocateSlugID("app-"+slugToken(ir.TargetSummary.Title), "mod-app", seenModID)
			entityNames := make([]string, 0, len(ir.Entities))
			for _, e := range ir.Entities {
				entityNames = append(entityNames, e.Name)
			}
			modules = append(modules, candidateModule{
				ID:                  modID,
				Name:                cleanSingleLine(draft.Label, 60),
				ResourceKind:        "business-page",
				CapabilityID:        "business-app",
				Strategy:            "custom-build",
				RecommendedStrategy: "custom-build",
				Rationale:           cleanSingleLine("由实测 DSL/Schema 实体确定性编译为声明式业务台账草稿: "+strings.Join(entityNames, ", "), 480),
				DeliveryTier:        "immediate",
				SourceModule:        cleanSingleLine(strings.Join(entityNames, ","), 120),
				DeclarativeAppDraft: draft,
			})
			if len(pages) == 0 {
				pages = append(pages, candidatePage{
					ID:           allocateSlugID("page-entities", "page-1", seenPageID),
					Title:        cleanSingleLine(draft.Label, 44),
					Section:      "business",
					Group:        "业务台账",
					Summary:      "由解析实体生成的声明式业务管理页",
					Objects:      entityNames[:min(len(entityNames), 6)],
					CapabilityID: "business-app",
					Enabled:      true,
				})
			}
		}
	}

	// 3. Map workflows to deterministic workflow/2 drafts.
	for i, wf := range ir.Workflows {
		if len(modules) >= modCap {
			break
		}
		enabledSet["workflow"] = true
		modID := allocateSlugID(wf.ID, fmt.Sprintf("wf-%d", i+1), seenModID)
		// Study retains step labels only. Reconstructing executable calls
		// from that list would silently erase branching and data mappings.
		if wf.ID == "wf-n8n" || wf.ID == "wf-dify" || strings.HasPrefix(wf.ID, "wf-n8n-") || strings.HasPrefix(wf.ID, "wf-dify-") {
			modules = append(modules, candidateModule{
				ID: modID, Name: cleanSingleLine(wf.Name, 60),
				ResourceKind: "workflow", CapabilityID: "workflow",
				Strategy: "custom-build", RecommendedStrategy: "custom-build",
				DeliveryTier: "follow-up-custom", SourceModule: cleanSingleLine(wf.Name, 120),
				Rationale: "目前仅提取了步骤摘要，未还原连线、分支条件和参数。",
				GapNote:   "请使用工作流迁移工具转换完整导出文件，核对分支和能力绑定后再发布，或连接原服务运行。",
			})
			continue
		}
		draft, err := buildWorkflow2Draft(wf)
		if err != nil {
			return nil, err
		}
		modules = append(modules, candidateModule{
			ID:                  modID,
			Name:                cleanSingleLine(wf.Name, 60),
			ResourceKind:        "workflow",
			CapabilityID:        "workflow",
			Strategy:            "port-reference",
			RecommendedStrategy: "port-reference",
			Rationale:           cleanSingleLine("依据实测源流程确定性生成可执行 workflow/2 草稿（未发布）", 480),
			DeliveryTier:        "immediate",
			SourceModule:        cleanSingleLine(wf.Name, 120),
			WorkflowDraft:       &draft,
		})
	}

	// 4. Map capabilities (replace-builtin or grounded inventory match).
	for i, capItem := range ir.Capabilities {
		if len(modules) >= modCap {
			break
		}
		modID := allocateSlugID(capItem.ID, fmt.Sprintf("cap-%d", i+1), seenModID)
		if capItem.ReplaceWithAboardCore {
			capID := inferPrimaryCapability(capItem.Name + " " + capItem.Reason)
			enabledSet[capID] = true
			modules = append(modules, candidateModule{
				ID:                  modID,
				Name:                cleanSingleLine(capItem.Name, 60),
				ResourceKind:        "plugin",
				CapabilityID:        capID,
				Strategy:            "replace-builtin",
				RecommendedStrategy: "replace-builtin",
				Rationale:           cleanSingleLine(capItem.Reason, 480),
				DeliveryTier:        "immediate",
				SourceModule:        cleanSingleLine(capItem.Name, 120),
			})
			continue
		}
		// Integration capability: ground strictly against Host inventory if available.
		ref := matchInventoryRef(inv, capItem)
		if ref != nil {
			enabledSet["connectors"] = true
			rKind := "plugin"
			if ref.Kind == "console_connector" {
				rKind = "connector"
			}
			modules = append(modules, candidateModule{
				ID:                  modID,
				Name:                cleanSingleLine(capItem.Name, 60),
				ResourceKind:        rKind,
				CapabilityID:        "connectors",
				Strategy:            "reuse-market",
				RecommendedStrategy: "reuse-market",
				ClaimedRef:          ref,
				Rationale:           cleanSingleLine(capItem.Reason, 480),
				DeliveryTier:        "immediate",
				SourceModule:        cleanSingleLine(capItem.Name, 120),
			})
		} else {
			enabledSet["connectors"] = true
			modules = append(modules, candidateModule{
				ID:                  modID,
				Name:                cleanSingleLine(capItem.Name, 60),
				ResourceKind:        "connector",
				CapabilityID:        "connectors",
				Strategy:            "custom-build",
				RecommendedStrategy: "custom-build",
				Rationale:           cleanSingleLine(capItem.Reason, 480),
				GapNote:             "宿主目录中尚未绑定对应连接器，建议在创建后按需配置控制台 MCP 连接器。",
				DeliveryTier:        "follow-up-custom",
				SourceModule:        cleanSingleLine(capItem.Name, 120),
			})
		}
	}

	// Ensure canonical enabledModules ordering.
	enabledModules := make([]string, 0, len(enabledSet))
	for _, cid := range []string{"knowledge", "agent", "workflow", "business-app", "connectors"} {
		if enabledSet[cid] {
			enabledModules = append(enabledModules, cid)
		}
	}
	if len(enabledModules) == 0 {
		enabledModules = []string{"workflow"}
	}

	// 5. Carry unresolved questions & compliance notices into migrationDecisions / licenseNotices.
	var decisions []candidateDecision
	for i, q := range ir.UnresolvedQuestions {
		if len(decisions) >= 12 {
			break
		}
		decisions = append(decisions, candidateDecision{
			ID:             fmt.Sprintf("decision-%d", i+1),
			Topic:          "迁移确认项",
			Question:       cleanSingleLine(q.Question, 480),
			Recommendation: cleanSingleLine(firstNonEmpty(q.DefaultChoice, "建议先按首期核心闭环落地"), 480),
			Impact:         cleanSingleLine(q.Impact, 240),
		})
	}
	for i, risk := range ir.Compliance.Risks {
		if len(decisions) >= 12 {
			break
		}
		decisions = append(decisions, candidateDecision{
			ID:             fmt.Sprintf("risk-%d", i+1),
			Topic:          "迁移安全风险",
			Question:       cleanSingleLine(risk, 480),
			Recommendation: "已按洁净室与零凭据规则拦截高危逻辑，请使用受控工作流节点或审批节点替代。",
		})
	}

	var licenses []candidateLicenseNotice
	for _, lic := range ir.Compliance.Licenses {
		if len(licenses) >= 6 {
			break
		}
		licenses = append(licenses, candidateLicenseNotice{
			SourceLabel:   cleanSingleLine(ir.TargetSummary.Title, 120),
			License:       cleanSingleLine(lic, 64),
			HasNoticeFile: len(ir.Compliance.Notices) > 0,
			Note:          "来源契约声明许可证，已仅提取结构与行为规格。",
		})
	}

	bp := candidateBlueprint{
		SchemaVersion:      "blueprint/1",
		SuggestedName:      cleanSingleLine(firstNonEmpty(ir.TargetSummary.Title, "迁移空间"), 60),
		GoalSummary:        cleanSingleLine(fmt.Sprintf("基于 %s 的确定性零 Token 迁移空间蓝图。", firstNonEmpty(strings.Join(ir.TargetSummary.DetectedStack, "/"), "DSL")), 512),
		EnabledModules:     enabledModules,
		Pages:              pages,
		Modules:            modules,
		MigrationDecisions: decisions,
		LicenseNotices:     licenses,
	}
	raw, err := json.Marshal(bp)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func buildDeclarativeAppDraft(title string, entities []builder.ReverseSpecEntity, mvpOnly bool) *declAppDraft {
	maxTables := 8
	if mvpOnly {
		maxTables = 4
	}
	tables := make([]declTable, 0, min(len(entities), maxTables))
	pages := make([]declPage, 0, maxTables*2)
	usedTableID := map[string]bool{}
	usedPageID := map[string]bool{}
	usedPageLabel := map[string]bool{}

	for i, ent := range entities {
		if len(tables) >= maxTables {
			break
		}
		tid := uniqueDeclID(ent.ID, fmt.Sprintf("tbl_%d", i+1), usedTableID)
		tLabel := cleanDeclLabel(ent.Name, fmt.Sprintf("台账%d", i+1))
		keyLabel := "编号"
		usedFieldID := map[string]bool{}
		usedFieldLabel := map[string]bool{keyLabel: true}

		fields := make([]declField, 0, 12)
		hasStatusChoice := false
		statusFieldID := ""

		// Add explicit choice field when entity has >= 2 distinct states.
		cleanStates := make([]string, 0, len(ent.States))
		for _, st := range ent.States {
			sl := cleanDeclLabel(st, "")
			if sl != "" && !slices.Contains(cleanStates, sl) && len(cleanStates) < 12 {
				cleanStates = append(cleanStates, sl)
			}
		}
		if len(cleanStates) >= 2 {
			statusFieldID = uniqueDeclID("status", "status", usedFieldID)
			sLabel := uniqueLabel("状态", usedFieldLabel)
			fields = append(fields, declField{
				ID:       statusFieldID,
				Label:    sLabel,
				Kind:     "choice",
				Required: true,
				Indexed:  true,
				Unique:   false,
				Relation: "",
				Choices:  cleanStates,
			})
			hasStatusChoice = true
		}

		for j, rawF := range ent.Fields {
			if len(fields) >= 10 {
				break
			}
			lowF := strings.ToLower(strings.TrimSpace(rawF))
			if hasStatusChoice && (lowF == "status" || lowF == "state") {
				continue
			}
			fid := uniqueDeclID(rawF, fmt.Sprintf("field_%d", j+1), usedFieldID)
			flabel := uniqueLabel(cleanDeclLabel(rawF, fmt.Sprintf("字段%d", j+1)), usedFieldLabel)
			kind := inferDeclFieldKind(lowF)
			fields = append(fields, declField{
				ID:       fid,
				Label:    flabel,
				Kind:     kind,
				Required: j == 0,
				Indexed:  j == 0,
				Unique:   false,
				Relation: "",
				Choices:  []string{},
			})
		}
		if len(fields) == 0 {
			fid := uniqueDeclID("title", "title", usedFieldID)
			fields = append(fields, declField{
				ID:       fid,
				Label:    uniqueLabel("名称", usedFieldLabel),
				Kind:     "text",
				Required: true,
				Indexed:  true,
				Choices:  []string{},
			})
		}

		tables = append(tables, declTable{
			ID:       tid,
			Label:    tLabel,
			KeyLabel: keyLabel,
			Fields:   fields,
		})

		listPageID := uniqueDeclID("list_"+tid, fmt.Sprintf("list_%d", i+1), usedPageID)
		listLabel := uniqueLabel(cleanDeclLabel(tLabel+"列表", fmt.Sprintf("列表%d", i+1)), usedPageLabel)
		pages = append(pages, declPage{
			ID:    listPageID,
			Label: listLabel,
			Table: tid,
			Kind:  "list",
			Group: "",
		})
		if hasStatusChoice && len(pages) < 16 {
			boardPageID := uniqueDeclID("board_"+tid, fmt.Sprintf("board_%d", i+1), usedPageID)
			boardLabel := uniqueLabel(cleanDeclLabel(tLabel+"看板", fmt.Sprintf("看板%d", i+1)), usedPageLabel)
			pages = append(pages, declPage{
				ID:    boardPageID,
				Label: boardLabel,
				Table: tid,
				Kind:  "board",
				Group: statusFieldID,
			})
		}
	}
	if len(tables) == 0 {
		return nil
	}
	return &declAppDraft{
		SchemaVersion: "aboard.declarative-app/1",
		Label:         cleanDeclLabel(firstNonEmpty(title, "迁移应用"), "迁移应用"),
		Description:   cleanSingleLine("由 DSL/Schema 实体自动生成的声明式业务管理草稿", 240),
		Spec: declAppSpec{
			Tables: tables,
			Pages:  pages,
		},
	}
}

func buildWorkflow2Draft(wf builder.ReverseSpecWorkflow) (dsl.Workflow2Draft, error) {
	nodes := []dsl.WFNode{
		{ID: "start", Label: "开始", Kind: "start"},
	}
	edges := make([]dsl.WFEdge, 0, len(wf.Steps)+len(wf.ApprovalPoints)+2)
	prevID := "start"

	stepIdx := 0
	for _, step := range wf.Steps {
		if len(nodes) >= 14 {
			break
		}
		stepIdx++
		nid := fmt.Sprintf("step_%d", stepIdx)
		label := cleanSingleLine(step, 100)
		if label == "" {
			label = fmt.Sprintf("步骤 %d", stepIdx)
		}
		low := strings.ToLower(step)
		if strings.Contains(low, "审批") || strings.Contains(low, "approval") {
			nodes = append(nodes, dsl.WFNode{
				ID:    nid,
				Label: label,
				Kind:  "approval",
				Approval: &dsl.WFApprovalConfig{
					Title:        cleanSingleLine(firstNonEmpty(label, fmt.Sprintf("审批 %d", stepIdx)), 120),
					Instructions: "请人工复核前置步骤结果后再继续执行。",
					TTLSeconds:   86400,
				},
			})
		} else {
			capName := "agent.run"
			switch {
			case strings.Contains(low, "知识") || strings.Contains(low, "retriev"):
				capName = "knowledge.retrieval"
			case strings.Contains(low, "通知") || strings.Contains(low, "notify"):
				capName = "notification.send"
			case strings.Contains(low, "工具") || strings.Contains(low, "http") || strings.Contains(low, "mcp"):
				capName = "mcp.tool"
			}
			nodes = append(nodes, dsl.WFNode{
				ID:    nid,
				Label: label,
				Kind:  "call",
				Call: &dsl.WFCallConfig{
					Capability: capName,
					Inputs: map[string]any{
						"query": "{{input.request}}",
					},
					TimeoutMS: 30000,
					OnError:   "fail",
				},
			})
		}
		edges = append(edges, dsl.WFEdge{From: prevID, To: nid})
		prevID = nid
	}

	if len(nodes) == 1 {
		nodes = append(nodes, dsl.WFNode{
			ID:    "step_1",
			Label: "执行核心步骤",
			Kind:  "call",
			Call: &dsl.WFCallConfig{
				Capability: "agent.run",
				Inputs:     map[string]any{"query": "{{input.request}}"},
				TimeoutMS:  30000,
				OnError:    "fail",
			},
		})
		edges = append(edges, dsl.WFEdge{From: "start", To: "step_1"})
		prevID = "step_1"
	}

	nodes = append(nodes, dsl.WFNode{
		ID:    "end",
		Label: "完成",
		Kind:  "end",
		End: &dsl.WFEndConfig{
			Outputs: map[string]any{"status": "completed"},
		},
	})
	edges = append(edges, dsl.WFEdge{From: prevID, To: "end"})

	title := cleanSingleLine(firstNonEmpty(wf.Name, "迁移工作流"), 110)
	if title == "" {
		title = "迁移工作流"
	}
	draft := dsl.Workflow2Draft{
		SchemaVersion: dsl.Workflow2SchemaVersion,
		Title:         title,
		Description:   cleanSingleLine("由确定性迁移引擎从源流程生成的未发布 workflow/2 草稿", 480),
		InputSchema: []dsl.WFInputField{
			{
				Name:        "request",
				Label:       "输入内容",
				Type:        "string",
				Required:    true,
				Description: "触发流程的业务输入参数",
			},
		},
		Nodes: nodes,
		Edges: edges,
	}
	if err := dsl.ValidateWorkflow2(draft); err != nil {
		return dsl.Workflow2Draft{}, builder.NewBuilderError(builder.CodePluginError, fmt.Sprintf("synthesized workflow draft failed validation: %v", err))
	}
	return draft, nil
}

func matchInventoryRef(inv invSnapshot, capItem builder.ReverseSpecCapability) *candidateClaimedRef {
	needle := strings.ToLower(capItem.Name + " " + capItem.Reason)
	for _, c := range inv.ConsoleConnectors {
		if c.Enabled && (strings.Contains(needle, strings.ToLower(c.ConnectorID)) || strings.Contains(needle, strings.ToLower(c.DisplayName))) {
			return &candidateClaimedRef{
				Kind:        "console_connector",
				ConnectorID: c.ConnectorID,
			}
		}
	}
	for _, p := range inv.InstalledPlugins {
		if p.Approved && strings.Contains(needle, strings.ToLower(p.PackageID)) {
			return &candidateClaimedRef{
				Kind:      "installed_plugin",
				PackageID: p.PackageID,
				Version:   p.Version,
			}
		}
	}
	for _, m := range inv.MarketPlugins {
		if strings.Contains(needle, strings.ToLower(m.ItemID)) {
			return &candidateClaimedRef{
				Kind:    "market_plugin",
				ItemID:  m.ItemID,
				Version: m.Version,
			}
		}
	}
	return nil
}

func inferPrimaryCapability(text string) string {
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "知识") || strings.Contains(low, "knowledge"):
		return "knowledge"
	case strings.Contains(low, "智能体") || strings.Contains(low, "agent") || strings.Contains(low, "模型"):
		return "agent"
	case strings.Contains(low, "流程") || strings.Contains(low, "workflow"):
		return "workflow"
	case strings.Contains(low, "连接") || strings.Contains(low, "http") || strings.Contains(low, "mcp"):
		return "connectors"
	default:
		return "business-app"
	}
}

func inferDeclFieldKind(low string) string {
	switch {
	case strings.Contains(low, "price") || strings.Contains(low, "amount") || strings.Contains(low, "cost") || strings.Contains(low, "fee"):
		return "money"
	case strings.Contains(low, "count") || strings.Contains(low, "qty") || strings.Contains(low, "quantity") || strings.Contains(low, "priority") || strings.Contains(low, "age"):
		return "integer"
	case strings.HasSuffix(low, "_at") || strings.HasSuffix(low, "_date") || low == "date" || low == "deadline":
		return "date"
	default:
		return "text"
	}
}

func uniqueDeclID(raw, fallback string, used map[string]bool) string {
	base := cleanDeclID(raw, fallback)
	if !used[base] {
		used[base] = true
		return base
	}
	for i := 2; ; i++ {
		suffix := fmt.Sprintf("_%d", i)
		trimmed := base
		if len(trimmed)+len(suffix) > 23 {
			trimmed = trimmed[:23-len(suffix)]
		}
		cand := trimmed + suffix
		if !used[cand] {
			used[cand] = true
			return cand
		}
	}
}

func uniqueLabel(base string, used map[string]bool) string {
	if !used[base] {
		used[base] = true
		return base
	}
	for i := 2; ; i++ {
		cand := cleanDeclLabel(fmt.Sprintf("%s%d", base, i), fmt.Sprintf("项%d", i))
		if !used[cand] {
			used[cand] = true
			return cand
		}
	}
}

func allocateSlugID(raw, fallback string, used map[string]bool) string {
	base := slugToken(raw)
	if base == "" || base[0] < 'a' || base[0] > 'z' {
		base = fallback
	}
	if len(base) > 28 {
		base = strings.TrimRight(base[:28], "-")
	}
	if !used[base] {
		used[base] = true
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !used[cand] {
			used[cand] = true
			return cand
		}
	}
}

// ---------------------------------------------------------------------------
// Deterministic Verify (Coverage Diff)
// ---------------------------------------------------------------------------

type blueprintInspectDoc struct {
	Pages []struct {
		ID      string   `json:"id"`
		Title   string   `json:"title"`
		Summary string   `json:"summary"`
		Objects []string `json:"objects"`
		Enabled *bool    `json:"enabled"`
	} `json:"pages"`
	Modules []struct {
		ID                  string        `json:"id"`
		Name                string        `json:"name"`
		ResourceKind        string        `json:"resourceKind"`
		Strategy            string        `json:"strategy"`
		DeliveryTier        string        `json:"deliveryTier"`
		SourceModule        string        `json:"sourceModule"`
		Rationale           string        `json:"rationale"`
		WorkflowDraft       *dsl.Workflow2Draft `json:"workflowDraft"`
		DeclarativeAppDraft *declAppDraft       `json:"declarativeAppDraft"`
	} `json:"modules"`
	BootstrapActions []struct {
		Title               string              `json:"title"`
		WorkflowTemplateID  string              `json:"workflowTemplateId"`
		WorkflowDefinition  *dsl.Workflow2Draft `json:"workflowDefinition"`
		DeclarativeAppDraft *declAppDraft       `json:"declarativeAppDraft"`
	} `json:"bootstrapActions"`
	MigrationDecisions []struct {
		Topic          string `json:"topic"`
		Question       string `json:"question"`
		Recommendation string `json:"recommendation"`
	} `json:"migrationDecisions"`
}

func computeDeterministicVerifyReport(ir builder.ReverseSpecIR, rawBP json.RawMessage) (builder.VerificationDiffReport, error) {
	var bp blueprintInspectDoc
	if err := json.Unmarshal(rawBP, &bp); err != nil {
		return builder.VerificationDiffReport{}, builder.NewBuilderError(builder.CodeInvalidInput, "invalid blueprint JSON for verification")
	}

	var allPages, enabledPages, tables, immMods, defMods, wfMods, replMods, decisions strings.Builder
	hasReplaceBuiltin := false
	for _, p := range bp.Pages {
		line := strings.ToLower(p.ID + " " + p.Title + " " + p.Summary + " " + strings.Join(p.Objects, " ") + "\n")
		allPages.WriteString(line)
		if p.Enabled == nil || *p.Enabled {
			enabledPages.WriteString(line)
		}
	}
	for _, m := range bp.Modules {
		line := strings.ToLower(m.ID + " " + m.Name + " " + m.SourceModule + " " + m.Rationale + "\n")
		if m.Strategy == "replace-builtin" {
			hasReplaceBuiltin = true
			replMods.WriteString(line)
		}
		if m.Strategy == "skip" || m.DeliveryTier == "follow-up-custom" {
			defMods.WriteString(line)
		} else {
			immMods.WriteString(line)
			if m.ResourceKind == "workflow" {
				wfMods.WriteString(line)
			}
		}
		if m.WorkflowDraft != nil {
			wfMods.WriteString(strings.ToLower(m.WorkflowDraft.Title + " " + m.WorkflowDraft.Description + "\n"))
		}
		if m.DeclarativeAppDraft != nil {
			tables.WriteString(strings.ToLower(m.DeclarativeAppDraft.Label + " "))
			for _, t := range m.DeclarativeAppDraft.Spec.Tables {
				tables.WriteString(strings.ToLower(t.ID + " " + t.Label + " "))
			}
			tables.WriteString("\n")
		}
	}
	for _, a := range bp.BootstrapActions {
		if a.WorkflowDefinition != nil {
			wfMods.WriteString(strings.ToLower(a.Title + " " + a.WorkflowDefinition.Title + "\n"))
		}
		if a.WorkflowTemplateID != "" {
			wfMods.WriteString(strings.ToLower(a.Title + " " + a.WorkflowTemplateID + "\n"))
		}
		if a.DeclarativeAppDraft != nil {
			tables.WriteString(strings.ToLower(a.DeclarativeAppDraft.Label + " "))
			for _, t := range a.DeclarativeAppDraft.Spec.Tables {
				tables.WriteString(strings.ToLower(t.ID + " " + t.Label + " "))
			}
			tables.WriteString("\n")
		}
	}
	for _, d := range bp.MigrationDecisions {
		decisions.WriteString(strings.ToLower(d.Topic + " " + d.Question + " " + d.Recommendation + "\n"))
	}

	allP, enP, tblH := allPages.String(), enabledPages.String(), tables.String()
	immH, defH, wfH := immMods.String(), defMods.String(), wfMods.String()
	replH, decH := replMods.String(), decisions.String()

	items := make([]builder.VerificationDiffItem, 0, len(ir.Entities)+len(ir.Surfaces)+len(ir.Workflows)+len(ir.Capabilities))
	refinements := make([]string, 0, 16)
	addHint := func(msg string) {
		c := cleanSingleLine(msg, 256)
		if c != "" && len(refinements) < builder.MaxIRRefinements && !slices.Contains(refinements, c) {
			refinements = append(refinements, c)
		}
	}

	for _, e := range ir.Entities {
		keys := matchNeedles(e.ID, e.Name)
		st := builder.VerifyMissing
		note := "候选蓝图中未找到该实体对应的台账表或页面对象。"
		if hasAny(tblH, keys) || hasAny(enP, keys) || hasAny(immH, keys) {
			st = builder.VerifyCovered
			note = "实体已映射到声明式表、启用页面或首期模块。"
		} else if hasAny(defH, keys) || hasAny(decH, keys) {
			st = builder.VerifyPartial
			note = "实体仅在后续定制模块或迁移决策中记录。"
		}
		if st != builder.VerifyCovered {
			addHint(fmt.Sprintf("为实体「%s」补充声明式业务表或页面对象映射。", e.Name))
		}
		items = append(items, builder.VerificationDiffItem{
			TargetID: e.ID, TargetKind: builder.TargetKindEntity, Status: st, Note: note, EvidenceIDs: slices.Clone(e.EvidenceIDs),
		})
	}
	for _, s := range ir.Surfaces {
		keys := matchNeedles(s.ID, s.Title)
		st := builder.VerifyMissing
		note := "候选蓝图中未覆盖该业务界面。"
		if hasAny(enP, keys) || hasAny(immH, keys) {
			st = builder.VerifyCovered
			note = "界面已映射到启用的蓝图页面或首期模块。"
		} else if hasAny(allP, keys) || hasAny(defH, keys) {
			st = builder.VerifyPartial
			note = "界面当前为未启用或延期定制项。"
		}
		if st != builder.VerifyCovered {
			addHint(fmt.Sprintf("为界面「%s」补充启用页面或声明式应用草稿。", s.Title))
		}
		items = append(items, builder.VerificationDiffItem{
			TargetID: s.ID, TargetKind: builder.TargetKindSurface, Status: st, Note: note, EvidenceIDs: slices.Clone(s.EvidenceIDs),
		})
	}
	for _, w := range ir.Workflows {
		keys := matchNeedles(w.ID, w.Name)
		st := builder.VerifyMissing
		note := "候选蓝图中缺少对应的工作流模块或草稿。"
		if hasAny(wfH, keys) {
			st = builder.VerifyCovered
			note = "流程已映射到首期 workflow/2 模块或草稿。"
		} else if hasAny(defH, keys) || hasAny(decH, keys) {
			st = builder.VerifyPartial
			note = "流程仅在后续定制或决策说明中提及。"
		}
		if st != builder.VerifyCovered {
			addHint(fmt.Sprintf("为流程「%s」补充 workflow/2 草稿或内置模板绑定。", w.Name))
		}
		items = append(items, builder.VerificationDiffItem{
			TargetID: w.ID, TargetKind: builder.TargetKindWorkflow, Status: st, Note: note, EvidenceIDs: slices.Clone(w.EvidenceIDs),
		})
	}
	for _, c := range ir.Capabilities {
		keys := matchNeedles(c.ID, c.Name)
		st := builder.VerifyMissing
		note := "候选蓝图尚未覆盖该能力。"
		if c.ReplaceWithAboardCore {
			if hasAny(replH, keys) {
				st = builder.VerifyCovered
				note = "已通过 replace-builtin 由 Aboard 底座替代。"
			} else if hasReplaceBuiltin {
				st = builder.VerifyPartial
				note = "蓝图含底座替代项，但未逐项显式对应该能力。"
			}
		} else if hasAny(immH, keys) || hasAny(enP, keys) {
			st = builder.VerifyCovered
			note = "能力已由首期模块或启用页面覆盖。"
		} else if hasAny(defH, keys) || hasAny(decH, keys) {
			st = builder.VerifyPartial
			note = "能力已记录为后续定制项或待决策项。"
		}
		if st != builder.VerifyCovered {
			addHint(fmt.Sprintf("为能力「%s」补充映射或连接器方案。", c.Name))
		}
		items = append(items, builder.VerificationDiffItem{
			TargetID: c.ID, TargetKind: builder.TargetKindCapability, Status: st, Note: note, EvidenceIDs: slices.Clone(c.EvidenceIDs),
		})
	}

	covered, partial, missing := 0, 0, 0
	for _, it := range items {
		switch it.Status {
		case builder.VerifyCovered:
			covered++
		case builder.VerifyPartial:
			partial++
		case builder.VerifyMissing:
			missing++
		}
	}
	score := 100
	if len(items) > 0 {
		score = (covered*100 + partial*50 + len(items)/2) / len(items)
	}
	rep := builder.VerificationDiffReport{
		SchemaVersion:        builder.VerifyReportSchemaVersion,
		CoverageScore:        score,
		MatchedCount:         covered,
		MissingCount:         missing,
		Items:                items,
		SuggestedRefinements: refinements,
	}
	if err := rep.ValidateAgainstIR(ir); err != nil {
		return builder.VerificationDiffReport{}, err
	}
	return rep, nil
}

func matchNeedles(id, label string) []string {
	var needles []string
	if clean := strings.ToLower(strings.TrimSpace(label)); clean != "" {
		needles = append(needles, clean)
	}
	cleanID := strings.ToLower(strings.TrimSpace(id))
	for _, p := range []string{"ent-", "surf-", "wf-", "cap-", "dify-", "n8n-", "oa-", "sql-"} {
		cleanID = strings.TrimPrefix(cleanID, p)
	}
	if len(cleanID) >= 3 {
		needles = append(needles, cleanID)
	}
	return needles
}

func hasAny(haystack string, needles []string) bool {
	if haystack == "" {
		return false
	}
	for _, n := range needles {
		if n != "" && strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}
