package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/abworks-dev/aboard-host/pluginsdk/builder"
)

const (
	profileREACleanRoom          = "rea-cleanroom"
	profileCraftAnythingClean    = "craft-anything-cleanroom"
	profileGenericMCPProbe       = "generic-mcp-probe"
	maxCustomProbeTools          = 16
	defaultMaxProbeSteps         = 6
	minMaxProbeSteps       int64 = 1
	maxMaxProbeSteps       int64 = 16
)

type engineProfile struct {
	ID            string
	DisplayName   string
	Summary       string
	CleanTools    []string
	DeepTools     []string
	VerifyTools   []string
	DefaultTarget string
}

var builtinProfiles = map[string]engineProfile{
	profileREACleanRoom: {
		ID:            profileREACleanRoom,
		DisplayName:   "REA Clean-Room Profile",
		Summary:       "只读分析前端包、接口契约与路由结构，严格按 seen/inferred/unknown 分级落盘证据。",
		CleanTools:    []string{"inspect_bundle", "trace_protocol", "list_routes", "extract_schema"},
		DeepTools:     []string{"decompile_module", "inspect_binary"},
		VerifyTools:   []string{},
		DefaultTarget: "bundle",
	},
	profileCraftAnythingClean: {
		ID:            profileCraftAnythingClean,
		DisplayName:   "Craft-Anything Clean-Room Profile",
		Summary:       "只读探查页面 DOM、布局结构、交互流与设计词元，并在 Verify 阶段执行只读一致性检查。",
		CleanTools:    []string{"study_dom", "inspect_layout", "extract_flows", "capture_tokens"},
		DeepTools:     []string{"inspect_runtime_state"},
		VerifyTools:   []string{"check_parity"},
		DefaultTarget: "web_surface",
	},
	profileGenericMCPProbe: {
		ID:            profileGenericMCPProbe,
		DisplayName:   "Generic Read-Only MCP Probe Profile",
		Summary:       "通用只读 MCP 逆向探测 Profile，支持通过 customProbeTools 零代码扩展未来 MCP 逆向服务。",
		CleanTools:    []string{"inspect_structure", "describe_capabilities", "list_surfaces"},
		DeepTools:     []string{},
		VerifyTools:   []string{},
		DefaultTarget: "generic",
	},
}

type reverseOptions struct {
	Profile          string `json:"profile,omitempty"`
	MCPConnectorID   string `json:"mcpConnectorId,omitempty"`
	TargetURL        string `json:"targetUrl,omitempty"`
	CleanRoomOnly    *bool  `json:"cleanRoomOnly,omitempty"`
	AllowDeepMode    *bool  `json:"allowDeepMode,omitempty"`
	MaxProbeSteps    *int   `json:"maxProbeSteps,omitempty"`
	EnableVerifyLoop *bool  `json:"enableVerifyLoop,omitempty"`
	CustomProbeTools string `json:"customProbeTools,omitempty"`
}

func defaultReverseOptions() reverseOptions {
	t, f := true, false
	steps := defaultMaxProbeSteps
	return reverseOptions{
		Profile:          profileREACleanRoom,
		CleanRoomOnly:    &t,
		AllowDeepMode:    &f,
		MaxProbeSteps:    &steps,
		EnableVerifyLoop: &t,
	}
}

func decodeReverseOptions(raw json.RawMessage) (reverseOptions, error) {
	opts := defaultReverseOptions()
	if len(raw) == 0 {
		return opts, nil
	}
	var parsed reverseOptions
	if err := builder.DecodeStrict(raw, &parsed); err != nil {
		return opts, err
	}
	if parsed.Profile != "" {
		opts.Profile = parsed.Profile
	}
	opts.MCPConnectorID = strings.TrimSpace(parsed.MCPConnectorID)
	opts.TargetURL = strings.TrimSpace(parsed.TargetURL)
	if parsed.CleanRoomOnly != nil {
		opts.CleanRoomOnly = parsed.CleanRoomOnly
	}
	if parsed.AllowDeepMode != nil {
		opts.AllowDeepMode = parsed.AllowDeepMode
	}
	if parsed.MaxProbeSteps != nil {
		opts.MaxProbeSteps = parsed.MaxProbeSteps
	}
	if parsed.EnableVerifyLoop != nil {
		opts.EnableVerifyLoop = parsed.EnableVerifyLoop
	}
	opts.CustomProbeTools = strings.TrimSpace(parsed.CustomProbeTools)
	return opts, nil
}

func (o reverseOptions) cleanRoomOnly() bool    { return o.CleanRoomOnly == nil || *o.CleanRoomOnly }
func (o reverseOptions) allowDeepMode() bool    { return o.AllowDeepMode != nil && *o.AllowDeepMode }
func (o reverseOptions) enableVerifyLoop() bool { return o.EnableVerifyLoop == nil || *o.EnableVerifyLoop }
func (o reverseOptions) maxProbeSteps() int {
	if o.MaxProbeSteps == nil || *o.MaxProbeSteps < 1 {
		return defaultMaxProbeSteps
	}
	if *o.MaxProbeSteps > int(maxMaxProbeSteps) {
		return int(maxMaxProbeSteps)
	}
	return *o.MaxProbeSteps
}

var (
	connectorIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	toolNamePattern    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9._:-]{0,127}$`)
)

// forbiddenMutatingTokens catches write, destructive, execution, upload, or
// state-mutating MCP tool names fail-closed.
var forbiddenMutatingTokens = []string{
	"write", "delete", "remove", "drop", "truncate", "destroy", "purge",
	"exec", "execute", "shell", "bash", "cmd", "command", "spawn", "eval",
	"patch", "update", "create", "insert", "upsert", "mutate", "modify", "set_",
	"edit", "apply", "deploy", "publish", "push", "commit", "upload", "send",
	"post_", "put_", "install", "uninstall", "chmod", "chown", "kill", "sudo",
	"bypass", "crack", "exploit", "inject", "steal", "dump_secret",
}

// allowedReadOnlyPrefixes guarantees custom or bound MCP probe tools explicitly
// express read-only observation/inspection semantics.
var allowedReadOnlyPrefixes = []string{
	"inspect", "study", "trace", "list", "get", "read", "describe", "extract",
	"capture", "check", "verify", "analyze", "analyse", "scan", "probe",
	"query", "search", "find", "show", "view", "fetch", "parse", "diff",
	"audit", "summarize", "decompile", "disassemble",
}

// guardReadOnlyMCPTool enforces fail-closed read-only MCP tool admission right
// before any host_call mcp.call_tool dispatch as well as during validation.
func guardReadOnlyMCPTool(toolName string) error {
	name := strings.TrimSpace(toolName)
	if !toolNamePattern.MatchString(name) {
		return builder.NewBuilderError(builder.CodePermissionDenied, fmt.Sprintf("invalid MCP tool name %q", cleanSingleLine(name, 64)))
	}
	low := strings.ToLower(name)
	for _, bad := range forbiddenMutatingTokens {
		if strings.Contains(low, bad) {
			return builder.NewBuilderError(builder.CodePermissionDenied, fmt.Sprintf("write or destructive MCP tool %q is forbidden fail-closed", cleanSingleLine(name, 64)))
		}
	}
	// Strip optional server namespace prefix (e.g., "rea.inspect_bundle" or "craft:study_dom").
	verbPart := low
	if idx := strings.LastIndexAny(low, ".:/"); idx >= 0 && idx+1 < len(low) {
		verbPart = low[idx+1:]
	}
	allowedPrefix := false
	for _, okPrefix := range allowedReadOnlyPrefixes {
		if verbPart == okPrefix || strings.HasPrefix(verbPart, okPrefix+"_") || strings.HasPrefix(verbPart, okPrefix+"-") {
			allowedPrefix = true
			break
		}
	}
	if !allowedPrefix {
		return builder.NewBuilderError(builder.CodePermissionDenied, fmt.Sprintf("MCP tool %q does not match read-only probe allowlist", cleanSingleLine(name, 64)))
	}
	return nil
}

func parseCustomProbeTools(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		name := strings.TrimSpace(p)
		if name == "" {
			continue
		}
		if len(out) >= maxCustomProbeTools {
			return nil, fmt.Errorf("customProbeTools exceeds maximum %d tools", maxCustomProbeTools)
		}
		if err := guardReadOnlyMCPTool(name); err != nil {
			return nil, err
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

func validateTargetURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if builder.ContainsRawCredentialPattern(trimmed) {
		return fmt.Errorf("targetUrl must not contain embedded credentials")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("targetUrl must be a valid https:// URL")
	}
	if u.User != nil {
		return fmt.Errorf("targetUrl must not embed userinfo credentials")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("targetUrl must not target local or internal hosts")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("targetUrl must not target loopback, private, or link-local IP addresses")
		}
	}
	return nil
}

func validateReverseOptionsSemantic(opts reverseOptions) ([]builder.ValidationIssue, []string) {
	var issues []builder.ValidationIssue
	var warnings []string

	if _, ok := builtinProfiles[opts.Profile]; !ok {
		issues = append(issues, builder.ValidationIssue{
			Field:   "profile",
			Code:    "invalid_profile",
			Message: "profile must be one of rea-cleanroom, craft-anything-cleanroom, or generic-mcp-probe",
		})
	}
	if opts.allowDeepMode() && opts.cleanRoomOnly() {
		issues = append(issues, builder.ValidationIssue{
			Field:   "allowDeepMode",
			Code:    "deep_mode_conflict",
			Message: "allowDeepMode cannot be enabled while cleanRoomOnly is true",
		})
	}
	if opts.MCPConnectorID != "" {
		if !connectorIDPattern.MatchString(opts.MCPConnectorID) || strings.Contains(opts.MCPConnectorID, "..") {
			issues = append(issues, builder.ValidationIssue{
				Field:   "mcpConnectorId",
				Code:    "invalid_connector",
				Message: "mcpConnectorId contains unsupported characters",
			})
		}
	}
	if err := validateTargetURL(opts.TargetURL); err != nil {
		issues = append(issues, builder.ValidationIssue{
			Field:   "targetUrl",
			Code:    "invalid_target_url",
			Message: err.Error(),
		})
	}
	if _, err := parseCustomProbeTools(opts.CustomProbeTools); err != nil {
		issues = append(issues, builder.ValidationIssue{
			Field:   "customProbeTools",
			Code:    "write_tool_forbidden",
			Message: cleanSingleLine(err.Error(), 256),
		})
	}
	if opts.Profile == profileGenericMCPProbe && opts.CustomProbeTools == "" && opts.MCPConnectorID == "" {
		warnings = append(warnings, "generic-mcp-probe 未指定 mcpConnectorId 或 customProbeTools，将仅执行脱敏来源与模型分析。")
	}
	if opts.allowDeepMode() && !opts.cleanRoomOnly() {
		warnings = append(warnings, "已请求深度分析模式，运行 Study 时仍需宿主显式授权 deepModeAuthorized=true。")
	}
	return issues, warnings
}

func cleanSingleLine(s string, maxBytes int) string {
	if s == "" {
		return ""
	}
	clean := builder.RedactDiagnosticText(s, maxBytes)
	clean = strings.ReplaceAll(clean, "<", "")
	clean = strings.ReplaceAll(clean, ">", "")
	clean = strings.TrimSpace(clean)
	if maxBytes > 0 && len(clean) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(clean[cut]) {
			cut--
		}
		clean = strings.TrimSpace(clean[:cut])
	}
	return clean
}
