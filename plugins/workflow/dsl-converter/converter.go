package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/dsl"
)

type (
	WFInputField     = dsl.WFInputField
	WFNodePosition   = dsl.WFNodePosition
	WFCondition      = dsl.WFCondition
	WFBranchRule     = dsl.WFBranchRule
	WFBranchConfig   = dsl.WFBranchConfig
	WFCallConfig     = dsl.WFCallConfig
	WFParallelBranch = dsl.WFParallelBranch
	WFParallelConfig = dsl.WFParallelConfig
	WFForeachConfig  = dsl.WFForeachConfig
	WFApprovalConfig = dsl.WFApprovalConfig
	WFProposeConfig  = dsl.WFProposeConfig
	WFEndConfig      = dsl.WFEndConfig
	WFNode           = dsl.WFNode
	WFEdge           = dsl.WFEdge
	WFDefinition     = dsl.WFDefinition

	conversionWarning     = dsl.ConversionWarning
	unsupportedNodeReport = dsl.UnsupportedNodeReport
	conversionSummary     = dsl.ConversionSummary
	convertWorkflowOutput = dsl.ConversionReport
)

type convertOptions struct {
	TitleOverride          string `json:"titleOverride,omitempty"`
	StrictUnsupported      bool   `json:"strictUnsupported,omitempty"`
	CollapseParallelFanOut *bool  `json:"collapseParallelFanOut,omitempty"`
}

type convertWorkflowInput struct {
	SourceFormat *string         `json:"sourceFormat"`
	Content      *string         `json:"content"`
	Options      *convertOptions `json:"options,omitempty"`
}

// Intermediate representation (IR) shared by Dify and n8n parsers before DAG
// normalization, fan-out parallel folding, and workflow/2 static validation.
type irEdge struct {
	From         string
	To           string
	Handle       string
	Label        string
	BranchRuleID string
}

type irNode struct {
	SourceID   string
	SourceName string
	SourceType string
	Node       WFNode
	// For branch nodes, maps handle -> rule index or "default".
	BranchMeta      []irBranchSpec
	ConditionGroups []conditionGroup
}

type irBranchSpec struct {
	RuleID    string
	Handle    string
	Label     string
	Condition WFCondition
	IsDefault bool
}

type irGraph struct {
	Title           string
	Description     string
	InputSchema     []WFInputField
	StartSourceID   string
	Nodes           []*irNode
	Edges           []irEdge
	SourceNodeCount int
	MappedCount     int
	RewrittenCount  int
	Warnings        []conversionWarning
	Unsupported     []unsupportedNodeReport
	StrippedPaths   []string
	InvalidRouting  bool
	BindingWarnings []conversionWarning
}

var (
	wfTemplateVarRe = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.-]+)\s*\}\}`)
	difyVarRe       = regexp.MustCompile(`\{\{#([^#\s}]+)#\}\}`)
	n8nNodeRefRe    = regexp.MustCompile(`\$node\[["']([^"']+)["']\]\.json(?:\.([a-zA-Z0-9_.-]+))?`)
	n8nJSONRefRe    = regexp.MustCompile(`\$json(?:\.([a-zA-Z0-9_.-]+))?`)
	n8nExprWrap     = regexp.MustCompile(`\{\{\s*([^}]+)\s*\}\}`)
)

func handleConvertWorkflow(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var req convertWorkflowInput
	if err := sdk.DecodeStrictWithLimit(input, &req, maxConverterFrameBytes); err != nil ||
		req.SourceFormat == nil || req.Content == nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid dsl.convert-workflow request")
	}

	format := strings.ToLower(strings.TrimSpace(*req.SourceFormat))
	if format != "dify" && format != "n8n" {
		return nil, sdk.NewToolError("UNSUPPORTED_FORMAT", "sourceFormat must be 'dify' or 'n8n'")
	}

	collapseParallel := true
	titleOverride := ""
	strictUnsupported := false
	if req.Options != nil {
		titleOverride = strings.TrimSpace(req.Options.TitleOverride)
		strictUnsupported = req.Options.StrictUnsupported
		if req.Options.CollapseParallelFanOut != nil {
			collapseParallel = *req.Options.CollapseParallelFanOut
		}
	}

	rawDoc, err := dsl.ParseYAMLOrJSON(*req.Content)
	if err != nil {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, err.Error())
	}

	sanitizedDoc, strippedPaths := dsl.StripSecrets(rawDoc)

	var g *irGraph
	switch format {
	case "dify":
		g, err = parseDifyWorkflow(sanitizedDoc)
	case "n8n":
		g, err = parseN8nWorkflow(sanitizedDoc)
	}
	if err != nil {
		return nil, err
	}
	g.StrippedPaths = strippedPaths
	g.compileConditions()
	if titleOverride != "" {
		g.Title = sanitizeText(titleOverride, 120)
	}
	if strings.TrimSpace(g.Title) == "" {
		g.Title = fmt.Sprintf("Imported %s Workflow", strings.ToUpper(format))
	}

	if strictUnsupported && len(g.Unsupported) > 0 {
		return nil, sdk.NewToolError("UNSUPPORTED_NODES", fmt.Sprintf("strictUnsupported enabled and %d unsupported node(s) detected", len(g.Unsupported)))
	}

	// A failed predicate has no safe executable approximation. Preserve the
	// migration report, but never offer a JSON definition with altered routing.
	def := WFDefinition{Title: g.Title}
	var parallelCount int
	var wfJSON, wfDigest string
	if !g.InvalidRouting {
		def, parallelCount, err = buildValidWorkflowDefinition(g, collapseParallel)
		if err != nil {
			return nil, err
		}
	}
	if g.InvalidRouting {
		if strictUnsupported {
			return nil, sdk.NewToolError("UNSUPPORTED_NODES", "workflow routing could not be preserved")
		}
		def, parallelCount = WFDefinition{Title: g.Title}, 0
	} else {
		if strictUnsupported && len(g.BindingWarnings) > 0 {
			return nil, sdk.NewToolError("ACTION_BINDING_REQUIRED", "strictUnsupported requires verified tool bindings")
		}
		wfJSON, wfDigest, err = dsl.Workflow2Digest(def)
		if err != nil {
			return nil, sdk.NewToolError("WORKFLOW_VALIDATION_FAILED", fmt.Sprintf("converted workflow failed workflow/2 validation: %v", err))
		}
		if utf8.RuneCountInString(wfJSON) > maxOutJSONRunes {
			return nil, sdk.NewToolError(sdk.CodeInvalidInput, "converted workflowJson exceeds output size cap")
		}
	}

	out := dsl.ConversionReport{
		SourceFormat:        format,
		TargetSchemaVersion: dsl.Workflow2SchemaVersion,
		WorkflowJSON:        wfJSON,
		WorkflowDigest:      wfDigest,
		Summary: dsl.ConversionSummary{
			Title:                   def.Title,
			SourceNodeCount:         g.SourceNodeCount,
			EmittedNodeCount:        len(def.Nodes),
			EmittedEdgeCount:        len(def.Edges),
			MappedCount:             g.MappedCount,
			RewrittenCount:          g.RewrittenCount,
			ParallelGroupCount:      parallelCount,
			UnsupportedCount:        len(g.Unsupported),
			StrippedCredentialCount: len(g.StrippedPaths),
			PublishBlocked:          len(g.Unsupported) > 0 || len(g.BindingWarnings) > 0,
		},
		Warnings:                append(g.BindingWarnings, g.Warnings...),
		UnsupportedNodes:        g.Unsupported,
		StrippedCredentialPaths: g.StrippedPaths,
	}
	out.Normalize()
	if err := out.Validate(); err != nil {
		return nil, sdk.NewToolError("WORKFLOW_VALIDATION_FAILED", fmt.Sprintf("conversion report failed validation: %v", err))
	}
	return json.Marshal(out)
}

// ---------------------------------------------------------------------------
// Real Dify Workflow Parser (JSON & YAML)
// ---------------------------------------------------------------------------

type difyNodeRef struct {
	id   string
	kind string
}

func (r difyNodeRef) template(field string, text bool) string {
	// An empty search still has a human-readable summary. Test emptiness
	// against hits and reserve the summary for textual interpolation.
	if r.kind == "knowledge-retrieval" && field == "result" {
		field = "hits"
		if text {
			field = "summary"
		}
	}
	return "{{" + r.id + "." + field + "}}"
}

func parseDifyWorkflow(doc map[string]any) (*irGraph, error) {
	appMap := asMap(doc["app"])
	wfMap := asMap(doc["workflow"])
	graphMap := asMap(wfMap["graph"])
	if graphMap == nil {
		graphMap = asMap(doc["graph"])
	}
	if graphMap == nil {
		graphMap = doc
	}
	rawNodes := asSlice(graphMap["nodes"])
	if len(rawNodes) == 0 {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "Dify workflow contains no graph.nodes")
	}
	if len(rawNodes) > 128 {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "Dify workflow exceeds 128 source nodes")
	}
	rawEdges := asSlice(graphMap["edges"])

	title := sanitizeText(firstNonEmpty(asString(appMap["name"]), asString(doc["name"]), "Imported Dify Workflow"), 120)
	desc := sanitizeText(firstNonEmpty(asString(appMap["description"]), asString(doc["description"])), 1000)

	g := &irGraph{
		Title:       title,
		Description: desc,
	}

	// Separate top-level nodes from iteration inner child nodes.
	type difyRawNode struct {
		id       string
		parentID string
		nodeType string
		title    string
		pos      *WFNodePosition
		data     map[string]any
	}
	topNodes := make([]difyRawNode, 0, len(rawNodes))
	childrenByIter := make(map[string][]difyRawNode)
	seenSrcID := make(map[string]bool, len(rawNodes))

	for idx, item := range rawNodes {
		nm := asMap(item)
		if nm == nil {
			continue
		}
		data := asMap(nm["data"])
		if data == nil {
			data = nm
		}
		srcID := strings.TrimSpace(asString(nm["id"]))
		if srcID == "" {
			srcID = fmt.Sprintf("node_%d", idx+1)
		}
		if seenSrcID[srcID] {
			return nil, sdk.NewToolError("GRAPH_INTEGRITY", fmt.Sprintf("duplicate Dify node id %q", srcID))
		}
		seenSrcID[srcID] = true

		nodeType := strings.ToLower(strings.TrimSpace(firstNonEmpty(asString(data["type"]), asString(nm["type"]))))
		if nodeType == "iteration-start" || nodeType == "note" {
			continue
		}
		nodeTitle := sanitizeText(firstNonEmpty(asString(data["title"]), asString(nm["title"]), nodeType), 120)
		if nodeTitle == "" {
			nodeTitle = "Step"
		}
		parentID := strings.TrimSpace(firstNonEmpty(asString(nm["parentId"]), asString(data["iteration_id"])))
		pos := parseXYPosition(nm["position"])

		rn := difyRawNode{
			id:       srcID,
			parentID: parentID,
			nodeType: nodeType,
			title:    nodeTitle,
			pos:      pos,
			data:     data,
		}
		if parentID != "" {
			childrenByIter[parentID] = append(childrenByIter[parentID], rn)
		} else {
			topNodes = append(topNodes, rn)
		}
	}
	g.SourceNodeCount = len(topNodes)

	// Assign deterministic valid workflow/2 IDs for all top-level nodes.
	usedIDs := make(map[string]bool)
	idMap := make(map[string]difyNodeRef, len(topNodes))
	for _, rn := range topNodes {
		preferred := rn.id
		if rn.nodeType == "start" {
			preferred = "start"
			g.StartSourceID = rn.id
		} else if rn.nodeType == "end" || rn.nodeType == "answer" {
			preferred = "end"
		} else {
			preferred = rn.title
			if preferred == "" {
				preferred = rn.nodeType
			}
		}
		idMap[rn.id] = difyNodeRef{id: allocateNodeID(preferred, rn.id, usedIDs), kind: rn.nodeType}
	}

	// Build nodes & edges.
	topIDSet := make(map[string]bool, len(topNodes))
	for _, rn := range topNodes {
		topIDSet[rn.id] = true
	}

	for _, rn := range topNodes {
		wfID := idMap[rn.id].id
		switch rn.nodeType {
		case "start":
			g.MappedCount++
			g.InputSchema = parseDifyStartVariables(asSlice(rn.data["variables"]))
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "start",
					Position: rn.pos,
				},
			})

		case "knowledge-retrieval":
			g.MappedCount++
			queryRef := difySelectorToTemplate(asSlice(rn.data["query_variable_selector"]), g.StartSourceID, idMap)
			if queryRef == "" {
				queryRef = "{{input.query}}"
			}
			topK := asInt(rn.data["top_k"], 0)
			if topK <= 0 {
				if mrc := asMap(rn.data["multiple_retrieval_config"]); mrc != nil {
					topK = asInt(mrc["top_k"], 5)
				}
			}
			if topK <= 0 {
				topK = 5
			}
			inputs := map[string]any{
				"query": queryRef,
				"topK":  topK,
			}
			if ds := asStringSlice(rn.data["dataset_ids"]); len(ds) > 0 {
				inputs["datasetIds"] = ds
			}
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "knowledge.retrieval",
						Action:     "search",
						TimeoutMS:  15000,
						Inputs:     inputs,
					},
				},
			})

		case "llm":
			g.MappedCount++
			prompt := buildDifyLLMPrompt(rn.data, g.StartSourceID, idMap)
			inputs := map[string]any{
				"prompt": prompt,
				"stream": true,
			}
			if modelMap := asMap(rn.data["model"]); modelMap != nil {
				if name := strings.TrimSpace(asString(modelMap["name"])); name != "" {
					inputs["modelHint"] = name
				}
			}
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "agent.run",
						Action:     "run",
						TimeoutMS:  60000,
						Inputs:     inputs,
					},
				},
			})

		case "if-else":
			groups, issue := parseDifyIfElseBranches(rn.data, g.StartSourceID, idMap)
			g.addConditionNode(&irNode{
				SourceID: rn.id, SourceName: rn.title, SourceType: rn.nodeType,
				Node:            WFNode{ID: wfID, Label: rn.title, Kind: "branch", Position: rn.pos},
				ConditionGroups: groups,
			}, issue)

		case "question-classifier":
			// agent.run returns model text. It has no verified classId field or
			// guarantee that only a configured class can be selected.
			n := &irNode{SourceID: rn.id, SourceName: rn.title, SourceType: rn.nodeType,
				Node: WFNode{ID: wfID, Label: rn.title, Kind: "branch", Position: rn.pos}}
			g.Nodes = append(g.Nodes, n)
			g.blockMigration(n, "CLASSIFIER_MAPPING_REQUIRED",
				"The target agent does not guarantee a structured class identifier.",
				"Replace the classifier with a verified classification action and explicit comparisons for every class.")

		case "iteration":
			g.RewrittenCount++
			itemsRef := difySelectorToTemplate(asSlice(rn.data["iterator_selector"]), g.StartSourceID, idMap)
			if itemsRef == "" {
				itemsRef = "{{input.items}}"
			}
			maxIter := clampInt(asInt(rn.data["max_iterations"], 20), 1, dsl.MaxForeachIterations)
			maxConc := 1
			if asBool(rn.data["is_parallel"]) {
				maxConc = clampInt(asInt(rn.data["parallel_nums"], 4), 1, dsl.MaxForeachConcurrency)
			}
			innerCall := WFCallConfig{
				Capability: "agent.run",
				Action:     "run",
				TimeoutMS:  30000,
				Inputs: map[string]any{
					"prompt": "Process iteration item: {{item}}",
				},
			}
			children := childrenByIter[rn.id]
			if len(children) > 0 {
				first := children[0]
				switch first.nodeType {
				case "knowledge-retrieval":
					innerCall = WFCallConfig{
						Capability: "knowledge.retrieval",
						Action:     "search",
						TimeoutMS:  15000,
						Inputs:     map[string]any{"query": "{{item}}", "topK": asInt(first.data["top_k"], 5)},
					}
				case "llm":
					innerCall = WFCallConfig{
						Capability: "agent.run",
						Action:     "run",
						TimeoutMS:  30000,
						Inputs:     map[string]any{"prompt": sanitizeText(buildDifyLLMPrompt(first.data, g.StartSourceID, idMap), 4000)},
					}
				case "http-request":
					innerCall = WFCallConfig{
						Capability: "tool.v2",
						Action:     "http.governed-request",
						TimeoutMS:  15000,
						Inputs:     map[string]any{"url": asString(first.data["url"]), "method": firstNonEmpty(asString(first.data["method"]), "POST"), "item": "{{item}}"},
					}
				case "tool":
					capKind := "tool.v2"
					if strings.EqualFold(asString(first.data["provider_type"]), "mcp") {
						capKind = "mcp.tool"
					}
					innerCall = WFCallConfig{
						Capability: capKind,
						Action:     firstNonEmpty(asString(first.data["tool_name"]), "invoke"),
						TimeoutMS:  15000,
						Inputs:     map[string]any{"item": "{{item}}"},
					}
				}
				if len(children) > 1 {
					g.Warnings = append(g.Warnings, conversionWarning{
						Code:         "ITERATION_MULTI_STEP",
						SourceNodeID: rn.id,
						Message:      fmt.Sprintf("Dify iteration %q had %d inner nodes; primary child was mapped into foreach.call.", rn.title, len(children)),
						Remediation:  "Review multi-step loop body and wrap composite steps into a dedicated sub-action or tool.v2 plugin if needed.",
					})
				}
			}
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "foreach",
					Position: rn.pos,
					Foreach: &WFForeachConfig{
						Items:          itemsRef,
						ItemVar:        "item",
						MaxIterations:  maxIter,
						MaxConcurrency: maxConc,
						Call:           innerCall,
					},
				},
			})

		case "http-request":
			g.RewrittenCount++
			method := strings.ToUpper(firstNonEmpty(asString(rn.data["method"]), "GET"))
			urlVal := rewriteDifyTemplates(asString(rn.data["url"]), g.StartSourceID, idMap)
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "tool.v2",
						Action:     "http.governed-request",
						TimeoutMS:  15000,
						Inputs: map[string]any{
							"method": method,
							"url":    urlVal,
						},
					},
				},
			})
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "GOVERNED_EGRESS_REWRITE",
				SourceNodeID: rn.id,
				Message:      fmt.Sprintf("Dify http-request %q mapped to tool.v2 governed egress (embedded auth stripped).", rn.title),
				Remediation:  "Bind a workspace-approved tool.v2 connector or MCP tool and configure Host-managed credentials.",
			})

		case "tool":
			g.RewrittenCount++
			providerType := strings.ToLower(strings.TrimSpace(asString(rn.data["provider_type"])))
			providerName := strings.TrimSpace(asString(rn.data["provider_name"]))
			toolName := strings.TrimSpace(asString(rn.data["tool_name"]))
			capKind := "tool.v2"
			actionName := firstNonEmpty(toolName, "invoke")
			if providerName != "" && toolName != "" {
				actionName = providerName + "." + toolName
			}
			if providerType == "mcp" || strings.Contains(strings.ToLower(providerName), "mcp") {
				capKind = "mcp.tool"
			} else if isNotificationHint(providerName) || isNotificationHint(toolName) {
				capKind = "notification.send"
				actionName = "send"
			}
			params := map[string]any{}
			if tp := asMap(rn.data["tool_parameters"]); tp != nil {
				for k, v := range tp {
					if vm := asMap(v); vm != nil {
						if val, ok := vm["value"]; ok {
							params[k] = rewriteDifyValue(val, g.StartSourceID, idMap)
							continue
						}
					}
					params[k] = rewriteDifyValue(v, g.StartSourceID, idMap)
				}
			}
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: capKind,
						Action:     sanitizeText(actionName, 256),
						TimeoutMS:  30000,
						Inputs:     params,
					},
				},
			})
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "TOOL_BINDING_REVIEW",
				SourceNodeID: rn.id,
				Message:      fmt.Sprintf("Dify tool %q mapped to %s (%s).", rn.title, capKind, actionName),
				Remediation:  "Verify the target workspace has the corresponding plugin or MCP server bound.",
			})

		case "human-input", "human-approval", "approval":
			g.MappedCount++
			instr := sanitizeText(rewriteDifyTemplates(firstNonEmpty(asString(rn.data["instructions"]), asString(rn.data["desc"]), "请审阅上游输出并决定是否放行。"), g.StartSourceID, idMap), 2000)
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "approval",
					Position: rn.pos,
					Approval: &WFApprovalConfig{
						Title:        sanitizeText(rn.title, 160),
						Instructions: instr,
						AllowEdits:   true,
						TTLSeconds:   86400,
					},
				},
			})

		case "propose", "document-write":
			g.MappedCount++
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "propose",
					Position: rn.pos,
					Propose: &WFProposeConfig{
						TargetKind: "resource_create",
						Summary:    sanitizeText(rn.title, 256),
						TTLSeconds: 86400,
						Payload: map[string]any{
							"title": sanitizeText(rn.title, 120),
							"body":  sanitizeText(rewriteDifyTemplates(firstNonEmpty(asString(rn.data["template"]), "{{input.query}}"), g.StartSourceID, idMap), 4000),
						},
					},
				},
			})

		case "notification", "notify":
			g.MappedCount++
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "notification.send",
						Action:     "send",
						TimeoutMS:  15000,
						Inputs: map[string]any{
							"title":   rn.title,
							"summary": sanitizeText(rewriteDifyTemplates(firstNonEmpty(asString(rn.data["message"]), rn.title), g.StartSourceID, idMap), 1000),
						},
					},
				},
			})

		case "template-transform", "variable-aggregator", "assigner", "parameter-extractor", "document-extractor":
			g.RewrittenCount++
			capKind := "tool.v2"
			actionName := "transform." + rn.nodeType
			inputs := map[string]any{"sourceNodeType": rn.nodeType}
			if rn.nodeType == "parameter-extractor" {
				capKind = "agent.run"
				actionName = "extract"
				inputs["prompt"] = sanitizeText(rewriteDifyTemplates(firstNonEmpty(asString(rn.data["instruction"]), "Extract structured parameters."), g.StartSourceID, idMap), 4000)
			} else if tmpl := asString(rn.data["template"]); tmpl != "" {
				inputs["template"] = sanitizeText(rewriteDifyTemplates(tmpl, g.StartSourceID, idMap), 4000)
			}
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: capKind,
						Action:     actionName,
						TimeoutMS:  15000,
						Inputs:     inputs,
					},
				},
			})
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "NODE_REWRITTEN",
				SourceNodeID: rn.id,
				Message:      fmt.Sprintf("Dify %s node %q rewritten to %s (%s).", rn.nodeType, rn.title, capKind, actionName),
				Remediation:  "Verify input/output bindings before publishing in Aboard Workbench.",
			})

		case "end", "answer":
			g.MappedCount++
			outputs := map[string]any{}
			for _, outItem := range asSlice(rn.data["outputs"]) {
				om := asMap(outItem)
				if om == nil {
					continue
				}
				varName := sanitizeFieldName(asString(om["variable"]), "result")
				ref := difySelectorToTemplate(asSlice(om["value_selector"]), g.StartSourceID, idMap)
				if ref != "" {
					outputs[varName] = ref
				}
			}
			if ans := asString(rn.data["answer"]); ans != "" && len(outputs) == 0 {
				outputs["answer"] = sanitizeText(rewriteDifyTemplates(ans, g.StartSourceID, idMap), 4000)
			}
			var endCfg *WFEndConfig
			if len(outputs) > 0 {
				endCfg = &WFEndConfig{Outputs: outputs}
			}
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    rn.title,
					Kind:     "end",
					Position: rn.pos,
					End:      endCfg,
				},
			})

		default:
			reason := fmt.Sprintf("Dify node type %q cannot execute safely inside governed Aboard workflows.", rn.nodeType)
			remediation := "Replace this node with a signed aboard.tool/2 plugin action or MCP tool before publishing."
			if rn.nodeType == "code" {
				reason = "Inline untrusted Python/JavaScript execution ('code') is forbidden in governed Aboard workflows."
				remediation = "Port the script logic into a signed aboard.tool/2 Go plugin action or deterministic template expression."
			}
			g.Unsupported = append(g.Unsupported, unsupportedNodeReport{
				SourceNodeID: rn.id,
				SourceName:   rn.title,
				SourceType:   rn.nodeType,
				Reason:       reason,
				Remediation:  remediation,
			})
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "UNSUPPORTED_NODE",
				SourceNodeID: rn.id,
				Message:      reason,
				Remediation:  remediation,
			})
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.title,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    sanitizeText("[待替换] "+rn.title, 120),
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "tool.v2",
						Action:     sanitizeText("migration.rewrite-required."+firstNonEmpty(rn.nodeType, "unknown"), 256),
						TimeoutMS:  15000,
						Inputs: map[string]any{
							"sourceNodeId":   rn.id,
							"sourceNodeType": rn.nodeType,
						},
					},
				},
			})
		}
	}

	for _, eItem := range rawEdges {
		em := asMap(eItem)
		if em == nil {
			continue
		}
		src := strings.TrimSpace(asString(em["source"]))
		dst := strings.TrimSpace(asString(em["target"]))
		if !topIDSet[src] && !topIDSet[dst] {
			// Inner iteration subgraph edge.
			continue
		}
		if !topIDSet[src] || !topIDSet[dst] {
			return nil, sdk.NewToolError("GRAPH_INTEGRITY", fmt.Sprintf("Dify edge references unknown node %q -> %q", src, dst))
		}
		if src == dst {
			return nil, sdk.NewToolError("GRAPH_CYCLE", fmt.Sprintf("Dify graph contains self-loop on %q", src))
		}
		fromID := idMap[src].id
		toID := idMap[dst].id
		handle := strings.TrimSpace(asString(em["sourceHandle"]))
		g.Edges = append(g.Edges, irEdge{
			From:   fromID,
			To:     toID,
			Handle: handle,
		})
	}

	if err := detectCyclesIR(g.Nodes, g.Edges); err != nil {
		return nil, err
	}
	return g, nil
}

func parseDifyStartVariables(vars []any) []WFInputField {
	if len(vars) == 0 {
		return nil
	}
	seen := map[string]bool{}
	fields := make([]WFInputField, 0, len(vars))
	for i, item := range vars {
		vm := asMap(item)
		if vm == nil {
			continue
		}
		name := sanitizeFieldName(asString(vm["variable"]), fmt.Sprintf("input_%d", i+1))
		if seen[name] {
			continue
		}
		seen[name] = true
		label := sanitizeText(firstNonEmpty(asString(vm["label"]), name), 120)
		ft := "string"
		switch strings.ToLower(strings.TrimSpace(asString(vm["type"]))) {
		case "number":
			ft = "number"
		case "checkbox", "boolean":
			ft = "boolean"
		case "file-list", "array", "array[string]", "array[object]":
			ft = "array"
		case "object":
			ft = "object"
		}
		fields = append(fields, WFInputField{
			Name:     name,
			Label:    label,
			Type:     ft,
			Required: asBool(vm["required"]),
		})
	}
	return fields
}

func buildDifyLLMPrompt(data map[string]any, startSrcID string, idMap map[string]difyNodeRef) string {
	var parts []string
	for _, pItem := range asSlice(data["prompt_template"]) {
		pm := asMap(pItem)
		if pm == nil {
			continue
		}
		txt := strings.TrimSpace(asString(pm["text"]))
		if txt == "" {
			continue
		}
		role := strings.TrimSpace(asString(pm["role"]))
		rewritten := rewriteDifyTemplates(txt, startSrcID, idMap)
		if role != "" {
			parts = append(parts, fmt.Sprintf("[%s] %s", role, rewritten))
		} else {
			parts = append(parts, rewritten)
		}
	}
	if len(parts) == 0 {
		return "Process workspace task using {{input.query}}"
	}
	return sanitizeText(strings.Join(parts, "\n\n"), 8000)
}

func difySelectorToTemplate(sel []any, startSrcID string, idMap map[string]difyNodeRef) string {
	if len(sel) < 2 {
		return ""
	}
	nodeRef := strings.TrimSpace(asString(sel[0]))
	field := sanitizeFieldPath(asString(sel[1]))
	if nodeRef == "" || field == "" {
		return ""
	}
	if nodeRef == startSrcID || nodeRef == "sys" {
		return fmt.Sprintf("{{input.%s}}", field)
	}
	if mapped, ok := idMap[nodeRef]; ok {
		return mapped.template(field, false)
	}
	return ""
}

func rewriteDifyTemplates(text string, startSrcID string, idMap map[string]difyNodeRef) string {
	return difyVarRe.ReplaceAllStringFunc(text, func(match string) string {
		m := difyVarRe.FindStringSubmatch(match)
		if len(m) < 2 {
			return ""
		}
		parts := strings.SplitN(m[1], ".", 2)
		if len(parts) != 2 {
			return ""
		}
		nodeRef := strings.TrimSpace(parts[0])
		field := sanitizeFieldPath(parts[1])
		if field == "" {
			return ""
		}
		if nodeRef == startSrcID || nodeRef == "sys" {
			return fmt.Sprintf("{{input.%s}}", field)
		}
		if mapped, ok := idMap[nodeRef]; ok {
			return mapped.template(field, true)
		}
		return "[unresolved:" + sanitizeFieldPath(m[1]) + "]"
	})
}

func rewriteDifyValue(v any, startSrcID string, idMap map[string]difyNodeRef) any {
	switch t := v.(type) {
	case string:
		return rewriteDifyTemplates(t, startSrcID, idMap)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = rewriteDifyValue(val, startSrcID, idMap)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = rewriteDifyValue(val, startSrcID, idMap)
		}
		return out
	default:
		return v
	}
}

// ---------------------------------------------------------------------------
// Real n8n Workflow Parser (JSON)
// ---------------------------------------------------------------------------

func parseN8nWorkflow(doc map[string]any) (*irGraph, error) {
	rawNodes := asSlice(doc["nodes"])
	if len(rawNodes) == 0 {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "n8n workflow contains no nodes[]")
	}
	if len(rawNodes) > 128 {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "n8n workflow exceeds 128 source nodes")
	}
	rawConns := asMap(doc["connections"])

	title := sanitizeText(firstNonEmpty(asString(doc["name"]), "Imported n8n Workflow"), 120)
	g := &irGraph{
		Title:       title,
		Description: sanitizeText("Converted from n8n workflow export.", 1000),
	}

	type n8nRawNode struct {
		id         string
		name       string
		nodeType   string
		pos        *WFNodePosition
		parameters map[string]any
	}
	activeNodes := make([]n8nRawNode, 0, len(rawNodes))
	byName := make(map[string]n8nRawNode, len(rawNodes))

	for idx, item := range rawNodes {
		nm := asMap(item)
		if nm == nil {
			continue
		}
		nodeType := strings.TrimSpace(asString(nm["type"]))
		nodeName := strings.TrimSpace(firstNonEmpty(asString(nm["name"]), fmt.Sprintf("Node %d", idx+1)))
		nodeID := strings.TrimSpace(firstNonEmpty(asString(nm["id"]), nodeName))

		if strings.EqualFold(nodeType, "n8n-nodes-base.stickyNote") {
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "STICKY_NOTE_SKIPPED",
				SourceNodeID: nodeID,
				Message:      fmt.Sprintf("Skipped non-executable n8n stickyNote %q.", nodeName),
				Remediation:  "No action required; visual notes are omitted from executable definitions.",
			})
			continue
		}
		if asBool(nm["disabled"]) {
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "DISABLED_NODE_SKIPPED",
				SourceNodeID: nodeID,
				Message:      fmt.Sprintf("Skipped disabled n8n node %q (%s).", nodeName, nodeType),
				Remediation:  "Re-enable in n8n and re-export if this step is required.",
			})
			continue
		}
		if _, dup := byName[nodeName]; dup {
			return nil, sdk.NewToolError("GRAPH_INTEGRITY", fmt.Sprintf("duplicate n8n node name %q", nodeName))
		}
		params := asMap(nm["parameters"])
		if params == nil {
			params = map[string]any{}
		}
		rn := n8nRawNode{
			id:         nodeID,
			name:       nodeName,
			nodeType:   nodeType,
			pos:        parseArrayPosition(nm["position"]),
			parameters: params,
		}
		activeNodes = append(activeNodes, rn)
		byName[nodeName] = rn
	}
	if len(activeNodes) == 0 {
		return nil, sdk.NewToolError(sdk.CodeInvalidInput, "n8n workflow has no active executable nodes")
	}
	g.SourceNodeCount = len(activeNodes)

	usedIDs := make(map[string]bool)
	idByName := make(map[string]string, len(activeNodes))
	hasStart := false
	for _, rn := range activeNodes {
		preferred := rn.name
		if isN8nTriggerType(rn.nodeType) && !hasStart {
			preferred = "start"
			hasStart = true
			g.StartSourceID = rn.name
		}
		idByName[rn.name] = allocateNodeID(preferred, rn.id, usedIDs)
	}

	scopes := make(map[string]*n8nExpressionScope, len(activeNodes))
	for _, rn := range activeNodes {
		wfID := idByName[rn.name]
		label := sanitizeText(rn.name, 120)
		lowerType := strings.ToLower(rn.nodeType)
		scope := &n8nExpressionScope{ids: idByName}
		scopes[wfID] = scope

		switch {
		case isN8nTriggerType(rn.nodeType) && wfID == "start":
			g.MappedCount++
			if strings.Contains(lowerType, "webhook") {
				g.InputSchema = append(g.InputSchema, WFInputField{
					Name:        "payload",
					Label:       "Webhook Payload",
					Type:        "object",
					Required:    false,
					Description: sanitizeText("Mapped from n8n webhook path: "+asString(rn.parameters["path"]), 500),
				})
			} else if strings.Contains(lowerType, "schedule") || strings.Contains(lowerType, "cron") {
				g.Warnings = append(g.Warnings, conversionWarning{
					Code:         "SCHEDULE_TRIGGER_NOTE",
					SourceNodeID: rn.id,
					Message:      fmt.Sprintf("n8n schedule trigger %q mapped to workflow start node.", rn.name),
					Remediation:  "Configure the corresponding Cron schedule on the Aboard workflow definition after import.",
				})
			}
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "start",
					Position: rn.pos,
				},
			})

		case lowerType == "n8n-nodes-base.if" || lowerType == "n8n-nodes-base.switch":
			groups, issue := parseN8nBranchSpecs(lowerType, rn.parameters, idByName)
			g.addConditionNode(&irNode{
				SourceID: rn.id, SourceName: label, SourceType: rn.nodeType,
				Node:            WFNode{ID: wfID, Label: label, Kind: "branch", Position: rn.pos},
				ConditionGroups: groups,
			}, issue)

		case lowerType == "n8n-nodes-base.splitinbatches" || lowerType == "n8n-nodes-base.itemlists":
			g.RewrittenCount++
			maxIter := clampInt(asInt(rn.parameters["batchSize"], 20), 1, dsl.MaxForeachIterations)
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "foreach",
					Position: rn.pos,
					Foreach: &WFForeachConfig{
						Items:          "{{input.items}}",
						ItemVar:        "item",
						MaxIterations:  maxIter,
						MaxConcurrency: 1,
						Call: WFCallConfig{
							Capability: "tool.v2",
							Action:     "batch.process-item",
							TimeoutMS:  15000,
							Inputs:     map[string]any{"item": "{{item}}"},
						},
					},
				},
			})
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "FOREACH_BODY_REVIEW",
				SourceNodeID: rn.id,
				Message:      fmt.Sprintf("n8n %s %q mapped to bounded foreach (maxIterations=%d).", rn.nodeType, rn.name, maxIter),
				Remediation:  "Bind the concrete item-processing capability inside foreach.call.",
			})

		case isN8nKnowledgeType(lowerType):
			g.MappedCount++
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "knowledge.retrieval",
						Action:     "search",
						TimeoutMS:  15000,
						Inputs: map[string]any{
							"query": scope.rewrite(firstNonEmpty(asString(rn.parameters["prompt"]), asString(rn.parameters["query"]), "{{input.query}}")),
							"topK":  clampInt(asInt(rn.parameters["topK"], 5), 1, 50),
						},
					},
				},
			})

		case isN8nAgentType(lowerType):
			g.MappedCount++
			prompt := scope.rewrite(firstNonEmpty(asString(rn.parameters["text"]), asString(rn.parameters["prompt"]), "Complete workflow task."))
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "agent.run",
						Action:     "run",
						TimeoutMS:  60000,
						Inputs: map[string]any{
							"prompt": sanitizeText(prompt, 8000),
							"stream": true,
						},
					},
				},
			})

		case isN8nMCPType(lowerType):
			g.MappedCount++
			actionName := firstNonEmpty(asString(rn.parameters["toolName"]), asString(rn.parameters["operation"]), "mcp.invoke")
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "mcp.tool",
						Action:     sanitizeText(actionName, 256),
						TimeoutMS:  30000,
						Inputs:     scope.params(rn.parameters),
					},
				},
			})

		case isN8nNotificationType(lowerType):
			g.MappedCount++
			msg := scope.rewrite(firstNonEmpty(asString(rn.parameters["text"]), asString(rn.parameters["message"]), asString(rn.parameters["subject"]), rn.name))
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "notification.send",
						Action:     "send",
						TimeoutMS:  15000,
						Inputs: map[string]any{
							"title":   label,
							"summary": sanitizeText(msg, 1000),
						},
					},
				},
			})

		case lowerType == "n8n-nodes-base.wait" || lowerType == "n8n-nodes-base.sendandwait" || lowerType == "n8n-nodes-base.humanapproval":
			g.MappedCount++
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "approval",
					Position: rn.pos,
					Approval: &WFApprovalConfig{
						Title:        sanitizeText(rn.name, 160),
						Instructions: sanitizeText(scope.rewrite(firstNonEmpty(asString(rn.parameters["message"]), "请人工审批后继续执行。")), 2000),
						AllowEdits:   true,
						TTLSeconds:   86400,
					},
				},
			})

		case lowerType == "n8n-nodes-base.notion" || lowerType == "n8n-nodes-base.googledocs" || lowerType == "n8n-nodes-base.airtable":
			g.RewrittenCount++
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "propose",
					Position: rn.pos,
					Propose: &WFProposeConfig{
						TargetKind: "resource_create",
						Summary:    sanitizeText("Write proposal from "+rn.name, 256),
						TTLSeconds: 86400,
						Payload: map[string]any{
							"title":  label,
							"source": rn.nodeType,
						},
					},
				},
			})
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "WRITE_CONVERTED_TO_PROPOSE",
				SourceNodeID: rn.id,
				Message:      fmt.Sprintf("n8n external write node %q (%s) mapped to explicit propose candidate.", rn.name, rn.nodeType),
				Remediation:  "Review proposal targetKind and payload fields to ensure explicit human confirmation.",
			})

		case lowerType == "n8n-nodes-base.respondtowebhook":
			g.MappedCount++
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "end",
					Position: rn.pos,
					End: &WFEndConfig{
						Outputs: map[string]any{
							"response": sanitizeText(scope.rewrite(firstNonEmpty(asString(rn.parameters["responseBody"]), "{{input.payload}}")), 4000),
						},
					},
				},
			})

		case lowerType == "n8n-nodes-base.httprequest" || lowerType == "n8n-nodes-base.set" ||
			lowerType == "n8n-nodes-base.merge" || lowerType == "n8n-nodes-base.noop" ||
			lowerType == "n8n-nodes-base.filter" || lowerType == "n8n-nodes-base.aggregate" ||
			lowerType == "n8n-nodes-base.summarize":
			g.RewrittenCount++
			actionName := "tool." + strings.TrimPrefix(lowerType, "n8n-nodes-base.")
			inputs := scope.params(rn.parameters)
			if lowerType == "n8n-nodes-base.httprequest" {
				actionName = "http.governed-request"
				g.Warnings = append(g.Warnings, conversionWarning{
					Code:         "GOVERNED_EGRESS_REWRITE",
					SourceNodeID: rn.id,
					Message:      fmt.Sprintf("n8n httpRequest %q mapped to tool.v2 governed egress (credentials stripped).", rn.name),
					Remediation:  "Bind a workspace-approved tool.v2 plugin or MCP tool and manage credentials in Aboard Host.",
				})
			}
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    label,
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "tool.v2",
						Action:     sanitizeText(actionName, 256),
						TimeoutMS:  15000,
						Inputs:     inputs,
					},
				},
			})

		default:
			reason, remediation := classifyUnsupportedN8nNode(rn.nodeType)
			g.Unsupported = append(g.Unsupported, unsupportedNodeReport{
				SourceNodeID: rn.id,
				SourceName:   rn.name,
				SourceType:   rn.nodeType,
				Reason:       reason,
				Remediation:  remediation,
			})
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "UNSUPPORTED_NODE",
				SourceNodeID: rn.id,
				Message:      fmt.Sprintf("n8n node %q (%s): %s", rn.name, rn.nodeType, reason),
				Remediation:  remediation,
			})
			g.Nodes = append(g.Nodes, &irNode{
				SourceID:   rn.id,
				SourceName: rn.name,
				SourceType: rn.nodeType,
				Node: WFNode{
					ID:       wfID,
					Label:    sanitizeText("[待替换] "+rn.name, 120),
					Kind:     "call",
					Position: rn.pos,
					Call: &WFCallConfig{
						Capability: "tool.v2",
						Action:     sanitizeText("migration.rewrite-required."+sanitizeFieldName(rn.nodeType, "node"), 256),
						TimeoutMS:  15000,
						Inputs: map[string]any{
							"sourceNodeId":   rn.id,
							"sourceNodeName": rn.name,
							"sourceNodeType": rn.nodeType,
						},
					},
				},
			})
		}
	}

	// Parse n8n connections{sourceName: {main: [[{node, type, index}]]}}.
	connKeys := make([]string, 0, len(rawConns))
	for k := range rawConns {
		connKeys = append(connKeys, k)
	}
	slices.Sort(connKeys)
	for _, srcName := range connKeys {
		srcID, ok := idByName[srcName]
		if !ok {
			continue // skipped stickyNote or disabled source
		}
		connObj := asMap(rawConns[srcName])
		if connObj == nil {
			continue
		}
		mainOutputs := asSlice(connObj["main"])
		for outIdx, branchVal := range mainOutputs {
			targets := asSlice(branchVal)
			handle := strconv.Itoa(outIdx)
			for _, tItem := range targets {
				tm := asMap(tItem)
				if tm == nil {
					continue
				}
				dstName := strings.TrimSpace(asString(tm["node"]))
				if dstName == "" {
					continue
				}
				dstID, exists := idByName[dstName]
				if !exists {
					return nil, sdk.NewToolError("GRAPH_INTEGRITY", fmt.Sprintf("n8n connection references unknown or disabled target node %q -> %q", srcName, dstName))
				}
				if srcID == dstID {
					return nil, sdk.NewToolError("GRAPH_CYCLE", fmt.Sprintf("n8n workflow contains self-loop on %q", srcName))
				}
				g.Edges = append(g.Edges, irEdge{
					From:   srcID,
					To:     dstID,
					Handle: handle,
				})
			}
		}
	}

	if err := detectCyclesIR(g.Nodes, g.Edges); err != nil {
		return nil, err
	}
	// The current item is the webhook payload only for a direct successor
	// of that trigger. Never substitute the original payload after processing.
	incoming := computeIncoming(g.Edges)
	webhook := strings.Contains(strings.ToLower(byName[g.StartSourceID].nodeType), "webhook")
	for _, n := range g.Nodes {
		scope := scopes[n.Node.ID]
		parents := incoming[n.Node.ID]
		if scope.invalid || (scope.webhook && !webhook) ||
			(scope.current && (!webhook || len(parents) != 1 || parents[0].From != "start")) {
			g.blockMigration(n, "UNSUPPORTED_EXPRESSION", "The current item or expression cannot be mapped to a verified workflow value.",
				"Use a direct webhook field or an explicit upstream node reference without a JavaScript expression.")
		}
	}
	return g, nil
}

func isN8nTriggerType(nodeType string) bool {
	low := strings.ToLower(nodeType)
	return strings.Contains(low, "trigger") ||
		low == "n8n-nodes-base.webhook" ||
		low == "n8n-nodes-base.cron"
}

func isN8nKnowledgeType(low string) bool {
	return strings.Contains(low, "vectorstore") || strings.Contains(low, "retriever")
}

func isN8nAgentType(low string) bool {
	return strings.Contains(low, "langchain.agent") ||
		strings.Contains(low, "chainllm") ||
		strings.Contains(low, "lmchat") ||
		strings.HasSuffix(low, ".openai")
}

func isN8nMCPType(low string) bool {
	return strings.Contains(low, "mcpclient") || strings.Contains(low, ".mcp")
}

func isN8nNotificationType(low string) bool {
	for _, token := range []string{
		".slack", ".emailsend", ".gmail", ".telegram", ".discord",
		".feishu", ".lark", ".microsoftteams", ".mattermost",
	} {
		if strings.HasSuffix(low, token) {
			return true
		}
	}
	return false
}

func isNotificationHint(s string) bool {
	low := strings.ToLower(s)
	for _, k := range []string{"slack", "email", "feishu", "lark", "webhook_notify", "notify", "dingtalk"} {
		if strings.Contains(low, k) {
			return true
		}
	}
	return false
}

func classifyUnsupportedN8nNode(nodeType string) (string, string) {
	low := strings.ToLower(nodeType)
	switch {
	case strings.HasSuffix(low, ".executecommand"), strings.HasSuffix(low, ".ssh"):
		return fmt.Sprintf("Host shell/SSH execution (%s) is forbidden in governed Aboard workflows.", nodeType),
			"Replace shell execution with a sandboxed, signed aboard.tool/2 plugin action or audited MCP tool."
	case strings.HasSuffix(low, ".code"), strings.HasSuffix(low, ".function"), strings.HasSuffix(low, ".functionitem"), strings.HasSuffix(low, ".eval"):
		return fmt.Sprintf("Arbitrary inline JavaScript/Python scripting (%s) is forbidden in governed Aboard workflows.", nodeType),
			"Extract deterministic logic into a signed aboard.tool/2 plugin action with strict JSON schema."
	case strings.HasSuffix(low, ".readwritefile"), strings.HasSuffix(low, ".localfiletrigger"):
		return fmt.Sprintf("Direct host filesystem access (%s) violates workspace storage boundaries.", nodeType),
			"Use workspace Knowledge ingestion or Host-mediated plugin file storage with explicit workspace approval."
	default:
		return fmt.Sprintf("n8n node type %q has no built-in governed Aboard mapping.", nodeType),
			fmt.Sprintf("Bind a signed aboard.tool/2 plugin or workspace MCP tool to implement %s.", nodeType)
	}
}

type n8nExpressionScope struct {
	ids                       map[string]string
	current, webhook, invalid bool
}

func (scope *n8nExpressionScope) rewrite(raw string) string {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "=")
	return n8nExprWrap.ReplaceAllStringFunc(s, func(match string) string {
		expr := strings.TrimSpace(n8nExprWrap.FindStringSubmatch(match)[1])
		root, field := "", ""
		if m := n8nNodeRefRe.FindStringSubmatch(expr); len(m) == 3 && m[0] == expr {
			root, field = scope.ids[m[1]], m[2]
			if root == "start" {
				scope.webhook = true
				root = "input.payload"
			}
		} else if m := n8nJSONRefRe.FindStringSubmatch(expr); len(m) == 2 && m[0] == expr {
			scope.current = true
			root, field = "input.payload", m[1]
		} else if m := wfTemplateVarRe.FindStringSubmatch(match); len(m) == 2 && m[0] == match {
			return "{{" + m[1] + "}}"
		}
		if root == "" || (field != "" && sanitizeFieldPath(field) != field) {
			scope.invalid = true
			return ""
		}
		if field != "" {
			root += "." + field
		}
		return "{{" + root + "}}"
	})
}

func (scope *n8nExpressionScope) params(params map[string]any) map[string]any {
	out := make(map[string]any)
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		switch v := params[k].(type) {
		case string:
			out[k] = sanitizeText(scope.rewrite(v), 2000)
		case bool, json.Number, float64, int:
			out[k] = v
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Cycle Detection, Parallel Fan-Out Folding & Workflow/2 DAG Normalization
// ---------------------------------------------------------------------------

func detectCyclesIR(nodes []*irNode, edges []irEdge) error {
	nodeIDs := make(map[string]bool, len(nodes))
	inDeg := make(map[string]int, len(nodes))
	out := make(map[string][]string, len(nodes))
	for _, n := range nodes {
		nodeIDs[n.Node.ID] = true
		inDeg[n.Node.ID] = 0
	}
	seenEdge := map[[2]string]bool{}
	for _, e := range edges {
		if !nodeIDs[e.From] || !nodeIDs[e.To] {
			continue
		}
		if e.From == e.To {
			return sdk.NewToolError("GRAPH_CYCLE", fmt.Sprintf("self-loop detected on node %q", e.From))
		}
		pair := [2]string{e.From, e.To}
		if seenEdge[pair] {
			continue
		}
		seenEdge[pair] = true
		out[e.From] = append(out[e.From], e.To)
		inDeg[e.To]++
	}
	queue := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if inDeg[n.Node.ID] == 0 {
			queue = append(queue, n.Node.ID)
		}
	}
	visited := 0
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		visited++
		for _, nxt := range out[curr] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				queue = append(queue, nxt)
			}
		}
	}
	if visited != len(nodes) {
		return sdk.NewToolError("GRAPH_CYCLE", "source workflow graph contains a cycle and cannot be converted into a DAG")
	}
	return nil
}

func buildValidWorkflowDefinition(g *irGraph, collapseParallel bool) (WFDefinition, int, error) {
	byID := make(map[string]*irNode, len(g.Nodes))
	usedIDs := make(map[string]bool, len(g.Nodes)+4)
	order := make([]string, 0, len(g.Nodes)+4)
	for _, n := range g.Nodes {
		byID[n.Node.ID] = n
		usedIDs[n.Node.ID] = true
		order = append(order, n.Node.ID)
	}

	// Deduplicate edges preserving first handle seen.
	edges := dedupeIREdges(g.Edges)

	// 1. Ensure unique start node with 0 incoming edges.
	var startID string
	for _, id := range order {
		if byID[id].Node.Kind == "start" {
			startID = id
			break
		}
	}
	inDeg := computeInDegree(order, edges)
	if startID == "" || inDeg[startID] > 0 {
		// Synthesize a clean root start node.
		if startID != "" && inDeg[startID] > 0 {
			byID[startID].Node.Kind = "call"
			byID[startID].Node.Call = &WFCallConfig{Capability: "tool.v2", Action: "workflow.entry-step", TimeoutMS: 15000}
		}
		newStartID := allocateNodeID("start", "start", usedIDs)
		startNode := &irNode{
			SourceID:   "synthetic_start",
			SourceName: "Start",
			SourceType: "synthetic",
			Node: WFNode{
				ID:       newStartID,
				Label:    "工作流输入",
				Kind:     "start",
				Position: &WFNodePosition{X: 80, Y: 220},
			},
		}
		byID[newStartID] = startNode
		order = append([]string{newStartID}, order...)
		roots := make([]string, 0)
		for _, id := range order[1:] {
			if inDeg[id] == 0 {
				roots = append(roots, id)
			}
		}
		if len(roots) == 0 && len(order) > 1 {
			roots = []string{order[1]}
		}
		for _, r := range roots {
			edges = append(edges, irEdge{From: newStartID, To: r})
		}
		startID = newStartID
	}

	// 2. Fold non-branch fan-out of 2..8 call nodes into Aboard parallel nodes!
	parallelCount := 0
	remappedRefs := make(map[string]string) // oldNodeID -> "parallelID.branchKey"
	if collapseParallel {
		edges, order, parallelCount = foldParallelFanOuts(byID, &order, edges, usedIDs, remappedRefs, g)
	}

	// 3. Ensure every sink (except existing end nodes) terminates at an end node.
	edges = dedupeIREdges(edges)
	outMap := computeOutgoing(edges)
	var existingEndID string
	for _, id := range order {
		if byID[id].Node.Kind == "end" {
			existingEndID = id
			break
		}
	}
	// End nodes must have 0 outgoing edges.
	filteredEdges := make([]irEdge, 0, len(edges))
	for _, e := range edges {
		if byID[e.From].Node.Kind == "end" {
			continue
		}
		filteredEdges = append(filteredEdges, e)
	}
	edges = filteredEdges
	outMap = computeOutgoing(edges)

	needEndSinks := make([]string, 0)
	for _, id := range order {
		if byID[id].Node.Kind == "end" {
			continue
		}
		if len(outMap[id]) == 0 {
			needEndSinks = append(needEndSinks, id)
		}
	}
	if existingEndID == "" || len(needEndSinks) > 0 {
		endID := existingEndID
		if endID == "" {
			endID = allocateNodeID("end", "end", usedIDs)
			endNode := &irNode{
				SourceID:   "synthetic_end",
				SourceName: "End",
				SourceType: "synthetic",
				Node: WFNode{
					ID:       endID,
					Label:    "流程结束",
					Kind:     "end",
					Position: &WFNodePosition{X: 1200, Y: 220},
				},
			}
			byID[endID] = endNode
			order = append(order, endID)
		}
		for _, sink := range needEndSinks {
			edges = append(edges, irEdge{From: sink, To: endID})
		}
	}
	edges = dedupeIREdges(edges)

	// 4. Enforce branch configs and non-branch single-outgoing-edge invariant.
	outMap = computeOutgoing(edges)
	finalEdges := make([]irEdge, 0, len(edges))
	for _, id := range order {
		n := byID[id]
		outs := outMap[id]
		switch n.Node.Kind {
		case "end":
			// 0 outgoing edges.
		case "branch":
			bCfg, bEdges := finalizeBranchNode(n, outs, byID, order)
			n.Node.Branch = bCfg
			finalEdges = append(finalEdges, bEdges...)
		case "approval":
			if len(outs) > 0 {
				finalEdges = append(finalEdges, outs...)
				// If a second edge has a "reject"/"false" handle, wire OnRejectNodeID.
				for _, e := range outs {
					lowH := strings.ToLower(e.Handle)
					if lowH == "reject" || lowH == "false" || lowH == "1" {
						if n.Node.Approval != nil && n.Node.Approval.OnRejectNodeID == "" {
							n.Node.Approval.OnRejectNodeID = e.To
						}
					}
				}
			}
		default:
			if len(outs) == 1 {
				finalEdges = append(finalEdges, outs[0])
			} else if len(outs) > 1 {
				g.blockMigration(n, "UNSUPPORTED_FAN_OUT",
					"Multiple outgoing paths cannot be represented as independent parallel calls.",
					"Preserve every path by splitting the graph into explicit branches or independent calls with a common successor.")
				return WFDefinition{}, 0, nil
			}
		}
	}
	finalEdges = dedupeIREdges(finalEdges)

	// A disconnected node can carry business effects. Never silently prune it.
	reachable := computeReachable(startID, finalEdges)
	for _, id := range order {
		if !reachable[id] {
			g.blockMigration(byID[id], "UNREACHABLE_NODE", "Node has no reachable path from the workflow start.",
				"Connect this node to the intended path or explicitly remove it at the source.")
		}
	}
	if g.InvalidRouting {
		return WFDefinition{}, 0, nil
	}
	keptOrder := order
	wfEdges := make([]WFEdge, 0, len(finalEdges))
	for _, e := range finalEdges {
		if !reachable[e.From] || !reachable[e.To] {
			continue
		}
		wfEdges = append(wfEdges, WFEdge{
			From:         e.From,
			To:           e.To,
			Label:        e.Label,
			BranchRuleID: e.BranchRuleID,
		})
	}

	// Ensure no non-end node became a sink after pruning.
	wfOut := make(map[string]int, len(keptOrder))
	var fallbackEndID string
	for _, id := range keptOrder {
		if byID[id].Node.Kind == "end" && fallbackEndID == "" {
			fallbackEndID = id
		}
	}
	for _, e := range wfEdges {
		wfOut[e.From]++
	}
	if fallbackEndID == "" {
		fallbackEndID = allocateNodeID("end", "end", usedIDs)
		byID[fallbackEndID] = &irNode{
			SourceID: "synthetic_end",
			Node:     WFNode{ID: fallbackEndID, Label: "流程结束", Kind: "end", Position: &WFNodePosition{X: 1200, Y: 220}},
		}
		keptOrder = append(keptOrder, fallbackEndID)
	}
	for _, id := range keptOrder {
		if byID[id].Node.Kind != "end" && wfOut[id] == 0 {
			wfEdges = append(wfEdges, WFEdge{From: id, To: fallbackEndID})
			wfOut[id]++
		}
	}

	// 6. Rewrite folded parallel references and guarantee strict ancestor-only {{...}} references!
	incoming := make(map[string][]string, len(keptOrder))
	for _, e := range wfEdges {
		incoming[e.To] = append(incoming[e.To], e.From)
	}
	ancCache := make(map[string]map[string]bool, len(keptOrder))
	var getAnc func(string) map[string]bool
	getAnc = func(id string) map[string]bool {
		if m, ok := ancCache[id]; ok {
			return m
		}
		m := map[string]bool{}
		for _, p := range incoming[id] {
			m[p] = true
			for a := range getAnc(p) {
				m[a] = true
			}
		}
		ancCache[id] = m
		return m
	}

	g.checkBindings(reachable, remappedRefs)
	wfNodes := make([]WFNode, 0, len(keptOrder))
	for _, id := range keptOrder {
		node := byID[id].Node
		anc := getAnc(id)
		sanitizeNodeTemplateRefs(&node, anc, remappedRefs)
		wfNodes = append(wfNodes, node)
	}

	if len(wfNodes) > dsl.MaxNodes {
		return WFDefinition{}, parallelCount, sdk.NewToolError(sdk.CodeInvalidInput, fmt.Sprintf("converted workflow has %d nodes, exceeding workflow/2 limit of %d", len(wfNodes), dsl.MaxNodes))
	}
	if len(wfEdges) > dsl.MaxEdges {
		return WFDefinition{}, parallelCount, sdk.NewToolError(sdk.CodeInvalidInput, fmt.Sprintf("converted workflow has %d edges, exceeding workflow/2 limit of %d", len(wfEdges), dsl.MaxEdges))
	}

	return WFDefinition{
		SchemaVersion: dsl.Workflow2SchemaVersion,
		Title:         sanitizeText(g.Title, 120),
		Description:   sanitizeText(g.Description, 1000),
		InputSchema:   g.InputSchema,
		Nodes:         wfNodes,
		Edges:         wfEdges,
	}, parallelCount, nil
}

func foldParallelFanOuts(
	byID map[string]*irNode,
	order *[]string,
	edges []irEdge,
	usedIDs map[string]bool,
	remappedRefs map[string]string,
	g *irGraph,
) ([]irEdge, []string, int) {
	parallelCount := 0
	for {
		outMap := computeOutgoing(edges)
		inMap := computeIncoming(edges)
		folded := false

		for _, parentID := range *order {
			parent := byID[parentID]
			if parent == nil || parent.Node.Kind == "branch" || parent.Node.Kind == "approval" || parent.Node.Kind == "end" {
				continue
			}
			outs := outMap[parentID]
			if len(outs) < 2 || len(outs) > dsl.MaxParallelBranches {
				continue
			}

			// Verify all fan-out targets are single-parent call nodes sharing a common
			// single join successor (or all having 0 outgoing edges).
			candidates := make([]*irNode, 0, len(outs))
			joinTarget := ""
			joinSet := false
			ok := true
			for _, e := range outs {
				child := byID[e.To]
				if child == nil || child.Node.Kind != "call" || child.Node.Call == nil {
					ok = false
					break
				}
				if len(inMap[child.Node.ID]) != 1 {
					ok = false
					break
				}
				cOuts := outMap[child.Node.ID]
				if len(cOuts) > 1 {
					ok = false
					break
				}
				nextID := ""
				if len(cOuts) == 1 {
					nextID = cOuts[0].To
				}
				if !joinSet {
					joinTarget = nextID
					joinSet = true
				} else if joinTarget != nextID {
					ok = false
					break
				}
				candidates = append(candidates, child)
			}
			if !ok {
				continue
			}

			parallelID := allocateNodeID("parallel_"+parentID, "parallel", usedIDs)
			branches := make([]WFParallelBranch, 0, len(candidates))
			branchKeys := make(map[string]bool, len(candidates))
			foldedSet := make(map[string]bool, len(candidates))
			for _, child := range candidates {
				bk := allocateBranchKey(child.Node.ID, branchKeys)
				branches = append(branches, WFParallelBranch{
					Key:   bk,
					Label: child.Node.Label,
					Call:  *child.Node.Call,
				})
				foldedSet[child.Node.ID] = true
				remappedRefs[child.Node.ID] = parallelID + "." + bk
			}
			pNode := &irNode{
				SourceID:   "parallel:" + parent.SourceID,
				SourceName: "Parallel Fan-Out",
				SourceType: "parallel",
				Node: WFNode{
					ID:       parallelID,
					Label:    sanitizeText("并发执行 ("+strconv.Itoa(len(branches))+" 路)", 120),
					Kind:     "parallel",
					Position: candidates[0].Node.Position,
					Parallel: &WFParallelConfig{
						Branches:       branches,
						MaxConcurrency: min(len(branches), 4),
						OnError:        "fail",
					},
				},
			}
			byID[parallelID] = pNode
			parallelCount++

			// Rebuild order inserting parallelID where first folded candidate stood.
			newOrder := make([]string, 0, len(*order)-len(candidates)+1)
			inserted := false
			for _, id := range *order {
				if foldedSet[id] {
					if !inserted {
						newOrder = append(newOrder, parallelID)
						inserted = true
					}
					delete(byID, id)
					continue
				}
				newOrder = append(newOrder, id)
			}
			*order = newOrder

			// Rebuild edges replacing parent -> candidates -> joinTarget with parent -> parallelID -> joinTarget.
			newEdges := make([]irEdge, 0, len(edges))
			for _, e := range edges {
				if e.From == parentID && foldedSet[e.To] {
					continue
				}
				if foldedSet[e.From] {
					continue
				}
				newEdges = append(newEdges, e)
			}
			newEdges = append(newEdges, irEdge{From: parentID, To: parallelID})
			if joinTarget != "" {
				newEdges = append(newEdges, irEdge{From: parallelID, To: joinTarget})
			}
			edges = dedupeIREdges(newEdges)
			g.Warnings = append(g.Warnings, conversionWarning{
				Code:         "PARALLEL_FAN_OUT_FOLDED",
				SourceNodeID: parent.SourceID,
				Message:      fmt.Sprintf("Collapsed %d fan-out call nodes after %q into Aboard parallel node %q.", len(branches), parent.SourceName, parallelID),
				Remediation:  "Review parallel.onError and downstream references to branch outputs.",
			})
			folded = true
			break
		}
		if !folded {
			break
		}
	}
	return edges, *order, parallelCount
}

func finalizeBranchNode(n *irNode, outs []irEdge, byID map[string]*irNode, order []string) (*WFBranchConfig, []irEdge) {
	if len(outs) == 0 {
		// Fallback to any end node so branch stays valid.
		var target string
		for _, id := range order {
			if byID[id].Node.Kind == "end" {
				target = id
				break
			}
		}
		if target == "" {
			target = order[len(order)-1]
		}
		outs = []irEdge{{From: n.Node.ID, To: target, Handle: "default"}}
	}

	byHandle := make(map[string]irEdge, len(outs))
	for _, e := range outs {
		if e.Handle != "" {
			byHandle[e.Handle] = e
		}
	}

	rules := make([]WFBranchRule, 0, len(n.BranchMeta))
	usedRuleIDs := make(map[string]bool)
	emittedEdges := make([]irEdge, 0, len(outs))
	emittedTargets := make(map[string]bool)
	var defaultTarget string

	for _, spec := range n.BranchMeta {
		if spec.IsDefault {
			if e, ok := byHandle[spec.Handle]; ok {
				defaultTarget = e.To
			}
			continue
		}
		if len(rules) >= 16 {
			break
		}
		var targetEdge irEdge
		if e, ok := byHandle[spec.Handle]; ok {
			targetEdge = e
		} else {
			targetEdge = outs[0]
		}
		rid := allocateNodeID(spec.RuleID, "rule", usedRuleIDs)
		rules = append(rules, WFBranchRule{
			ID:           rid,
			Label:        spec.Label,
			Condition:    spec.Condition,
			TargetNodeID: targetEdge.To,
		})
		if !emittedTargets[targetEdge.To] {
			emittedTargets[targetEdge.To] = true
			emittedEdges = append(emittedEdges, irEdge{
				From:         n.Node.ID,
				To:           targetEdge.To,
				Label:        spec.Label,
				BranchRuleID: rid,
			})
		}
	}

	if len(rules) == 0 {
		rules = append(rules, WFBranchRule{
			ID:           "rule_1",
			Label:        "match",
			Condition:    WFCondition{Left: "{{input.query}}", Op: "not_empty"},
			TargetNodeID: outs[0].To,
		})
		if !emittedTargets[outs[0].To] {
			emittedTargets[outs[0].To] = true
			emittedEdges = append(emittedEdges, irEdge{From: n.Node.ID, To: outs[0].To, BranchRuleID: "rule_1"})
		}
	}
	if defaultTarget == "" {
		// Prefer an outgoing edge not already used as the first rule target.
		for _, e := range outs {
			if !emittedTargets[e.To] {
				defaultTarget = e.To
				break
			}
		}
		if defaultTarget == "" {
			defaultTarget = outs[len(outs)-1].To
		}
	}
	if !emittedTargets[defaultTarget] {
		emittedTargets[defaultTarget] = true
		emittedEdges = append(emittedEdges, irEdge{From: n.Node.ID, To: defaultTarget, Label: "default"})
	}
	return &WFBranchConfig{
		Rules:               rules,
		DefaultTargetNodeID: defaultTarget,
	}, emittedEdges
}

func sanitizeNodeTemplateRefs(n *WFNode, ancestors map[string]bool, remapped map[string]string) {
	allowed := func(root string, extra ...string) bool {
		if root == "input" || ancestors[root] {
			return true
		}
		for _, e := range extra {
			if root == e {
				return true
			}
		}
		return false
	}
	rewriteVal := func(v any, extra ...string) any {
		return rewriteTemplateValue(v, remapped, func(root string) bool {
			return allowed(root, extra...)
		})
	}
	switch n.Kind {
	case "branch":
		if n.Branch != nil {
			for i := range n.Branch.Rules {
				n.Branch.Rules[i].Condition.Left = rewriteVal(n.Branch.Rules[i].Condition.Left)
				n.Branch.Rules[i].Condition.Right = rewriteVal(n.Branch.Rules[i].Condition.Right)
			}
		}
	case "call":
		if n.Call != nil && n.Call.Inputs != nil {
			n.Call.Inputs = rewriteVal(n.Call.Inputs).(map[string]any)
		}
	case "parallel":
		if n.Parallel != nil {
			for i := range n.Parallel.Branches {
				if n.Parallel.Branches[i].Call.Inputs != nil {
					n.Parallel.Branches[i].Call.Inputs = rewriteVal(n.Parallel.Branches[i].Call.Inputs).(map[string]any)
				}
			}
		}
	case "foreach":
		if n.Foreach != nil {
			n.Foreach.Items = rewriteVal(n.Foreach.Items)
			itemVar := n.Foreach.ItemVar
			if itemVar == "" {
				itemVar = "item"
			}
			if n.Foreach.Call.Inputs != nil {
				n.Foreach.Call.Inputs = rewriteVal(n.Foreach.Call.Inputs, "index", itemVar).(map[string]any)
			}
		}
	case "approval":
		if n.Approval != nil {
			n.Approval.Title = rewriteVal(n.Approval.Title).(string)
			n.Approval.Instructions = rewriteVal(n.Approval.Instructions).(string)
			if n.Approval.Payload != nil {
				n.Approval.Payload = rewriteVal(n.Approval.Payload).(map[string]any)
			}
		}
	case "propose":
		if n.Propose != nil {
			if n.Propose.TargetRef != nil {
				n.Propose.TargetRef = rewriteVal(n.Propose.TargetRef).(map[string]any)
			}
			if n.Propose.Payload != nil {
				n.Propose.Payload = rewriteVal(n.Propose.Payload).(map[string]any)
			}
			n.Propose.Summary = rewriteVal(n.Propose.Summary).(string)
		}
	case "end":
		if n.End != nil && n.End.Outputs != nil {
			n.End.Outputs = rewriteVal(n.End.Outputs).(map[string]any)
		}
	}
}

func rewriteTemplateValue(v any, remapped map[string]string, isAllowed func(root string) bool) any {
	switch t := v.(type) {
	case string:
		return wfTemplateVarRe.ReplaceAllStringFunc(t, func(match string) string {
			m := wfTemplateVarRe.FindStringSubmatch(match)
			if len(m) < 2 {
				return ""
			}
			ref := strings.TrimSpace(m[1])
			root, rest, hasRest := strings.Cut(ref, ".")
			if mappedPrefix, ok := remapped[root]; ok {
				if hasRest {
					ref = mappedPrefix + "." + rest
				} else {
					ref = mappedPrefix
				}
				root = strings.SplitN(ref, ".", 2)[0]
			}
			if isAllowed(root) {
				return "{{" + ref + "}}"
			}
			return "[ref:" + ref + "]"
		})
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = rewriteTemplateValue(val, remapped, isAllowed)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = rewriteTemplateValue(val, remapped, isAllowed)
		}
		return out
	default:
		return v
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func dedupeIREdges(edges []irEdge) []irEdge {
	seen := make(map[[2]string]bool, len(edges))
	out := make([]irEdge, 0, len(edges))
	for _, e := range edges {
		if e.From == "" || e.To == "" || e.From == e.To {
			continue
		}
		pair := [2]string{e.From, e.To}
		if seen[pair] {
			continue
		}
		seen[pair] = true
		out = append(out, e)
	}
	return out
}

func computeInDegree(order []string, edges []irEdge) map[string]int {
	deg := make(map[string]int, len(order))
	for _, id := range order {
		deg[id] = 0
	}
	for _, e := range edges {
		deg[e.To]++
	}
	return deg
}

func computeOutgoing(edges []irEdge) map[string][]irEdge {
	m := make(map[string][]irEdge)
	for _, e := range edges {
		m[e.From] = append(m[e.From], e)
	}
	return m
}

func computeIncoming(edges []irEdge) map[string][]irEdge {
	m := make(map[string][]irEdge)
	for _, e := range edges {
		m[e.To] = append(m[e.To], e)
	}
	return m
}

func computeReachable(startID string, edges []irEdge) map[string]bool {
	out := computeOutgoing(edges)
	seen := map[string]bool{startID: true}
	q := []string{startID}
	for len(q) > 0 {
		curr := q[0]
		q = q[1:]
		for _, e := range out[curr] {
			if !seen[e.To] {
				seen[e.To] = true
				q = append(q, e.To)
			}
		}
	}
	return seen
}

func mapConditionOperator(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "eq", "equal", "equals", "is", "==":
		return "eq"
	case "ne", "notequals", "not equal", "not_equal", "is not", "is_not", "!=":
		return "ne"
	case "gt", "larger", "greater", ">":
		return "gt"
	case "gte", "larger_equal", "greater_equal", ">=":
		return "gte"
	case "lt", "smaller", "less", "<":
		return "lt"
	case "lte", "smaller_equal", "less_equal", "<=":
		return "lte"
	case "contains", "contain":
		return "contains"
	case "not contains", "not_contains", "notcontains":
		return "not_contains"
	case "starts_with", "start with", "starts with", "startswith":
		return "starts_with"
	case "empty", "is_empty", "isempty":
		return "is_empty"
	case "not empty", "not_empty", "notempty":
		return "not_empty"
	case "in":
		return "in"
	default:
		return ""
	}
}

func allocateNodeID(preferred, fallback string, used map[string]bool) string {
	base := sanitizeNodeIDToken(preferred)
	if base == "" {
		base = sanitizeNodeIDToken(fallback)
	}
	if base == "" {
		base = "node"
	}
	cand := base
	for i := 2; used[cand]; i++ {
		suffix := fmt.Sprintf("_%d", i)
		maxBase := 64 - len(suffix)
		trimmed := base
		if len(trimmed) > maxBase {
			trimmed = trimmed[:maxBase]
		}
		cand = trimmed + suffix
	}
	used[cand] = true
	return cand
}

func allocateBranchKey(preferred string, used map[string]bool) string {
	base := sanitizeNodeIDToken(preferred)
	if base == "" || base == "branches" || base == "branchKeys" {
		base = "branch"
	}
	cand := base
	for i := 2; used[cand] || cand == "branches" || cand == "branchKeys"; i++ {
		suffix := fmt.Sprintf("_%d", i)
		maxBase := 64 - len(suffix)
		trimmed := base
		if len(trimmed) > maxBase {
			trimmed = trimmed[:maxBase]
		}
		cand = trimmed + suffix
	}
	used[cand] = true
	return cand
}

func allocateSimpleID(s string) string {
	tok := sanitizeNodeIDToken(s)
	if tok == "" {
		return "rule_1"
	}
	return tok
}

func sanitizeNodeIDToken(raw string) string {
	var b strings.Builder
	prevSep := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevSep = false
		} else if r == '_' || r == '-' || r == ' ' || r == '.' || r == '/' {
			if b.Len() > 0 && !prevSep {
				b.WriteByte('_')
				prevSep = true
			}
		}
		if b.Len() >= 56 {
			break
		}
	}
	out := strings.Trim(b.String(), "_-")
	if out == "" {
		return ""
	}
	if !(out[0] >= 'a' && out[0] <= 'z') {
		out = "n_" + out
	}
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

func sanitizeFieldName(raw, fallback string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 60 {
			break
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		out = fallback
	}
	if !((out[0] >= 'a' && out[0] <= 'z') || (out[0] >= 'A' && out[0] <= 'Z')) {
		out = "f_" + out
	}
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

func sanitizeFieldPath(raw string) string {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		var b strings.Builder
		for _, r := range p {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
				b.WriteRune(r)
			}
		}
		if b.Len() > 0 {
			clean = append(clean, b.String())
		}
	}
	return strings.Join(clean, ".")
}

func sanitizeText(s string, maxRunes int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	runes := 0
	for _, r := range strings.TrimSpace(s) {
		if r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			continue
		}
		if runes >= maxRunes {
			break
		}
		b.WriteRune(r)
		runes++
	}
	return strings.TrimSpace(b.String())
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
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	default:
		return ""
	}
}

func asStringSlice(v any) []string {
	arr := asSlice(v)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s := strings.TrimSpace(asString(item)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asInt(v any, def int) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case json.Number:
		if iv, err := t.Int64(); err == nil {
			return int(iv)
		}
	case string:
		if iv, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return iv
		}
	}
	return def
}

func asFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	}
	return 0, false
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func parseXYPosition(v any) *WFNodePosition {
	m := asMap(v)
	if m == nil {
		return nil
	}
	x, okX := asFloat(m["x"])
	y, okY := asFloat(m["y"])
	if !okX || !okY {
		return nil
	}
	return &WFNodePosition{X: x, Y: y}
}

func parseArrayPosition(v any) *WFNodePosition {
	arr := asSlice(v)
	if len(arr) < 2 {
		return nil
	}
	x, okX := asFloat(arr[0])
	y, okY := asFloat(arr[1])
	if !okX || !okY {
		return nil
	}
	return &WFNodePosition{X: x, Y: y}
}

func offsetPosition(pos *WFNodePosition, dx, dy float64) *WFNodePosition {
	if pos == nil {
		return nil
	}
	return &WFNodePosition{X: pos.X + dx, Y: pos.Y + dy}
}
