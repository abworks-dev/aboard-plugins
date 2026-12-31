package workspaces

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	BundleFormat              = "aboard.workspace-bundle/1"
	MaxBundledApps            = 4
	MaxBundledWorkflows       = 4
	MaxBundledAgentRoles      = 4
	MaxRecommendedPlugins     = 12
	MaxAgentRoleInstructions  = 16 << 10
	maxTemplateJSONBytes      = 256 << 10
	maxDeclarativeTables      = 16
	maxDeclarativeFields      = 24
	maxDeclarativePages       = 32
	maxDeclarativeCommands    = 32
	maxDeclarativeRules       = 24
	maxDeclarativeTagChoices  = 24
	maxDeclarativeRichText    = 4
	maxWorkflowNodes          = 64
	maxWorkflowEdges          = 128
)

var (
	bundleKeyRe      = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
	pluginIDRe       = regexp.MustCompile(`^[a-z][a-z0-9.-]{1,127}$`)
	declIDRe         = regexp.MustCompile(`^[a-z][a-z0-9_]{0,23}$`)
	wfNodeIDRe       = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)
	connectionRefRe  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:@-]{0,127}$`)
	sensitiveValRe   = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/-]+=*|postgres(?:ql)?://[^\s"']+|-----BEGIN\s+[A-Z ]*PRIVATE KEY-----|sk-[A-Za-z0-9]{16,}|ghp_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}`)
	allowedRoleTools = []string{
		"read_resource_version",
		"query_business_state",
		"propose_resource_change",
		"search_knowledge",
	}
	allowedFieldKinds = []string{
		"text", "money", "integer", "decimal", "date", "datetime",
		"boolean", "choice", "tags", "user", "relation", "richtext", "image",
	}
)

// TemplateBundle mirrors Host worktemplates.TemplateBundle field-for-field so
// canonical JSON digests match Host byte-for-byte without importing Host internals.
type TemplateBundle struct {
	Format             string              `json:"format"`
	DeclarativeApps    []BundledApp        `json:"declarativeApps,omitempty"`
	Workflows          []BundledWorkflow   `json:"workflows,omitempty"`
	AgentRoles         []BundledAgentRole  `json:"agentRoles,omitempty"`
	RecommendedPlugins []RecommendedPlugin `json:"recommendedPlugins,omitempty"`
}

type BundledApp struct {
	Key          string          `json:"key"`
	Label        string          `json:"label"`
	Description  string          `json:"description,omitempty"`
	AutoActivate bool            `json:"autoActivate,omitempty"`
	Spec         DeclarativeSpec `json:"spec"`
}

type DeclarativeSpec struct {
	Tables   []DeclarativeTable   `json:"tables"`
	Pages    []DeclarativePage    `json:"pages"`
	Commands []DeclarativeCommand `json:"commands,omitempty"`
	Rules    []DeclarativeRule    `json:"rules,omitempty"`
	Home     *DeclarativeHome     `json:"home,omitempty"`
}

type DeclarativeTable struct {
	ID       string             `json:"id"`
	Label    string             `json:"label"`
	KeyLabel string             `json:"keyLabel"`
	Fields   []DeclarativeField `json:"fields"`
}

type DeclarativeField struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	Kind          string   `json:"kind"`
	Required      bool     `json:"required"`
	Indexed       bool     `json:"indexed"`
	Unique        bool     `json:"unique"`
	Relation      string   `json:"relation"`
	RelationAppID string   `json:"relationAppId,omitempty"`
	Choices       []string `json:"choices"`
}

type DeclarativeCardLayout struct {
	AvatarField   string   `json:"avatarField,omitempty"`
	TitleField    string   `json:"titleField,omitempty"`
	SubtitleField string   `json:"subtitleField,omitempty"`
	BadgeFields   []string `json:"badgeFields,omitempty"`
}

type DeclarativePage struct {
	ID         string                 `json:"id"`
	Label      string                 `json:"label"`
	Table      string                 `json:"table"`
	Kind       string                 `json:"kind"`
	Group      string                 `json:"group"`
	Blocks     []DeclarativeBlock     `json:"blocks,omitempty"`
	CardLayout *DeclarativeCardLayout `json:"cardLayout,omitempty"`
	NavGroup   string                 `json:"navGroup,omitempty"`
	Order      *int                   `json:"order,omitempty"`
	ParentPage string                 `json:"parentPage,omitempty"`
	Icon       string                 `json:"icon,omitempty"`
}

type DeclarativeHome struct {
	Title   string                  `json:"title,omitempty"`
	Widgets []DeclarativeHomeWidget `json:"widgets,omitempty"`
}

type DeclarativeHomeWidget struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Kind  string `json:"kind"`
	Table string `json:"table"`
	Page  string `json:"page,omitempty"`
	Group string `json:"group,omitempty"`
	Width string `json:"width"`
	Order *int   `json:"order,omitempty"`
}

type DeclarativeBlock struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Width string `json:"width"`
}

type DeclarativeCommand struct {
	ID                   string            `json:"id"`
	Label                string            `json:"label"`
	Table                string            `json:"table"`
	ActionKind           string            `json:"actionKind,omitempty"`
	Field                string            `json:"field,omitempty"`
	From                 []string          `json:"from,omitempty"`
	To                   string            `json:"to,omitempty"`
	WorkflowDefinitionID string            `json:"workflowDefinitionId,omitempty"`
	MCPConnectorCode     string            `json:"mcpConnectorCode,omitempty"`
	MCPToolName          string            `json:"mcpToolName,omitempty"`
	InputMapping         map[string]string `json:"inputMapping,omitempty"`
}

type DeclarativeRule struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Table     string `json:"table"`
	Field     string `json:"field"`
	Threshold int64  `json:"threshold"`
	Relation  string `json:"relation"`
	Command   string `json:"command"`
}

type BundledWorkflow struct {
	Key         string            `json:"key"`
	Title       string            `json:"title"`
	Description string            `json:"description,omitempty"`
	TriggerKind string            `json:"triggerKind,omitempty"`
	Publish     bool              `json:"publish,omitempty"`
	Definition  WorkflowV2Def     `json:"definition"`
}

type WorkflowV2InputField struct {
	Name         string `json:"name"`
	Label        string `json:"label"`
	Type         string `json:"type"`
	Required     bool   `json:"required"`
	DefaultValue any    `json:"defaultValue,omitempty"`
	Description  string `json:"description,omitempty"`
}

type WorkflowV2Position struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type WorkflowV2Condition struct {
	Left  any    `json:"left"`
	Op    string `json:"op"`
	Right any    `json:"right,omitempty"`
}

type WorkflowV2BranchRule struct {
	ID           string              `json:"id"`
	Label        string              `json:"label,omitempty"`
	Condition    WorkflowV2Condition `json:"condition"`
	TargetNodeID string              `json:"targetNodeId"`
}

type WorkflowV2BranchConfig struct {
	Rules               []WorkflowV2BranchRule `json:"rules"`
	DefaultTargetNodeID string                 `json:"defaultTargetNodeId"`
}

type WorkflowV2CallConfig struct {
	Capability string         `json:"capability"`
	Action     string         `json:"action,omitempty"`
	Inputs     map[string]any `json:"inputs,omitempty"`
	TimeoutMS  int            `json:"timeoutMs,omitempty"`
	OnError    string         `json:"onError,omitempty"`
}

type WorkflowV2ParallelBranch struct {
	Key   string               `json:"key"`
	Label string               `json:"label,omitempty"`
	Call  WorkflowV2CallConfig `json:"call"`
}

type WorkflowV2ParallelConfig struct {
	Branches       []WorkflowV2ParallelBranch `json:"branches"`
	MaxConcurrency int                        `json:"maxConcurrency,omitempty"`
	OnError        string                     `json:"onError,omitempty"`
}

type WorkflowV2ForeachConfig struct {
	Items          any                  `json:"items"`
	ItemVar        string               `json:"itemVar,omitempty"`
	MaxIterations  int                  `json:"maxIterations,omitempty"`
	MaxConcurrency int                  `json:"maxConcurrency,omitempty"`
	Call           WorkflowV2CallConfig `json:"call"`
}

type WorkflowV2ApprovalConfig struct {
	Title                    string         `json:"title"`
	Instructions             string         `json:"instructions,omitempty"`
	Payload                  map[string]any `json:"payload,omitempty"`
	AllowEdits               bool           `json:"allowEdits,omitempty"`
	EditableField            string         `json:"editableField,omitempty"`
	RequireDifferentApprover bool           `json:"requireDifferentApprover,omitempty"`
	TTLSeconds               int            `json:"ttlSeconds,omitempty"`
	OnRejectNodeID           string         `json:"onRejectNodeId,omitempty"`
}

type WorkflowV2AutoWriteConfig struct {
	Mode                 string `json:"mode,omitempty"`
	PolicyID             string `json:"policyId,omitempty"`
	ExpectedPolicyDigest string `json:"expectedPolicyDigest,omitempty"`
	OnPolicyMismatch     string `json:"onPolicyMismatch,omitempty"`
}

type WorkflowV2ProposeConfig struct {
	TargetKind string                     `json:"targetKind"`
	TargetRef  map[string]any             `json:"targetRef,omitempty"`
	Payload    map[string]any             `json:"payload"`
	Summary    string                     `json:"summary,omitempty"`
	TTLSeconds int                        `json:"ttlSeconds,omitempty"`
	AutoWrite  *WorkflowV2AutoWriteConfig `json:"autoWrite,omitempty"`
}

type WorkflowV2EndConfig struct {
	Outputs map[string]any `json:"outputs,omitempty"`
}

type WorkflowV2Node struct {
	ID       string                    `json:"id"`
	Label    string                    `json:"label"`
	Kind     string                    `json:"kind"`
	Position *WorkflowV2Position       `json:"position,omitempty"`
	Branch   *WorkflowV2BranchConfig   `json:"branch,omitempty"`
	Call     *WorkflowV2CallConfig     `json:"call,omitempty"`
	Parallel *WorkflowV2ParallelConfig `json:"parallel,omitempty"`
	Foreach  *WorkflowV2ForeachConfig  `json:"foreach,omitempty"`
	Approval *WorkflowV2ApprovalConfig `json:"approval,omitempty"`
	Propose  *WorkflowV2ProposeConfig  `json:"propose,omitempty"`
	End      *WorkflowV2EndConfig      `json:"end,omitempty"`
}

type WorkflowV2Edge struct {
	From         string `json:"from"`
	To           string `json:"to"`
	Label        string `json:"label,omitempty"`
	BranchRuleID string `json:"branchRuleId,omitempty"`
}

type WorkflowV2Def struct {
	SchemaVersion string                 `json:"schemaVersion"`
	Title         string                 `json:"title"`
	Description   string                 `json:"description,omitempty"`
	TemplateID    string                 `json:"templateId,omitempty"`
	InputSchema   []WorkflowV2InputField `json:"inputSchema,omitempty"`
	Nodes         []WorkflowV2Node       `json:"nodes"`
	Edges         []WorkflowV2Edge       `json:"edges"`
}

type BundledAgentRole struct {
	Key          string   `json:"key"`
	Title        string   `json:"title"`
	Summary      string   `json:"summary,omitempty"`
	Instructions string   `json:"instructions"`
	AllowedTools []string `json:"allowedTools"`
}

type RecommendedPlugin struct {
	PackageID   string `json:"packageId"`
	DisplayName string `json:"displayName"`
	Reason      string `json:"reason,omitempty"`
	Capability  string `json:"capability,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

func (b *TemplateBundle) Clone() *TemplateBundle {
	if b == nil {
		return nil
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil
	}
	var cp TemplateBundle
	if err := json.Unmarshal(raw, &cp); err != nil {
		return nil
	}
	return &cp
}

func ValidateBundle(b *TemplateBundle) error {
	if b == nil {
		return nil
	}
	if b.Format != BundleFormat {
		return ErrInvalidTemplate
	}
	if len(b.DeclarativeApps) == 0 && len(b.Workflows) == 0 && len(b.AgentRoles) == 0 && len(b.RecommendedPlugins) == 0 {
		return ErrInvalidTemplate
	}
	if err := validateBundledApps(b.DeclarativeApps); err != nil {
		return err
	}
	if err := validateBundledWorkflows(b.Workflows); err != nil {
		return err
	}
	if err := validateBundledAgentRoles(b.AgentRoles); err != nil {
		return err
	}
	return validateRecommendedPlugins(b.RecommendedPlugins)
}

func validateBundledApps(apps []BundledApp) error {
	if len(apps) > MaxBundledApps {
		return ErrInvalidTemplate
	}
	seen := make(map[string]bool, len(apps))
	for _, app := range apps {
		if !bundleKeyRe.MatchString(app.Key) || seen[app.Key] {
			return ErrInvalidTemplate
		}
		seen[app.Key] = true
		if !validBundleShortText(app.Label, 32) || (app.Description != "" && !validBundleShortText(app.Description, 256)) {
			return ErrInvalidTemplate
		}
		if err := validateDeclarativeSpec(app.Spec); err != nil {
			return err
		}
	}
	return nil
}

func validateDeclarativeSpec(spec DeclarativeSpec) error {
	if len(spec.Tables) < 1 || len(spec.Tables) > maxDeclarativeTables ||
		len(spec.Pages) < 1 || len(spec.Pages) > maxDeclarativePages ||
		len(spec.Commands) > maxDeclarativeCommands || len(spec.Rules) > maxDeclarativeRules {
		return ErrInvalidTemplate
	}
	tables := make(map[string]bool, len(spec.Tables))
	for _, t := range spec.Tables {
		if !declIDRe.MatchString(t.ID) || tables[t.ID] || !validBundleShortText(t.Label, 32) || !validBundleShortText(t.KeyLabel, 32) {
			return ErrInvalidTemplate
		}
		if len(t.Fields) < 1 || len(t.Fields) > maxDeclarativeFields {
			return ErrInvalidTemplate
		}
		seenFields := make(map[string]bool, len(t.Fields))
		richtexts := 0
		for _, f := range t.Fields {
			if !declIDRe.MatchString(f.ID) || seenFields[f.ID] || !validBundleShortText(f.Label, 32) || !slices.Contains(allowedFieldKinds, f.Kind) {
				return ErrInvalidTemplate
			}
			if f.Unique && !f.Indexed {
				return ErrInvalidTemplate
			}
			if f.Kind == "richtext" {
				richtexts++
				if richtexts > maxDeclarativeRichText || f.Indexed || f.Unique {
					return ErrInvalidTemplate
				}
			}
			if f.Kind == "tags" && (f.Unique || len(f.Choices) > maxDeclarativeTagChoices) {
				return ErrInvalidTemplate
			}
			if f.Kind == "relation" && f.RelationAppID == "" && !tables[f.Relation] {
				return ErrInvalidTemplate
			}
			seenFields[f.ID] = true
		}
		tables[t.ID] = true
	}
	for _, p := range spec.Pages {
		if !declIDRe.MatchString(p.ID) || !tables[p.Table] || !validBundleShortText(p.Label, 32) {
			return ErrInvalidTemplate
		}
	}
	return nil
}

func validateBundledWorkflows(wfs []BundledWorkflow) error {
	if len(wfs) > MaxBundledWorkflows {
		return ErrInvalidTemplate
	}
	seen := make(map[string]bool, len(wfs))
	for _, wf := range wfs {
		if !bundleKeyRe.MatchString(wf.Key) || seen[wf.Key] {
			return ErrInvalidTemplate
		}
		seen[wf.Key] = true
		if !validBundleShortText(wf.Title, 120) || (wf.Description != "" && !validBundleShortText(wf.Description, 256)) {
			return ErrInvalidTemplate
		}
		switch wf.TriggerKind {
		case "", "manual", "schedule", "event", "webhook":
		default:
			return ErrInvalidTemplate
		}
		if wf.Definition.SchemaVersion != "workflow/2" || !validBundleShortText(wf.Definition.Title, 120) {
			return ErrInvalidTemplate
		}
		if len(wf.Definition.Nodes) < 2 || len(wf.Definition.Nodes) > maxWorkflowNodes || len(wf.Definition.Edges) > maxWorkflowEdges {
			return ErrInvalidTemplate
		}
		nodes := make(map[string]bool, len(wf.Definition.Nodes))
		starts, ends := 0, 0
		for _, n := range wf.Definition.Nodes {
			if !wfNodeIDRe.MatchString(n.ID) || nodes[n.ID] || !validBundleShortText(n.Label, 120) {
				return ErrInvalidTemplate
			}
			nodes[n.ID] = true
			if n.Kind == "start" {
				starts++
			}
			if n.Kind == "end" {
				ends++
			}
			if n.Call != nil {
				if err := validateBundledCallConfig(n.Call); err != nil {
					return err
				}
			}
			if n.Parallel != nil {
				for i := range n.Parallel.Branches {
					if err := validateBundledCallConfig(&n.Parallel.Branches[i].Call); err != nil {
						return err
					}
				}
			}
			if n.Foreach != nil {
				if err := validateBundledCallConfig(&n.Foreach.Call); err != nil {
					return err
				}
			}
		}
		if starts != 1 || ends < 1 {
			return ErrInvalidTemplate
		}
		for _, e := range wf.Definition.Edges {
			if !nodes[e.From] || !nodes[e.To] {
				return ErrInvalidTemplate
			}
		}
	}
	return nil
}

func validateBundledCallConfig(c *WorkflowV2CallConfig) error {
	if c == nil {
		return nil
	}
	if c.Capability == "workflow.provider" || c.Capability == "knowledge.provider" {
		if _, hasConn := c.Inputs["connection"]; hasConn {
			return ErrInvalidTemplate
		}
		if _, hasSecrets := c.Inputs["secrets"]; hasSecrets {
			return ErrInvalidTemplate
		}
		ref, ok := c.Inputs["connectionRef"].(string)
		if !ok || !connectionRefRe.MatchString(ref) {
			return ErrInvalidTemplate
		}
	}
	return nil
}

func validateBundledAgentRoles(roles []BundledAgentRole) error {
	if len(roles) > MaxBundledAgentRoles {
		return ErrInvalidTemplate
	}
	seen := make(map[string]bool, len(roles))
	for _, role := range roles {
		if !bundleKeyRe.MatchString(role.Key) || seen[role.Key] {
			return ErrInvalidTemplate
		}
		seen[role.Key] = true
		if !validBundleShortText(role.Title, 120) || (role.Summary != "" && !validBundleShortText(role.Summary, 256)) {
			return ErrInvalidTemplate
		}
		if strings.TrimSpace(role.Instructions) == "" || len(role.Instructions) > MaxAgentRoleInstructions || !utf8.ValidString(role.Instructions) {
			return ErrInvalidTemplate
		}
		if sensitiveValRe.MatchString(role.Instructions) || strings.ContainsAny(role.Instructions, "<>") {
			return ErrInvalidTemplate
		}
		if strings.IndexFunc(role.Instructions, func(r rune) bool {
			return r != '\n' && r != '\r' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))
		}) >= 0 {
			return ErrInvalidTemplate
		}
		if role.AllowedTools == nil || len(role.AllowedTools) > len(allowedRoleTools) {
			return ErrInvalidTemplate
		}
		seenTools := make(map[string]bool, len(role.AllowedTools))
		for _, tool := range role.AllowedTools {
			if !slices.Contains(allowedRoleTools, tool) || seenTools[tool] {
				return ErrInvalidTemplate
			}
			seenTools[tool] = true
		}
	}
	return nil
}

func validateRecommendedPlugins(plugins []RecommendedPlugin) error {
	if len(plugins) > MaxRecommendedPlugins {
		return ErrInvalidTemplate
	}
	seen := make(map[string]bool, len(plugins))
	for _, plug := range plugins {
		if !pluginIDRe.MatchString(plug.PackageID) || seen[plug.PackageID] {
			return ErrInvalidTemplate
		}
		seen[plug.PackageID] = true
		if !validBundleShortText(plug.DisplayName, 80) || (plug.Reason != "" && !validBundleShortText(plug.Reason, 256)) {
			return ErrInvalidTemplate
		}
		switch plug.Capability {
		case "", "knowledge", "agent", "workflow", "business-app", "connectors":
		default:
			return ErrInvalidTemplate
		}
	}
	return nil
}

func validBundleShortText(s string, maxRunes int) bool {
	if s == "" || !utf8.ValidString(s) || strings.TrimSpace(s) != s || utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	if strings.ContainsAny(s, "<>") {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) < 0
}
