package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const (
	maxWorkflowNodes  = 128
	maxWorkflowEdges  = 256
	maxOutJSONRunes   = 8192
	maxStrippedRunes  = 4096
	maxMergeRecursion = 16
)

var (
	errInvalidInput   = errors.New("invalid workflow dsl converter input")
	errUnsupportedVnd = errors.New("unsupported upstream workflow DSL vendor")
	errGraphIntegrity = errors.New("invalid workflow graph structure or dangling edge")
	errOutputLimit    = errors.New("canonical output exceeds tool schema maxLength")
)

var secretKeyFragments = []string{
	"apikey",
	"accesstoken",
	"refreshtoken",
	"authorization",
	"bearer",
	"callbacktoken",
	"clientsecret",
	"cookie",
	"credential",
	"passwd",
	"password",
	"privatekey",
	"secret",
	"signingkey",
	"token",
	"webhooksecret",
}

var secretExactKeys = map[string]bool{
	"auth":          true,
	"authheader":    true,
	"xauth":         true,
	"xapikey":       true,
	"accesskey":     true,
	"secretkey":     true,
	"signingsecret": true,
	"webhookkey":    true,
}

var forbiddenTemplateKeys = map[string]bool{
	"credentials":      true,
	"credential":       true,
	"secrets":          true,
	"secret":           true,
	"authorizations":   true,
	"authorization":    true,
	"authz":            true,
	"grants":           true,
	"workspaceid":      true,
	"workspace":        true,
	"workspacebinding": true,
	"openepoch":        true,
	"tenantid":         true,
	"installationid":   true,
	"principalid":      true,
	"runtimestate":     true,
	"runstate":         true,
	"runid":            true,
	"sessionid":        true,
	"checkpoints":      true,
	"inflight":         true,
	"activejobs":       true,
	"leases":           true,
}

func normalizeKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for _, r := range strings.ToLower(strings.TrimSpace(key)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isSecretKey(key string) bool {
	norm := normalizeKey(key)
	if norm == "" {
		return false
	}
	if secretExactKeys[norm] {
		return true
	}
	for _, frag := range secretKeyFragments {
		if strings.Contains(norm, frag) {
			return true
		}
	}
	return false
}

func isForbiddenTemplateCarryOverKey(key string) bool {
	norm := normalizeKey(key)
	if norm == "" {
		return false
	}
	if forbiddenTemplateKeys[norm] || isSecretKey(key) {
		return true
	}
	return strings.Contains(norm, "workspaceid") || strings.Contains(norm, "openepoch") ||
		strings.Contains(norm, "runtimestate") || strings.Contains(norm, "authorization")
}

func validSafeID(value string, limit int) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit &&
		strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) < 0 &&
		!strings.ContainsAny(value, "\\/")
}

func validKindKey(value string) bool {
	if !validSafeID(value, 64) {
		return false
	}
	for _, r := range value {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

func digestHex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func marshalCanonicalBounded(v any, maxRunes int) (string, string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", "", err
	}
	text := string(raw)
	if utf8.RuneCountInString(text) > maxRunes {
		return "", "", errOutputLimit
	}
	return text, digestHex(raw), nil
}

// --- Action 1: workflow.dsl.convert-preview (W-014) ---

type convertWorkflowDSLInput struct {
	SourceVendor *string `json:"sourceVendor"`
	DSLJSON      *string `json:"dslJson"`
}

type workflowDSLDoc struct {
	Name           string             `json:"name"`
	Version        string             `json:"version,omitempty"`
	Credentials    map[string]any     `json:"credentials,omitempty"`
	Secrets        map[string]any     `json:"secrets,omitempty"`
	WebhookSecrets map[string]any     `json:"webhookSecrets,omitempty"`
	Nodes          []workflowDSLNode  `json:"nodes"`
	Edges          []workflowDSLEdge  `json:"edges,omitempty"`
}

type workflowDSLNode struct {
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Required *bool          `json:"required,omitempty"`
	Config   map[string]any `json:"config,omitempty"`
}

type workflowDSLEdge struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Condition string `json:"condition,omitempty"`
}

type workflowNodeMapping struct {
	NodeID          string         `json:"nodeId"`
	SourceType      string         `json:"sourceType"`
	Required        bool           `json:"required"`
	Classification  string         `json:"classification"`
	AboardNodeKind  string         `json:"aboardNodeKind,omitempty"`
	Note            string         `json:"note"`
	SanitizedConfig map[string]any `json:"sanitizedConfig,omitempty"`
}

type workflowPreviewDocument struct {
	WorkflowName            string                `json:"workflowName"`
	SourceVendor            string                `json:"sourceVendor"`
	NodeMappings            []workflowNodeMapping `json:"nodeMappings"`
	Edges                   []workflowDSLEdge     `json:"edges"`
	StrippedCredentialPaths []string              `json:"strippedCredentialPaths"`
	PublishBlocked          bool                  `json:"publishBlocked"`
}

type convertWorkflowDSLOutput struct {
	SourceVendor            string `json:"sourceVendor"`
	MappingsJSON            string `json:"mappingsJson"`
	PreviewDigest           string `json:"previewDigest"`
	CredentialsStripped     bool   `json:"credentialsStripped"`
	StrippedCredentialCount int    `json:"strippedCredentialCount"`
	MappedCount             int    `json:"mappedCount"`
	RewrittenCount          int    `json:"rewrittenCount"`
	UnsupportedCount        int    `json:"unsupportedCount"`
	PublishBlocked          bool   `json:"publishBlocked"`
}

var workflowNodeTable = map[string]struct {
	class  string
	target string
	note   string
}{
	"start":               {"mapped", "studio.start", "Maps directly to governed Aboard workflow entry node."},
	"end":                 {"mapped", "studio.end", "Maps directly to governed Aboard workflow terminal node."},
	"llm":                 {"mapped", "studio.llm", "Maps to Host-mediated LLM invocation node without worker credentials."},
	"template":            {"mapped", "studio.template", "Maps directly to deterministic template rendering node."},
	"if_else":             {"mapped", "studio.branch", "Maps directly to declarative conditional branch node."},
	"branch":              {"mapped", "studio.branch", "Maps directly to declarative conditional branch node."},
	"knowledge_retrieval": {"mapped", "studio.knowledge-query", "Maps to workspace-bound v2 Knowledge retrieval capability."},
	"variable_assign":     {"mapped", "studio.assign", "Maps directly to deterministic workflow state assignment."},
	"aggregator":          {"mapped", "studio.aggregate", "Maps directly to deterministic branch fan-in aggregator."},
	"human_approval":      {"mapped", "studio.approval-gate", "Maps directly to explicit operator approval gate."},
	"http_request":        {"rewritten", "tool.governed-egress", "Requires Host-governed egress policy and credential isolation rewrite."},
	"webhook_trigger":     {"rewritten", "host.webhook-ingress", "Webhook secrets stripped; requires Host-managed ingress verification."},
	"tool_call":           {"rewritten", "tool.v2-action", "Requires pinned aboard.tool/2 package binding and strict flat schema."},
	"subworkflow":         {"rewritten", "studio.subworkflow", "Requires pinned target workflow revision and workspace scope validation."},
	"iterator":            {"rewritten", "studio.bounded-loop", "Requires explicit maximum iteration budget for deterministic termination."},
	"loop":                {"rewritten", "studio.bounded-loop", "Requires explicit maximum iteration budget for deterministic termination."},
	"code_transform":      {"rewritten", "tool.declarative-transform", "Inline scripting must be rewritten into deterministic declarative transform."},
	"shell_exec":          {"unsupported", "", "Host shell execution is forbidden in governed Aboard workflows."},
	"arbitrary_code":      {"unsupported", "", "Arbitrary untrusted code execution is forbidden."},
	"eval_js":             {"unsupported", "", "Dynamic JavaScript evaluation is forbidden."},
	"raw_sql":             {"unsupported", "", "Direct SQL execution bypasses workspace storage boundaries and is forbidden."},
	"host_fs_write":       {"unsupported", "", "Direct host filesystem writes are forbidden."},
	"unrestricted_net":    {"unsupported", "", "Unrestricted outbound network access is forbidden."},
}

func handleConvertWorkflowDSL(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var req convertWorkflowDSLInput
	if err := sdk.DecodeStrict(input, &req); err != nil || req.SourceVendor == nil || req.DSLJSON == nil {
		return nil, errInvalidInput
	}
	vendor := strings.ToLower(strings.TrimSpace(*req.SourceVendor))
	switch vendor {
	case "dify", "coze", "n8n", "langflow":
	default:
		return nil, errUnsupportedVnd
	}

	var doc workflowDSLDoc
	if err := sdk.DecodeStrict([]byte(*req.DSLJSON), &doc); err != nil {
		return nil, errInvalidInput
	}
	if !validSafeID(doc.Name, 128) || len(doc.Nodes) == 0 || len(doc.Nodes) > maxWorkflowNodes || len(doc.Edges) > maxWorkflowEdges {
		return nil, errInvalidInput
	}

	var strippedPaths []string
	collectTopLevelSecrets(doc.Credentials, "credentials", &strippedPaths)
	collectTopLevelSecrets(doc.Secrets, "secrets", &strippedPaths)
	collectTopLevelSecrets(doc.WebhookSecrets, "webhookSecrets", &strippedPaths)

	seenNodes := make(map[string]bool, len(doc.Nodes))
	mappings := make([]workflowNodeMapping, 0, len(doc.Nodes))
	var mappedCount, rewrittenCount, unsupportedCount int
	publishBlocked := false

	for _, node := range doc.Nodes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !validSafeID(node.ID, 128) || seenNodes[node.ID] || !validKindKey(node.Type) {
			return nil, errGraphIntegrity
		}
		seenNodes[node.ID] = true

		required := true
		if node.Required != nil {
			required = *node.Required
		}

		var sanitized map[string]any
		if len(node.Config) > 0 {
			sanitized = stripSecretsFromMap(node.Config, "nodes."+node.ID+".config", &strippedPaths)
		}

		typeKey := strings.ToLower(strings.TrimSpace(node.Type))
		entry, known := workflowNodeTable[typeKey]
		if !known {
			entry = struct {
				class  string
				target string
				note   string
			}{
				class: "unsupported",
				note:  fmt.Sprintf("Unknown workflow node type %q cannot be safely mapped.", node.Type),
			}
		}

		switch entry.class {
		case "mapped":
			mappedCount++
		case "rewritten":
			rewrittenCount++
		default:
			unsupportedCount++
			if required {
				publishBlocked = true
			}
		}

		mappings = append(mappings, workflowNodeMapping{
			NodeID:          node.ID,
			SourceType:      node.Type,
			Required:        required,
			Classification:  entry.class,
			AboardNodeKind:  entry.target,
			Note:            entry.note,
			SanitizedConfig: sanitized,
		})
	}

	cleanEdges := make([]workflowDSLEdge, 0, len(doc.Edges))
	for _, edge := range doc.Edges {
		if !seenNodes[edge.From] || !seenNodes[edge.To] || edge.From == edge.To {
			return nil, errGraphIntegrity
		}
		if edge.Condition != "" && (!utf8.ValidString(edge.Condition) || strings.ContainsRune(edge.Condition, 0)) {
			return nil, errInvalidInput
		}
		cleanEdges = append(cleanEdges, edge)
	}

	slices.Sort(strippedPaths)
	if strippedPaths == nil {
		strippedPaths = []string{}
	}
	preview := workflowPreviewDocument{
		WorkflowName:            doc.Name,
		SourceVendor:            vendor,
		NodeMappings:            mappings,
		Edges:                   cleanEdges,
		StrippedCredentialPaths: strippedPaths,
		PublishBlocked:          publishBlocked,
	}
	mappingsText, previewDigest, err := marshalCanonicalBounded(preview, maxOutJSONRunes)
	if err != nil {
		return nil, err
	}
	return json.Marshal(convertWorkflowDSLOutput{
		SourceVendor:            vendor,
		MappingsJSON:            mappingsText,
		PreviewDigest:           previewDigest,
		CredentialsStripped:     len(strippedPaths) > 0,
		StrippedCredentialCount: len(strippedPaths),
		MappedCount:             mappedCount,
		RewrittenCount:          rewrittenCount,
		UnsupportedCount:        unsupportedCount,
		PublishBlocked:          publishBlocked,
	})
}

func collectTopLevelSecrets(m map[string]any, prefix string, stripped *[]string) {
	if len(m) == 0 {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		*stripped = append(*stripped, prefix+"."+k)
	}
}

func stripSecretsFromMap(src map[string]any, prefix string, stripped *[]string) map[string]any {
	out := make(map[string]any, len(src))
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		path := prefix + "." + k
		if isSecretKey(k) {
			*stripped = append(*stripped, path)
			continue
		}
		v := src[k]
		switch typed := v.(type) {
		case map[string]any:
			out[k] = stripSecretsFromMap(typed, path, stripped)
		case []any:
			out[k] = stripSecretsFromSlice(typed, path, stripped)
		default:
			out[k] = v
		}
	}
	return out
}

func stripSecretsFromSlice(src []any, prefix string, stripped *[]string) []any {
	out := make([]any, 0, len(src))
	for idx, item := range src {
		path := fmt.Sprintf("%s[%d]", prefix, idx)
		switch typed := item.(type) {
		case map[string]any:
			out = append(out, stripSecretsFromMap(typed, path, stripped))
		case []any:
			out = append(out, stripSecretsFromSlice(typed, path, stripped))
		default:
			out = append(out, item)
		}
	}
	return out
}

// --- Action 2: template.merge.preview (P-017) ---

type templateMergeInput struct {
	BaseJSON     *string `json:"baseJson"`
	LocalJSON    *string `json:"localJson"`
	UpstreamJSON *string `json:"upstreamJson"`
}

type mergeConflict struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	Base     any    `json:"base,omitempty"`
	Local    any    `json:"local,omitempty"`
	Upstream any    `json:"upstream,omitempty"`
}

type templateMergeOutput struct {
	MergedJSON         string `json:"mergedJson"`
	ConflictsJSON      string `json:"conflictsJson"`
	StrippedFieldsJSON string `json:"strippedFieldsJson"`
	MergeDigest        string `json:"mergeDigest"`
	ConflictCount      int    `json:"conflictCount"`
	StrippedFieldCount int    `json:"strippedFieldCount"`
	HasConflicts       bool   `json:"hasConflicts"`
	ApplyBlocked       bool   `json:"applyBlocked"`
}

func handleTemplateMergePreview(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var req templateMergeInput
	if err := sdk.DecodeStrict(input, &req); err != nil ||
		req.BaseJSON == nil || req.LocalJSON == nil || req.UpstreamJSON == nil {
		return nil, errInvalidInput
	}

	var rawBase, rawLocal, rawUpstream map[string]any
	if err := sdk.DecodeStrict([]byte(*req.BaseJSON), &rawBase); err != nil || rawBase == nil {
		return nil, errInvalidInput
	}
	if err := sdk.DecodeStrict([]byte(*req.LocalJSON), &rawLocal); err != nil || rawLocal == nil {
		return nil, errInvalidInput
	}
	if err := sdk.DecodeStrict([]byte(*req.UpstreamJSON), &rawUpstream); err != nil || rawUpstream == nil {
		return nil, errInvalidInput
	}

	strippedSet := make(map[string]bool)
	cleanBase := sanitizeTemplateMap(rawBase, "base", strippedSet, 0)
	cleanLocal := sanitizeTemplateMap(rawLocal, "local", strippedSet, 0)
	cleanUpstream := sanitizeTemplateMap(rawUpstream, "upstream", strippedSet, 0)

	conflicts := make([]mergeConflict, 0)
	merged, err := mergeObjects(ctx, "", cleanBase, cleanLocal, cleanUpstream, &conflicts, 0)
	if err != nil {
		return nil, err
	}

	strippedList := make([]string, 0, len(strippedSet))
	for p := range strippedSet {
		strippedList = append(strippedList, p)
	}
	slices.Sort(strippedList)

	mergedText, _, err := marshalCanonicalBounded(merged, maxOutJSONRunes)
	if err != nil {
		return nil, err
	}
	conflictsText, _, err := marshalCanonicalBounded(conflicts, maxOutJSONRunes)
	if err != nil {
		return nil, err
	}
	strippedText, _, err := marshalCanonicalBounded(strippedList, maxStrippedRunes)
	if err != nil {
		return nil, err
	}

	digestPayload, err := json.Marshal(struct {
		Merged    map[string]any  `json:"merged"`
		Conflicts []mergeConflict `json:"conflicts"`
		Stripped  []string        `json:"stripped"`
	}{
		Merged:    merged,
		Conflicts: conflicts,
		Stripped:  strippedList,
	})
	if err != nil {
		return nil, err
	}

	hasConflicts := len(conflicts) > 0
	return json.Marshal(templateMergeOutput{
		MergedJSON:         mergedText,
		ConflictsJSON:      conflictsText,
		StrippedFieldsJSON: strippedText,
		MergeDigest:        digestHex(digestPayload),
		ConflictCount:      len(conflicts),
		StrippedFieldCount: len(strippedList),
		HasConflicts:       hasConflicts,
		ApplyBlocked:       hasConflicts,
	})
}

func sanitizeTemplateMap(src map[string]any, prefix string, stripped map[string]bool, depth int) map[string]any {
	out := make(map[string]any, len(src))
	if depth > maxMergeRecursion {
		return out
	}
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		path := prefix + "." + k
		if isForbiddenTemplateCarryOverKey(k) {
			stripped[path] = true
			continue
		}
		v := src[k]
		switch typed := v.(type) {
		case map[string]any:
			out[k] = sanitizeTemplateMap(typed, path, stripped, depth+1)
		case []any:
			out[k] = sanitizeTemplateSlice(typed, path, stripped, depth+1)
		default:
			out[k] = v
		}
	}
	return out
}

func sanitizeTemplateSlice(src []any, prefix string, stripped map[string]bool, depth int) []any {
	out := make([]any, 0, len(src))
	if depth > maxMergeRecursion {
		return out
	}
	for idx, item := range src {
		path := fmt.Sprintf("%s[%d]", prefix, idx)
		switch typed := item.(type) {
		case map[string]any:
			out = append(out, sanitizeTemplateMap(typed, path, stripped, depth+1))
		case []any:
			out = append(out, sanitizeTemplateSlice(typed, path, stripped, depth+1))
		default:
			out = append(out, item)
		}
	}
	return out
}

func mergeObjects(
	ctx context.Context,
	prefix string,
	base, local, upstream map[string]any,
	conflicts *[]mergeConflict,
	depth int,
) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if depth > maxMergeRecursion {
		return nil, errInvalidInput
	}

	keySet := make(map[string]bool)
	for k := range base {
		keySet[k] = true
	}
	for k := range local {
		keySet[k] = true
	}
	for k := range upstream {
		keySet[k] = true
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	merged := make(map[string]any, len(keys))
	for _, k := range keys {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		bVal, inB := base[k]
		lVal, inL := local[k]
		uVal, inU := upstream[k]

		lEqB := inL == inB && (!inL || canonicalEqual(lVal, bVal))
		uEqB := inU == inB && (!inU || canonicalEqual(uVal, bVal))
		lEqU := inL == inU && (!inL || canonicalEqual(lVal, uVal))

		switch {
		case lEqU:
			if inL {
				merged[k] = lVal
			}
		case lEqB && !uEqB:
			// Local unchanged -> cleanly apply upstream change (or deletion).
			if inU {
				merged[k] = uVal
			}
		case uEqB && !lEqB:
			// Upstream unchanged -> preserve local customization (or deletion).
			if inL {
				merged[k] = lVal
			}
		default:
			// Both local and upstream diverged from base.
			if inL && inU {
				lMap, lIsMap := lVal.(map[string]any)
				uMap, uIsMap := uVal.(map[string]any)
				if lIsMap && uIsMap {
					var bMap map[string]any
					if inB {
						if bm, ok := bVal.(map[string]any); ok {
							bMap = bm
						}
					}
					if bMap == nil {
						bMap = map[string]any{}
					}
					child, err := mergeObjects(ctx, path, bMap, lMap, uMap, conflicts, depth+1)
					if err != nil {
						return nil, err
					}
					merged[k] = child
					continue
				}
			}
			kind := "modify-modify"
			switch {
			case !inB && inL && inU:
				kind = "add-add"
			case inB && inL && !inU:
				kind = "modify-delete"
			case inB && !inL && inU:
				kind = "delete-modify"
			}
			*conflicts = append(*conflicts, mergeConflict{
				Path:     path,
				Kind:     kind,
				Base:     bVal,
				Local:    lVal,
				Upstream: uVal,
			})
			// Preserve local value in non-destructive preview while applyBlocked=true.
			if inL {
				merged[k] = lVal
			}
		}
	}
	return merged, nil
}

func canonicalEqual(a, b any) bool {
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ab, bb)
}
