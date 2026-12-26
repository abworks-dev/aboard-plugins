package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/abworks-dev/aboard-host/pluginsdk/agent/protocol"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"
)

const (
	agentRuntimeExtVersion       = "aboard.agent-runtime-ext/1"
	maxDynamicTools              = 64
	extKindHostDynamicTools      = "hostDynamicTools"
	extKindHostModelDelta        = "hostModelDelta"
	extKindHostDynamicModelRes   = "hostDynamicModelResult"
	extKindRuntimeDynamicToolReq = "runtimeDynamicToolRequest"
	extKindHostDynamicToolRes    = "hostDynamicToolResult"
)

// DynamicToolDescriptor describes a Host-advertised workspace/MCP tool.
type DynamicToolDescriptor struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Risk        string          `json:"risk,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ModelStreamDelta carries one incremental streaming model delta from Host.
type ModelStreamDelta struct {
	Seq            int64  `json:"seq"`
	Kind           string `json:"kind"` // "delta_text" | "delta_thinking" | "tool_call_delta" | "done"
	Text           string `json:"text,omitempty"`
	ToolCallIndex  int    `json:"toolCallIndex,omitempty"`
	ToolCallID     string `json:"toolCallId,omitempty"`
	ToolName       string `json:"toolName,omitempty"`
	ArgumentsDelta string `json:"argumentsDelta,omitempty"`
	FinishReason   string `json:"finishReason,omitempty"`
}

// DynamicToolCall represents a model tool call targeting a Host-advertised dynamic tool.
type DynamicToolCall struct {
	ToolCallID     protocol.UUID   `json:"toolCallId"`
	ProviderCallID string          `json:"providerCallId"`
	Name           string          `json:"name"`
	Arguments      json.RawMessage `json:"arguments"`
}

// DynamicToolResult carries Host's authoritative execution outcome for one dynamic tool call.
type DynamicToolResult struct {
	ToolCallID protocol.UUID   `json:"toolCallId"`
	Name       string          `json:"name"`
	Outcome    string          `json:"outcome"` // "known" | "denied" | "unknown"
	IsError    bool            `json:"isError"`
	Text       string          `json:"text"`
	Structured json.RawMessage `json:"structured,omitempty"`
}

// DynamicModelUsage mirrors optional token accounting on hostDynamicModelResult.
type DynamicModelUsage struct {
	PromptTokens     int64 `json:"promptTokens,omitempty"`
	CompletionTokens int64 `json:"completionTokens,omitempty"`
	TotalTokens      int64 `json:"totalTokens,omitempty"`
	Reported         bool  `json:"reported,omitempty"`
}

// DynamicModelResultPayload matches Host's `internal/agent.DynamicModelResult`
// nested inside `RuntimeExtensionFrame.dynamicModelResult`.
type DynamicModelResultPayload struct {
	StepID           protocol.UUID      `json:"stepId,omitempty"`
	Outcome          string             `json:"outcome"`
	MessageCursor    protocol.Revision  `json:"messageCursor"`
	Text             string             `json:"text,omitempty"`
	DynamicToolCalls []DynamicToolCall  `json:"dynamicToolCalls,omitempty"`
	Usage            *DynamicModelUsage `json:"usage,omitempty"`
}

// AgentRuntimeExtFrame is the additive length-prefixed JSON envelope for
// aboard.agent-runtime-ext/1 (streaming deltas & dynamic MCP tools), leaving
// strict OpenAPI agent-runtime/1 frames untouched.
type AgentRuntimeExtFrame struct {
	Version            int64                      `json:"version"`
	Extension          string                     `json:"extension"`
	FrameID            protocol.UUID              `json:"frameId"`
	Scope              protocol.AgentRuntimeScope `json:"scope"`
	Kind               string                     `json:"kind"`
	Tools              []DynamicToolDescriptor    `json:"tools,omitempty"`
	StepID             protocol.UUID              `json:"stepId,omitempty"`
	Delta              *ModelStreamDelta          `json:"delta,omitempty"`
	DynamicModelResult *DynamicModelResultPayload `json:"dynamicModelResult,omitempty"`
	// Flat fallback fields retained for backward compatibility when DynamicModelResult is omitted.
	Outcome          string                    `json:"outcome,omitempty"`
	MessageCursor    protocol.PositiveRevision `json:"messageCursor,omitempty"`
	Text             string                    `json:"text,omitempty"`
	DynamicToolCalls []DynamicToolCall         `json:"dynamicToolCalls,omitempty"`
	Usage            *DynamicModelUsage        `json:"usage,omitempty"`
	Call             *DynamicToolCall          `json:"call,omitempty"`
	Result           *DynamicToolResult        `json:"result,omitempty"`
}

func (f *AgentRuntimeExtFrame) resolveDynamicModelResult() (*DynamicModelResultPayload, bool) {
	if f == nil {
		return nil, false
	}
	if f.DynamicModelResult != nil {
		return f.DynamicModelResult, true
	}
	if f.Outcome == "" && f.MessageCursor == "" && len(f.DynamicToolCalls) == 0 && f.Text == "" {
		return nil, false
	}
	return &DynamicModelResultPayload{
		StepID:           f.StepID,
		Outcome:          f.Outcome,
		MessageCursor:    protocol.Revision(f.MessageCursor),
		Text:             f.Text,
		DynamicToolCalls: f.DynamicToolCalls,
		Usage:            f.Usage,
	}, true
}

func validateDynamicToolName(name string) bool {
	if name == "" || len(name) > 160 || !utf8.ValidString(name) {
		return false
	}
	if toolArgumentSchema(protocol.AgentToolName(name)) != "" || name == string(protocol.AgentToolNameCalculate) {
		return false
	}
	for i, r := range name {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
		valid := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == ':' || r == '.' || r == '_' || r == '-' || r == '/'
		if !valid || (i == 0 && !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))) {
			return false
		}
	}
	return true
}

func normalizeDynamicSchema(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []byte(`{"type":"object","properties":{}}`), nil
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, errTool
	}
	if t, ok := obj["type"]; ok {
		if ts, ok := t.(string); !ok || ts != "object" {
			return nil, errTool
		}
	} else {
		obj["type"] = "object"
	}
	return json.Marshal(obj)
}

func buildDynamicToolInfo(desc DynamicToolDescriptor) (*schema.ToolInfo, []byte, error) {
	if !validateDynamicToolName(desc.Name) {
		return nil, nil, errTool
	}
	normalized, err := normalizeDynamicSchema(desc.InputSchema)
	if err != nil {
		return nil, nil, errTool
	}
	var paramSchema jsonschema.Schema
	if err := json.Unmarshal(normalized, &paramSchema); err != nil {
		return nil, nil, errTool
	}
	info := &schema.ToolInfo{
		Name:        desc.Name,
		Desc:        strings.TrimSpace(desc.Description),
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(&paramSchema),
	}
	return info, normalized, nil
}

func validateDynamicToolsList(descs []DynamicToolDescriptor) ([]DynamicToolDescriptor, error) {
	if len(descs) > maxDynamicTools {
		return nil, errTool
	}
	seen := make(map[string]bool, len(descs))
	out := make([]DynamicToolDescriptor, 0, len(descs))
	for _, d := range descs {
		if !validateDynamicToolName(d.Name) || seen[d.Name] {
			return nil, errTool
		}
		if _, err := normalizeDynamicSchema(d.InputSchema); err != nil {
			return nil, errTool
		}
		seen[d.Name] = true
		out = append(out, d)
	}
	return out, nil
}

func parseDynamicArgumentsObject(raw []byte) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errTool
	}
	val, err := protocol.ParseJSON(trimmed)
	if err != nil {
		return nil, errTool
	}
	obj, ok := val.(map[string]any)
	if !ok || obj == nil {
		return nil, errTool
	}
	return obj, nil
}

func validateDynamicArgumentsAgainstSchema(schemaBytes []byte, argsObj map[string]any) error {
	if len(schemaBytes) == 0 {
		return nil
	}
	var schemaMap map[string]any
	if err := json.Unmarshal(schemaBytes, &schemaMap); err != nil {
		return errTool
	}
	return validateValueAgainstSchemaNode(schemaMap, argsObj, 0)
}

func validateValueAgainstSchemaNode(schemaNode map[string]any, value any, depth int) error {
	if depth > 12 {
		return errTool
	}
	if schemaNode == nil {
		return nil
	}
	if typeName, ok := schemaNode["type"].(string); ok {
		switch typeName {
		case "object":
			obj, ok := value.(map[string]any)
			if !ok || obj == nil {
				return errors.New("expected object")
			}
			if reqRaw, ok := schemaNode["required"].([]any); ok {
				for _, r := range reqRaw {
					if key, ok := r.(string); ok {
						if _, exists := obj[key]; !exists {
							return errors.New("missing required property")
						}
					}
				}
			}
			props, _ := schemaNode["properties"].(map[string]any)
			addlFalse := false
			if ap, ok := schemaNode["additionalProperties"].(bool); ok && !ap {
				addlFalse = true
			}
			for k, v := range obj {
				propRaw, hasProp := props[k]
				if !hasProp {
					if addlFalse {
						return errors.New("additional property not allowed")
					}
					continue
				}
				if propSchema, ok := propRaw.(map[string]any); ok {
					if err := validateValueAgainstSchemaNode(propSchema, v, depth+1); err != nil {
						return err
					}
				}
			}
		case "array":
			arr, ok := value.([]any)
			if !ok {
				return errors.New("expected array")
			}
			if itemSchema, ok := schemaNode["items"].(map[string]any); ok {
				for _, item := range arr {
					if err := validateValueAgainstSchemaNode(itemSchema, item, depth+1); err != nil {
						return err
					}
				}
			}
		case "string":
			if _, ok := value.(string); !ok {
				return errors.New("expected string")
			}
		case "boolean":
			if _, ok := value.(bool); !ok {
				return errors.New("expected boolean")
			}
		case "integer":
			if !isJSONInteger(value) {
				return errors.New("expected integer")
			}
		case "number":
			if !isJSONFiniteNumber(value) {
				return errors.New("expected finite number")
			}
		}
	}
	return nil
}

func isJSONFiniteNumber(v any) bool {
	switch n := v.(type) {
	case float64:
		return !math.IsNaN(n) && !math.IsInf(n, 0)
	case json.Number:
		f, err := n.Float64()
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case int, int64, uint64:
		return true
	default:
		return false
	}
}

func isJSONInteger(v any) bool {
	switch n := v.(type) {
	case float64:
		return !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n
	case json.Number:
		if _, err := n.Int64(); err == nil {
			return true
		}
		f, err := n.Float64()
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f
	case int, int64, uint64:
		return true
	default:
		return false
	}
}
