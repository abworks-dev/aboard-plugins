package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/dsl"
)

// Each Dify case / n8n output is evaluated in order. A condition inside it
// either decides the case or continues with the next predicate.
type conditionGroup struct {
	handle string
	anyOf  bool
	terms  []WFCondition
}

func (g *conditionGroup) setJoin(join string) error {
	if len(g.terms) == 0 {
		return fmt.Errorf("output %q has no supported predicates", g.handle)
	}
	switch strings.ToLower(strings.TrimSpace(join)) {
	case "or":
		g.anyOf = true
	case "and":
	case "":
		if len(g.terms) > 1 {
			return fmt.Errorf("output %q has multiple predicates without a logical operator", g.handle)
		}
	default:
		return fmt.Errorf("output %q has unsupported logical operator %q", g.handle, sanitizeText(join, 40))
	}
	return nil
}

func predicate(left any, operator string, right any) (WFCondition, error) {
	op := mapConditionOperator(operator)
	switch op {
	case "":
		return WFCondition{}, fmt.Errorf("unsupported comparison operator %q", sanitizeText(operator, 40))
	case "is_empty", "not_empty":
		right = nil
	case "in":
		if asSlice(right) == nil {
			return WFCondition{}, fmt.Errorf("in requires an array operand")
		}
		for _, value := range asSlice(right) {
			if asMap(value) != nil || asSlice(value) != nil || strings.Contains(asString(value), "{{") {
				return WFCondition{}, fmt.Errorf("in requires literal values")
			}
		}
	default:
		if right == nil || asMap(right) != nil || asSlice(right) != nil {
			return WFCondition{}, fmt.Errorf("comparison requires a scalar right operand")
		}
	}
	return WFCondition{Left: left, Op: op, Right: right}, nil
}

func parseDifyIfElseBranches(data map[string]any, startID string, ids map[string]difyNodeRef) ([]conditionGroup, error) {
	cases := asSlice(data["cases"])
	if len(cases) == 0 {
		cases = []any{data}
	}
	groups := make([]conditionGroup, 0, len(cases))
	for i, item := range cases {
		c := asMap(item)
		handle := firstNonEmpty(asString(c["case_id"]), asString(c["id"]), fmt.Sprintf("case_%d", i+1))
		if len(asSlice(data["cases"])) == 0 {
			handle = "true"
		}
		group := conditionGroup{handle: handle}
		for j, v := range asSlice(c["conditions"]) {
			m := asMap(v)
			sel := asSlice(m["variable_selector"])
			left := difySelectorToTemplate(sel, startID, ids)
			if left == "" || len(sel) != 2 || sanitizeFieldPath(asString(sel[1])) != asString(sel[1]) ||
				m["sub_variable_condition"] != nil || strings.Contains(asString(m["value"]), "{{") {
				return nil, fmt.Errorf("case %d condition %d uses an unsupported selector or expression", i+1, j+1)
			}
			term, err := predicate(left, asString(m["comparison_operator"]), m["value"])
			if err != nil {
				return nil, fmt.Errorf("case %d condition %d: %w", i+1, j+1, err)
			}
			group.terms = append(group.terms, term)
		}
		if err := group.setJoin(asString(c["logical_operator"])); err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, nil
}

// The general-purpose string rewriter is deliberately permissive for labels.
// A predicate must match a whole supported reference, never a substring of JS.
func n8nOperand(v any, ids map[string]string) (any, error) {
	s, ok := v.(string)
	if !ok || (!strings.Contains(s, "{{") && !strings.HasPrefix(s, "=")) {
		if v == nil || asMap(v) != nil {
			return nil, fmt.Errorf("missing or structured operand")
		}
		return v, nil
	}
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "="))
	if m := n8nExprWrap.FindStringSubmatch(s); len(m) == 2 && m[0] == s {
		expr := strings.TrimSpace(m[1])
		root, field := "", ""
		if ref := n8nJSONRefRe.FindStringSubmatch(expr); len(ref) == 2 && ref[0] == expr {
			// $json denotes the current item. Its source is resolved after the
			// connection graph has been read, before emitting a workflow.
			root, field = "@current", ref[1]
		} else if ref := n8nNodeRefRe.FindStringSubmatch(expr); len(ref) == 3 && ref[0] == expr {
			root, field = ids[ref[1]], ref[2]
			if root == "start" {
				root = "input.payload"
			}
		}
		if root != "" && field != "" && sanitizeFieldPath(field) == field {
			return "{{" + root + "." + field + "}}", nil
		}
	}
	return nil, fmt.Errorf("unsupported n8n expression or reference")
}

func parseN8nBranchSpecs(kind string, params map[string]any, ids map[string]string) ([]conditionGroup, error) {
	values := []any{params}
	if kind == "n8n-nodes-base.switch" {
		values = asSlice(asMap(params["rules"])["values"])
		if len(values) == 0 || asBool(asMap(params["options"])["allMatchingOutputs"]) {
			return nil, fmt.Errorf("switch requires ordered, first-match rules")
		}
	}
	groups := make([]conditionGroup, 0, len(values))
	for i, item := range values {
		group := conditionGroup{handle: strconv.Itoa(i)}
		box := asMap(asMap(item)["conditions"])
		opts := asMap(box["options"])
		if opts["caseSensitive"] == false || opts["typeValidation"] == "loose" || asBool(params["ignoreCase"]) || asBool(asMap(params["options"])["ignoreCase"]) {
			return nil, fmt.Errorf("output %d uses case folding or implicit type conversion", i)
		}
		terms := asSlice(box["conditions"])
		legacy := len(terms) == 0
		join := asString(box["combinator"])
		if legacy {
			terms = asSlice(box["string"])
			join = asString(params["combineOperation"])
			for key, value := range box {
				if key != "string" && len(asSlice(value)) > 0 {
					return nil, fmt.Errorf("output %d has unsupported legacy conditions", i)
				}
			}
		}
		for j, v := range terms {
			c := asMap(v)
			left, right, operator := c["leftValue"], c["rightValue"], asString(asMap(c["operator"])["operation"])
			if legacy {
				left, right, operator = c["value1"], c["value2"], asString(c["operation"])
			}
			l, err := n8nOperand(left, ids)
			if err != nil {
				return nil, fmt.Errorf("output %d condition %d: %w", i, j+1, err)
			}
			if right != nil {
				right, err = n8nOperand(right, ids)
				if err != nil {
					return nil, fmt.Errorf("output %d condition %d: %w", i, j+1, err)
				}
			}
			term, err := predicate(l, operator, right)
			if err != nil {
				return nil, fmt.Errorf("output %d condition %d: %w", i, j+1, err)
			}
			group.terms = append(group.terms, term)
		}
		if err := group.setJoin(join); err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func (g *irGraph) addConditionNode(n *irNode, issue error) {
	g.Nodes = append(g.Nodes, n)
	if issue != nil {
		g.blockCondition(n, issue)
		return
	}
}

func (g *irGraph) blockCondition(n *irNode, issue error) {
	reason := sanitizeText(issue.Error(), 512)
	fix := "Rewrite the indicated condition as explicit comparisons with AND/OR and connect every output, including the fallback. Reconvert and check both routes."
	g.blockMigration(n, "UNSUPPORTED_CONDITION", reason, fix)
}

func (g *irGraph) blockMigration(n *irNode, code, reason, fix string) {
	g.InvalidRouting = true
	g.Unsupported = append(g.Unsupported, unsupportedNodeReport{
		SourceNodeID: n.SourceID, SourceName: n.SourceName, SourceType: n.SourceType, Reason: reason, Remediation: fix,
	})
	g.Warnings = append(g.Warnings, conversionWarning{Code: code, SourceNodeID: n.SourceID, Message: reason, Remediation: fix})
}

// Rewrite into single-predicate branches before deduplicating edges: two
// different case handles can legitimately point at the same endpoint.
func (g *irGraph) compileConditions() {
	used := map[string]bool{}
	for _, n := range g.Nodes {
		used[n.Node.ID] = true
	}
	out := computeOutgoing(g.Edges)
	in := computeIncoming(g.Edges)
	for _, n := range g.Nodes {
		if len(n.ConditionGroups) == 0 {
			continue
		}
		if err := g.checkConditionRefs(n, in); err != nil {
			g.blockCondition(n, err)
		} else if err := g.compileBranch(n, out[n.Node.ID], used); err != nil {
			g.blockCondition(n, err)
		} else {
			g.MappedCount++
		}
	}
}

func (g *irGraph) checkConditionRefs(n *irNode, incoming map[string][]irEdge) error {
	ancestors := map[string]bool{}
	var collect func(string)
	collect = func(id string) {
		for _, edge := range incoming[id] {
			if !ancestors[edge.From] {
				ancestors[edge.From] = true
				collect(edge.From)
			}
		}
	}
	collect(n.Node.ID)
	parents := incoming[n.Node.ID]
	for _, group := range n.ConditionGroups {
		for i := range group.terms {
			term := &group.terms[i]
			for _, operand := range []*any{&term.Left, &term.Right} {
				s, ok := (*operand).(string)
				if !ok {
					continue
				}
				if strings.HasPrefix(s, "{{@current.") {
					if len(parents) != 1 || parents[0].From != "start" {
						return fmt.Errorf("output %q uses $json after a processing step; use an explicit upstream node reference", group.handle)
					}
					s = strings.Replace(s, "{{@current.", "{{input.payload.", 1)
					*operand = s
				}
				if m := wfTemplateVarRe.FindStringSubmatch(s); len(m) == 2 {
					root, path, _ := strings.Cut(m[1], ".")
					if root != "input" && !ancestors[root] {
						return fmt.Errorf("output %q refers to a node outside its upstream path", group.handle)
					}
					if root == "input" {
						field, _, nested := strings.Cut(path, ".")
						if !slices.ContainsFunc(g.InputSchema, func(f WFInputField) bool {
							return f.Name == field && (!nested || f.Type == "object" || f.Type == "array")
						}) {
							return fmt.Errorf("output %q refers to an undeclared workflow input", group.handle)
						}
					}
				}
			}
		}
	}
	return nil
}

func (g *irGraph) compileBranch(n *irNode, outs []irEdge, used map[string]bool) error {
	targets := map[string]string{}
	for _, e := range outs {
		if targets[e.Handle] != "" {
			return fmt.Errorf("output %q has multiple destinations", e.Handle)
		}
		targets[e.Handle] = e.To
	}
	fallback := "false"
	if n.SourceType != "if-else" {
		fallback = strconv.Itoa(len(n.ConditionGroups))
	}
	defaultID := targets[fallback]
	delete(targets, fallback)
	if defaultID == "" {
		return fmt.Errorf("branch is missing fallback output %q", fallback)
	}
	count := 0
	for _, group := range n.ConditionGroups {
		if targets[group.handle] == "" {
			return fmt.Errorf("branch is missing output %q", group.handle)
		}
		count += len(group.terms)
	}
	if len(targets) != len(n.ConditionGroups) {
		return fmt.Errorf("unmatched branch outputs")
	}
	if len(g.Nodes)+count-1 > dsl.MaxNodes {
		return fmt.Errorf("expanded conditions exceed workflow/2 node limit (%d)", dsl.MaxNodes)
	}

	chain := []*irNode{n}
	for i := 1; i < count; i++ {
		id := allocateNodeID(fmt.Sprintf("%s_cond_%d", n.Node.ID, i+1), "condition", used)
		v := &irNode{SourceID: n.SourceID, SourceName: n.SourceName, SourceType: n.SourceType,
			Node: WFNode{ID: id, Kind: "branch", Label: sanitizeText(fmt.Sprintf("%s (%d)", n.Node.Label, i+1), 120),
				Position: offsetPosition(n.Node.Position, 0, float64(i)*120)}}
		g.Nodes = append(g.Nodes, v)
		chain = append(chain, v)
	}
	g.Edges = slices.DeleteFunc(g.Edges, func(e irEdge) bool { return e.From == n.Node.ID })
	k := 0
	for _, group := range n.ConditionGroups {
		fallthroughID := defaultID
		if next := k + len(group.terms); next < count {
			fallthroughID = chain[next].Node.ID
		}
		for j, term := range group.terms {
			yes, no := targets[group.handle], fallthroughID
			if j+1 < len(group.terms) {
				if group.anyOf {
					no = chain[k+1].Node.ID
				} else {
					yes = chain[k+1].Node.ID
				}
			}
			node := chain[k]
			node.BranchMeta = []irBranchSpec{{RuleID: "match", Handle: "true", Label: group.handle, Condition: term}, {Handle: "false", IsDefault: true}}
			g.Edges = append(g.Edges, irEdge{From: node.Node.ID, To: yes, Handle: "true"}, irEdge{From: node.Node.ID, To: no, Handle: "false"})
			k++
		}
	}
	return nil
}

// Offline conversion cannot attest a workspace binding. Report the exact
// draft location even when the call was folded into parallel or foreach.
func (g *irGraph) checkBindings(reachable map[string]bool, remapped map[string]string) {
	for _, n := range g.Nodes {
		id := n.Node.ID
		target := id + ".call"
		call := n.Node.Call
		if n.Node.Foreach != nil {
			target = id + ".foreach.call"
			call = &n.Node.Foreach.Call
		}
		if path, ok := remapped[id]; ok {
			var key string
			id, key, _ = strings.Cut(path, ".")
			target = id + ".parallel.branches[" + key + "].call"
		}
		if !reachable[id] || call == nil || (call.Capability != "tool.v2" && call.Capability != "mcp.tool") {
			continue
		}
		if slices.ContainsFunc(g.Unsupported, func(u unsupportedNodeReport) bool { return u.SourceNodeID == n.SourceID }) {
			continue
		}
		g.BindingWarnings = append(g.BindingWarnings, conversionWarning{
			Code: "ACTION_BINDING_REQUIRED", SourceNodeID: n.SourceID,
			Message:     fmt.Sprintf("%s requires a verified %s binding for action %s.", target, call.Capability, call.Action),
			Remediation: "Map this call to an authorized workspace action, check its input schema and configure credentials in Host before publishing.",
		})
	}
}
