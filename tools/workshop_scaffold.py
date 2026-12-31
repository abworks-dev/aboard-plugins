#!/usr/bin/env python3
"""PluginSpecIR/1 validator and clean-room Go plugin scaffolder for Aboard Plugin Workshop.

Generates offline-buildable, testkit-verified Go plugin skeletons using ONLY
locked SDK archives from sdk/sdk-locks.json for:
  - aboard.tool/2 (pluginsdk/v2)
  - aboard.workflow-provider/1 (pluginsdk/workflowprovider + pluginsdk/v2)
  - aboard.knowledge-provider/1 (pluginsdk/knowledgeprovider + pluginsdk/v2)
"""

from __future__ import annotations

from datetime import datetime, timezone
import json
from pathlib import Path
import re
from typing import Any

from tools import plugin_ctl as ctl
from tools import plugin_scaffold as forge

PLUGIN_SPEC_SCHEMA_VERSION = "plugin-spec/1"
MAX_PLUGIN_SPEC_BYTES = 128 * 1024  # 128 KiB
PROVIDER_TYPE_RE = re.compile(r"^[a-z][a-z0-9]*(?:[.-][a-z][a-z0-9]*)*$")
KEY_NAME_RE = re.compile(r"^[A-Za-z][A-Za-z0-9_.-]{0,63}$")

SUPPORTED_SCAFFOLD_CONTRACTS = (
    "aboard.tool/2",
    ctl.WORKFLOW_PROVIDER_CONTRACT,
    ctl.KNOWLEDGE_PROVIDER_CONTRACT,
)


def _slug_token(plugin_id: str) -> str:
    token = re.sub(r"[^a-z0-9-]+", "-", plugin_id.lower()).strip("-")
    return token or "plugin"


def _provider_type_from_id(plugin_id: str) -> str:
    last = plugin_id.split(".")[-1].lower()
    if PROVIDER_TYPE_RE.fullmatch(last):
        return last
    return "custom"


def _default_tool_actions(plugin_id: str) -> list[dict[str, Any]]:
    prefix = plugin_id.split(".")[-1]
    return [
        {
            "id": f"{prefix}.execute",
            "label": "执行工具动作",
            "scope": "workspace",
            "input": {
                "type": "object",
                "properties": {
                    "text": {"type": "string", "maxLength": 4096},
                },
                "required": ["text"],
                "additionalProperties": False,
            },
            "output": {
                "type": "object",
                "properties": {
                    "ok": {"type": "boolean"},
                    "echo": {"type": "string", "maxLength": 4096},
                },
                "required": ["ok", "echo"],
                "additionalProperties": False,
            },
        }
    ]


def load_and_validate_plugin_spec(spec_path: Path | str) -> dict[str, Any]:
    """Strictly load and validate a PluginSpecIR/1 JSON document offline."""
    path = Path(spec_path)
    ctl.require(path.is_file(), f"PluginSpecIR/1 file not found: {path}")
    raw = path.read_bytes()
    ctl.require(0 < len(raw) <= MAX_PLUGIN_SPEC_BYTES, f"PluginSpecIR/1 file size must be in [1, {MAX_PLUGIN_SPEC_BYTES}]")
    ctl.require(not raw.startswith(b"\xef\xbb\xbf") and b"\x00" not in raw, "PluginSpecIR/1 must be clean UTF-8 without BOM/NUL")
    text = raw.decode("utf-8")
    forge._scan_secrets_in_text(text, str(path.name))
    doc = json.loads(text)
    ctl.require(isinstance(doc, dict), "PluginSpecIR/1 root must be a JSON object")
    forge._scan_secrets_recursive(doc, "pluginSpec")
    ctl.require(
        doc.get("schemaVersion") == PLUGIN_SPEC_SCHEMA_VERSION,
        f"unsupported schemaVersion {doc.get('schemaVersion')!r}; expected {PLUGIN_SPEC_SCHEMA_VERSION!r}",
    )

    ident = doc.get("pluginIdentity")
    ctl.require(isinstance(ident, dict), "PluginSpecIR/1 requires pluginIdentity object")
    pid = str(ident.get("id", "")).strip()
    publisher = str(ident.get("publisher", "")).strip()
    version = str(ident.get("version", "1.0.0")).strip()
    display_name = str(ident.get("displayName") or ident.get("title") or pid).strip()
    summary = str(ident.get("summary") or f"Clean-room Aboard plugin for {display_name}.").strip()
    license_id = str(ident.get("license", "Apache-2.0")).strip()
    source = str(ident.get("source") or f"github.com/{publisher}/{_slug_token(pid)}").strip()

    ctl.require(ctl.ID_PATTERN.fullmatch(pid) is not None and len(pid) <= 96, f"invalid pluginIdentity.id {pid!r}")
    ctl.require(ctl.ID_PATTERN.fullmatch(publisher) is not None and pid.startswith(publisher + "."), f"pluginIdentity.id {pid!r} must start with '{publisher}.'")
    ctl.require(ctl.SEMVER_PATTERN.fullmatch(version) is not None, f"invalid pluginIdentity.version {version!r}")
    ctl.require(1 <= len(display_name) <= 160 and 1 <= len(summary) <= 2048, "invalid pluginIdentity displayName/summary")
    ctl.require(1 <= len(license_id) <= 160, "invalid pluginIdentity.license")
    forge._check_no_path_traversal(source, "pluginIdentity.source", allow_slash=True)

    contracts_doc = doc.get("contracts")
    ctl.require(isinstance(contracts_doc, dict), "PluginSpecIR/1 requires contracts object")
    raw_domains = contracts_doc.get("domains") or []
    raw_actions = contracts_doc.get("actions") or []
    ctl.require(isinstance(raw_domains, list) and isinstance(raw_actions, list), "contracts.domains and contracts.actions must be arrays")

    primary_contract = "aboard.tool/2"
    domain_contracts = [str(d.get("contract", "")) for d in raw_domains if isinstance(d, dict)]
    if ctl.KNOWLEDGE_PROVIDER_CONTRACT in domain_contracts:
        primary_contract = ctl.KNOWLEDGE_PROVIDER_CONTRACT
    elif ctl.WORKFLOW_PROVIDER_CONTRACT in domain_contracts:
        primary_contract = ctl.WORKFLOW_PROVIDER_CONTRACT
    elif domain_contracts:
        raise ctl.GuardError(
            f"scaffold --spec currently supports {list(SUPPORTED_SCAFFOLD_CONTRACTS)}; got {domain_contracts}"
        )

    default_category = {
        "aboard.tool/2": "business",
        ctl.WORKFLOW_PROVIDER_CONTRACT: "workflow-integration",
        ctl.KNOWLEDGE_PROVIDER_CONTRACT: "knowledge-capability",
    }[primary_contract]
    category = str(ident.get("category") or default_category).strip()
    ctl.require(category in ctl.ALLOWED_CATEGORIES, f"invalid pluginIdentity.category {category!r}")

    validated_actions: list[dict[str, Any]] = []
    if primary_contract == "aboard.tool/2":
        action_src = raw_actions if raw_actions else _default_tool_actions(pid)
        for idx, act in enumerate(action_src):
            if isinstance(act, str):
                aid = act.strip()
                ctl.require(ctl.ID_PATTERN.fullmatch(aid) is not None, f"invalid action id {aid!r}")
                validated_actions.append(
                    {
                        "id": aid,
                        "label": aid,
                        "scope": "workspace",
                        "input": {
                            "type": "object",
                            "properties": {
                                "text": {"type": "string", "maxLength": 4096},
                            },
                            "required": ["text"],
                            "additionalProperties": False,
                        },
                        "output": {
                            "type": "object",
                            "properties": {
                                "ok": {"type": "boolean"},
                                "echo": {"type": "string", "maxLength": 4096},
                            },
                            "required": ["ok", "echo"],
                            "additionalProperties": False,
                        },
                    }
                )
                continue
            ctl.require(isinstance(act, dict), f"contracts.actions[{idx}] must be an action ID string or object")
            aid = str(act.get("id", "")).strip()
            alabel = str(act.get("label") or aid).strip()
            ascope = str(act.get("scope") or "workspace").strip()
            ctl.require(ctl.ID_PATTERN.fullmatch(aid) is not None, f"invalid action id {aid!r}")
            ctl.require(ascope in ctl.ALLOWED_DOMAIN_SCOPES, f"invalid action scope {ascope!r}")
            in_schema = forge.validate_closed_schema(act["input"], f"contracts.actions[{idx}].input")
            out_schema = forge.validate_closed_schema(act["output"], f"contracts.actions[{idx}].output")
            validated_actions.append(
                {
                    "id": aid,
                    "label": alabel,
                    "scope": ascope,
                    "input": in_schema,
                    "output": out_schema,
                }
            )

    sec = doc.get("securityEnvelope") or {}
    ctl.require(isinstance(sec, dict), "securityEnvelope must be an object")
    perms_in = sec.get("permissions") or {}
    ctl.require(isinstance(perms_in, dict), "securityEnvelope.permissions must be an object")
    network_flag = bool(perms_in.get("network", primary_contract != "aboard.tool/2"))
    storage_list = list(perms_in.get("storage") or [])
    ctl.require(all(x in ("kv", "files") for x in storage_list) and len(set(storage_list)) == len(storage_list), "invalid permissions.storage")
    decl_data = perms_in.get("declarativeData")
    if decl_data is not None:
        ctl.require(isinstance(decl_data, dict) and set(decl_data.keys()) <= {"read", "writeCas", "mediaRead"}, "invalid declarativeData")
        ctl.require(any(decl_data.get(k) is True for k in ("read", "writeCas", "mediaRead")), "declarativeData must enable at least one flag")

    max_frame = int(sec.get("maxFrameBytes") or (4 << 20 if primary_contract != "aboard.tool/2" else 2 << 20))
    ctl.require(4096 <= max_frame <= (32 << 20), "maxFrameBytes out of bounds [4096, 33554432]")

    secret_fields_in = sec.get("secretFields") or []
    secret_fields: list[dict[str, Any]] = []
    if secret_fields_in:
        for sf in secret_fields_in:
            ctl.require(isinstance(sf, dict), "secretFields entry must be an object")
            key = str(sf.get("key", "")).strip()
            label = str(sf.get("label") or key).strip()
            ctl.require(KEY_NAME_RE.fullmatch(key) is not None, f"invalid secretField key {key!r}")
            secret_fields.append({"key": key, "label": label, "required": bool(sf.get("required", True))})
    elif primary_contract != "aboard.tool/2":
        secret_fields = [{"key": "apiKey", "label": f"{display_name} API Key", "required": True}]

    compliance = doc.get("compliance")
    if compliance is not None:
        ctl.require(isinstance(compliance, dict), "compliance must be an object")
        ctl.require(
            compliance.get("upstreamCodeCopied") is not True,
            "clean-room guard violation: compliance.upstreamCodeCopied must be false",
        )

    mr = sec.get("managedRuntime")
    if mr is not None:
        ctl.require(isinstance(mr, dict), "securityEnvelope.managedRuntime must be an object")
        ctl.require(
            mr.get("loopbackOnly") is True,
            "securityEnvelope.managedRuntime.loopbackOnly must be true",
        )

    has_ui = bool(contracts_doc.get("hasUiApp", False) or contracts_doc.get("uiAppSpec"))
    ui_spec = contracts_doc.get("uiAppSpec") or {}
    if has_ui:
        ctl.require(isinstance(ui_spec, dict), "contracts.uiAppSpec must be an object")

    upstream = doc.get("upstreamBaseline")
    upstream_watch: dict[str, Any] | None = None
    if isinstance(upstream, dict) and upstream.get("sourceUrl"):
        schedule = str(upstream.get("watchSchedule") or "weekly").strip()
        if schedule not in ctl.ALLOWED_UPSTREAM_WATCH_SCHEDULES:
            schedule = "weekly"
        upstream_watch = {
            "sourceUrl": str(upstream["sourceUrl"]).strip(),
            "upstreamLicense": str(upstream.get("upstreamLicense") or license_id).strip(),
            "pinnedVersion": str(upstream.get("pinnedVersion") or version).strip(),
            "schedule": schedule,
        }
        if upstream.get("apiSpecRef"):
            upstream_watch["apiSpecRef"] = str(upstream["apiSpecRef"]).strip()

    return {
        "id": pid,
        "publisher": publisher,
        "version": version,
        "category": category,
        "displayName": display_name,
        "summary": summary,
        "license": license_id,
        "source": source,
        "primaryContract": primary_contract,
        "providerType": _provider_type_from_id(pid),
        "actions": validated_actions,
        "network": network_flag,
        "storage": storage_list,
        "declarativeData": decl_data,
        "maxFrameBytes": max_frame,
        "secretFields": secret_fields,
        "hasUiApp": has_ui,
        "uiAppSpec": ui_spec,
        "upstreamWatch": upstream_watch,
        "topologyMode": str(contracts_doc.get("topologyMode") or ("multi_dataset" if primary_contract == ctl.KNOWLEDGE_PROVIDER_CONTRACT else "multi_flow")),
        "citationGuarantee": str(contracts_doc.get("citationGuarantee") or "external_clue"),
    }


def _render_ui_html(display_name: str, plugin_id: str) -> str:
    safe_title = display_name.replace("<", "").replace(">", "")
    return f"""<style>
  body {{ font-family: system-ui, sans-serif; margin: 0; padding: 16px; background: #ffffff; color: #111827; }}
  .card {{ border: 1px solid #e5e7eb; border-radius: 8px; padding: 16px; }}
  h1 {{ font-size: 16px; margin: 0 0 8px; }}
  p {{ font-size: 13px; color: #4b5563; margin: 0; }}
</style>
<main class="card">
  <h1>{safe_title}</h1>
  <p>Isolated UI App for {plugin_id} (offline CSP compliant).</p>
</main>
"""


def _render_knowledge_provider_go(spec: dict[str, Any]) -> tuple[str, str]:
    ptype = json.dumps(spec["providerType"])
    dname = json.dumps(spec["displayName"], ensure_ascii=False)
    desc = json.dumps(spec["summary"], ensure_ascii=False)
    secret_key = spec["secretFields"][0]["key"]
    secret_key_q = json.dumps(secret_key)
    secret_label_q = json.dumps(spec["secretFields"][0]["label"], ensure_ascii=False)
    max_frame = int(spec["maxFrameBytes"])
    ui_cap = "\n\t\t\tkp.CapabilityUIApp," if spec["hasUiApp"] else ""

    main_go = f"""package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/egress"
)

const (
	maxFrameBytes = {max_frame}
	maxBodyBytes  = 2 << 20
	secretKeyName = {secret_key_q}
)

type providerConfig struct {{
	BaseURL           string `json:"baseUrl"`
	AllowLoopbackHTTP bool   `json:"allowLoopbackHttp,omitempty"`
}}

type scaffoldKnowledgeProvider struct {{
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
	now         func() time.Time
}}

var (
	_ kp.Provider      = (*scaffoldKnowledgeProvider)(nil)
	_ kp.DatasetLister = (*scaffoldKnowledgeProvider)(nil)
)

func newScaffoldProvider() *scaffoldKnowledgeProvider {{
	return &scaffoldKnowledgeProvider{{now: time.Now}}
}}

func (p *scaffoldKnowledgeProvider) Describe() kp.ProviderDescriptor {{
	return kp.ProviderDescriptor{{
		Contract:          kp.Contract,
		ProviderType:      {ptype},
		DisplayName:       {dname},
		Description:       {desc},
		TopologyMode:      kp.TopologyMultiDataset,
		CitationGuarantee: kp.CitationGuaranteeExternalClue,
		Capabilities: []kp.Capability{{
			kp.CapabilityListDatasets,{ui_cap}
		}},
		ConnectionConfigSchema: kp.OptionsSchema{{
			Type: "object",
			Properties: map[string]kp.OptionProperty{{
				"baseUrl": {{
					Type:        "string",
					Title:       "服务地址",
					Description: "目标知识库服务根地址（默认仅允许公网 HTTPS）。",
					Placeholder: "https://kb.example.com",
					MaxLength:   2048,
					UIWidget:    kp.WidgetURL,
					Order:       1,
				}},
				"allowLoopbackHttp": {{
					Type:        "boolean",
					Title:       "允许本机回环 HTTP",
					Description: "仅用于本机自托管或本地联调（127.0.0.1 / ::1）。",
					Default:     false,
					UIWidget:    kp.WidgetSwitch,
					Order:       2,
				}},
			}},
			Required:             []string{{"baseUrl"}},
			AdditionalProperties: false,
		}},
		SecretFields: []kp.FieldSpec{{
			{{
				Key:      secretKeyName,
				Label:    {secret_label_q},
				Type:     "secret",
				Required: true,
				UIWidget: kp.WidgetPassword,
			}},
		}},
	}}
}}

func validSecret(v string) bool {{
	return v != "" && len(v) <= 4096 && utf8.ValidString(v) && strings.TrimSpace(v) == v &&
		!strings.ContainsAny(v, " \\t\\r\\n") &&
		strings.IndexFunc(v, func(r rune) bool {{ return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }}) < 0
}}

func (p *scaffoldKnowledgeProvider) ValidateConnection(_ context.Context, req kp.ValidateConnectionRequest) (kp.ValidateConnectionResult, error) {{
	var cfg providerConfig
	if err := kp.DecodeStrictWithLimit(req.Config, &cfg, maxFrameBytes); err != nil {{
		return kp.ValidateConnectionResult{{
			Valid:  false,
			Issues: []kp.ValidationIssue{{{{Field: "config", Code: "invalid_format", Message: "invalid connection config"}}}},
		}}, nil
	}}
	var issues []kp.ValidationIssue
	if _, _, err := egress.ParseEndpointURL(strings.TrimSpace(cfg.BaseURL), cfg.AllowLoopbackHTTP); err != nil {{
		code := "invalid_url"
		if errors.Is(err, egress.ErrSSRFBlocked) {{
			code = "blocked_endpoint"
		}}
		issues = append(issues, kp.ValidationIssue{{Field: "baseUrl", Code: code, Message: "endpoint rejected by SSRF/URL policy"}})
	}}
	if !req.HasSecret(secretKeyName) {{
		issues = append(issues, kp.ValidationIssue{{Field: secretKeyName, Code: "required", Message: "required API secret missing"}})
	}} else if raw, ok := req.Secrets[secretKeyName]; ok && !validSecret(raw) {{
		issues = append(issues, kp.ValidationIssue{{Field: secretKeyName, Code: "invalid_secret", Message: "invalid secret format"}})
	}}
	return kp.ValidateConnectionResult{{Valid: len(issues) == 0, Issues: issues}}, nil
}}

func (p *scaffoldKnowledgeProvider) newClient(rawCfg json.RawMessage, secrets map[string]string, proxyURL string) (*egress.Client, string, error) {{
	var cfg providerConfig
	if err := kp.DecodeStrictWithLimit(rawCfg, &cfg, maxFrameBytes); err != nil {{
		return nil, "", kp.NewProviderError(kp.CodeInvalidInput, "invalid config")
	}}
	apiKey := secrets[secretKeyName]
	if !validSecret(apiKey) {{
		return nil, "", kp.NewProviderError(kp.CodeInvalidInput, "invalid or missing secret")
	}}
	client, err := egress.NewClient(egress.Config{{
		BaseURL:           strings.TrimSpace(cfg.BaseURL),
		AllowLoopbackHTTP: cfg.AllowLoopbackHTTP,
		ProxyURL:          proxyURL,
		Timeout:           20 * time.Second,
		Secrets:           secrets,
		LookupNetIP:       p.lookupNetIP,
		DialRaw:           p.dialRaw,
	}})
	if err != nil {{
		if errors.Is(err, egress.ErrSSRFBlocked) {{
			return nil, "", kp.NewProviderError(kp.CodeSSRFBlocked, "endpoint blocked by SSRF boundary")
		}}
		return nil, "", kp.NewProviderError(kp.CodeInvalidInput, "cannot build egress client")
	}}
	return client, apiKey, nil
}}

func (p *scaffoldKnowledgeProvider) TestConnection(ctx context.Context, req kp.TestConnectionRequest) (kp.TestConnectionResult, error) {{
	c, apiKey, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {{
		return kp.TestConnectionResult{{}}, err
	}}
	started := time.Now().UTC()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.EndpointURL("/datasets", nil), nil)
	if err != nil {{
		return kp.TestConnectionResult{{}}, kp.NewProviderError(kp.CodeInvalidInput, "invalid request")
	}}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	res, err := c.Do(httpReq)
	if err != nil {{
		return kp.TestConnectionResult{{OK: false, ErrorCode: kp.CodeUnavailable, ErrorSummary: "upstream unreachable", Retryable: true}}, nil
	}}
	_, _ = c.ReadBody(res, 16<<10)
	if res.StatusCode < 200 || res.StatusCode >= 300 {{
		return kp.TestConnectionResult{{OK: false, ErrorCode: kp.CodeAuthFailed, ErrorSummary: fmt.Sprintf("HTTP %d", res.StatusCode)}}, nil
	}}
	return kp.TestConnectionResult{{OK: true, Summary: "connected", LatencyMS: max(time.Since(started).Milliseconds(), 0)}}, nil
}}

func (p *scaffoldKnowledgeProvider) ListDatasets(ctx context.Context, req kp.ListDatasetsRequest) (kp.ListDatasetsResult, error) {{
	c, apiKey, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {{
		return kp.ListDatasetsResult{{}}, err
	}}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.EndpointURL("/datasets", nil), nil)
	if err != nil {{
		return kp.ListDatasetsResult{{}}, kp.NewProviderError(kp.CodeInvalidInput, "invalid request")
	}}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	res, err := c.Do(httpReq)
	if err != nil {{
		return kp.ListDatasetsResult{{}}, kp.NewProviderError(kp.CodeUnavailable, "upstream request failed")
	}}
	raw, err := c.ReadBody(res, maxBodyBytes)
	if err != nil || res.StatusCode != http.StatusOK {{
		return kp.ListDatasetsResult{{}}, kp.NewProviderError(kp.CodeUnavailable, "failed reading dataset catalog")
	}}
	var body struct {{
		Datasets []struct {{
			ID   string `json:"id"`
			Name string `json:"name"`
		}} `json:"datasets"`
	}}
	if err := json.Unmarshal(raw, &body); err != nil {{
		return kp.ListDatasetsResult{{}}, kp.NewProviderError(kp.CodeUnavailable, "malformed dataset catalog")
	}}
	out := make([]kp.DatasetSummary, 0, len(body.Datasets))
	for _, ds := range body.Datasets {{
		if ds.ID != "" && ds.Name != "" {{
			out = append(out, kp.DatasetSummary{{DatasetRef: ds.ID, Name: ds.Name}})
		}}
	}}
	return kp.ListDatasetsResult{{Datasets: out}}, nil
}}

func (p *scaffoldKnowledgeProvider) Retrieve(ctx context.Context, req kp.RetrieveRequest) (kp.RetrieveResult, error) {{
	c, apiKey, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {{
		return kp.RetrieveResult{{}}, err
	}}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.EndpointURL("/retrieve", nil), strings.NewReader(`{{"query":""}}`))
	if err != nil {{
		return kp.RetrieveResult{{}}, kp.NewProviderError(kp.CodeInvalidInput, "invalid retrieve request")
	}}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	res, err := c.Do(httpReq)
	if err != nil {{
		return kp.RetrieveResult{{}}, kp.NewProviderError(kp.CodeUnavailable, "retrieve failed")
	}}
	raw, err := c.ReadBody(res, maxBodyBytes)
	if err != nil || res.StatusCode != http.StatusOK {{
		return kp.RetrieveResult{{}}, kp.NewProviderError(kp.CodeUnavailable, "retrieve response rejected")
	}}
	var body struct {{
		Hits []struct {{
			DocumentID string  `json:"documentId"`
			ChunkID    string  `json:"chunkId"`
			Title      string  `json:"title"`
			Snippet    string  `json:"snippet"`
			Score      float64 `json:"score"`
		}} `json:"hits"`
	}}
	if err := json.Unmarshal(raw, &body); err != nil {{
		return kp.RetrieveResult{{}}, kp.NewProviderError(kp.CodeUnavailable, "malformed retrieve payload")
	}}
	hits := make([]kp.RetrievalHit, 0, len(body.Hits))
	for i, h := range body.Hits {{
		if i >= req.TopK {{
			break
		}}
		hits = append(hits, kp.RetrievalHit{{
			Rank:          i,
			DatasetRef:    req.DatasetRef,
			DocumentID:    h.DocumentID,
			ChunkID:       h.ChunkID,
			Title:         h.Title,
			Snippet:       h.Snippet,
			Score:         h.Score,
			CitationTrust: kp.CitationTrustUnverifiedClue,
		}})
	}}
	return kp.RetrieveResult{{ProviderType: {ptype}, DatasetRef: req.DatasetRef, Hits: hits}}, nil
}}

func main() {{
	if len(os.Args) != 1 {{
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}}
	if err := kp.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, newScaffoldProvider(), kp.ServeOptions{{MaxFrameBytes: maxFrameBytes}}); err != nil {{
		fmt.Fprintln(os.Stderr, "knowledge provider worker failed")
		os.Exit(1)
	}}
}}
"""

    main_test_go = f"""package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	kp "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/testkit"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const testFixtureKey = "fixture-kb-secret-token-1234"

func TestScaffoldKnowledgeProviderCompliance(t *testing.T) {{
	raw, err := os.ReadFile("manifest.json")
	if err != nil {{
		t.Fatal(err)
	}}
	var m sdk.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {{
		t.Fatal(err)
	}}
	m.Platform = sdk.PlatformWindowsAMD64
	if err := m.Validate(); err != nil {{
		t.Fatalf("manifest.json invalid: %v", err)
	}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {{
		if r.Header.Get("Authorization") != "Bearer "+testFixtureKey {{
			w.WriteHeader(http.StatusUnauthorized)
			return
		}}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {{
		case "/datasets":
			_, _ = io.WriteString(w, `{{"datasets":[{{"id":"ds-1","name":"Demo KB"}}]}}`)
		case "/retrieve":
			_, _ = io.WriteString(w, `{{"hits":[{{"documentId":"doc-1","chunkId":"chk-1","title":"Demo","snippet":"Matched snippet","score":0.88}}]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}}
	}}))
	defer srv.Close()

	validCfg, _ := json.Marshal(providerConfig{{BaseURL: srv.URL, AllowLoopbackHTTP: true}})
	invalidCfg, _ := json.Marshal(providerConfig{{BaseURL: "http://169.254.169.254", AllowLoopbackHTTP: true}})

	testkit.RunComplianceSuite(t, newScaffoldProvider(), testkit.ComplianceOptions{{
		ValidConfig:     validCfg,
		InvalidConfig:   invalidCfg,
		SecretKeys:      []string{{secretKeyName}},
		Secrets:         map[string]string{{secretKeyName: testFixtureKey}},
		DatasetRef:      "ds-1",
		Query:           "demo",
		TopK:            5,
		ExchangeOptions: kp.ExchangeOptions{{MaxFrameBytes: maxFrameBytes, SecretValues: map[string]string{{secretKeyName: testFixtureKey}}}},
	}})
}}
"""
    return main_go, main_test_go


def _render_workflow_provider_go(spec: dict[str, Any]) -> tuple[str, str]:
    ptype = json.dumps(spec["providerType"])
    dname = json.dumps(spec["displayName"], ensure_ascii=False)
    desc = json.dumps(spec["summary"], ensure_ascii=False)
    secret_key = spec["secretFields"][0]["key"]
    secret_key_q = json.dumps(secret_key)
    secret_label_q = json.dumps(spec["secretFields"][0]["label"], ensure_ascii=False)
    max_frame = int(spec["maxFrameBytes"])
    ui_cap = "\n\t\t\twp.CapabilityUIApp," if spec["hasUiApp"] else ""

    main_go = f"""package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/egress"
)

const (
	maxFrameBytes = {max_frame}
	maxBodyBytes  = 2 << 20
	secretKeyName = {secret_key_q}
)

type providerConfig struct {{
	BaseURL           string `json:"baseUrl"`
	AllowLoopbackHTTP bool   `json:"allowLoopbackHttp,omitempty"`
}}

type scaffoldWorkflowProvider struct {{
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
}}

var _ wp.Provider = (*scaffoldWorkflowProvider)(nil)

func newScaffoldProvider() *scaffoldWorkflowProvider {{
	return &scaffoldWorkflowProvider{{}}
}}

func (p *scaffoldWorkflowProvider) Describe() wp.ProviderDescriptor {{
	return wp.ProviderDescriptor{{
		Contract:     wp.Contract,
		ProviderType: {ptype},
		DisplayName:  {dname},
		Description:  {desc},
		TopologyMode: wp.TopologyMultiFlow,
		Capabilities: []wp.Capability{{
			wp.CapabilityIdempotencyKey,{ui_cap}
		}},
		DispatchModes: []wp.DispatchMode{{wp.DispatchSync}},
		ConnectionConfigSchema: wp.OptionsSchema{{
			Type: "object",
			Properties: map[string]wp.OptionProperty{{
				"baseUrl": {{
					Type:        "string",
					Title:       "服务地址",
					Description: "目标工作流服务根地址（默认仅允许公网 HTTPS）。",
					Placeholder: "https://workflow.example.com",
					MaxLength:   2048,
					UIWidget:    wp.WidgetURL,
					Order:       1,
				}},
				"allowLoopbackHttp": {{
					Type:        "boolean",
					Title:       "允许本机回环 HTTP",
					Description: "仅用于本机自托管或本地联调（127.0.0.1 / ::1）。",
					Default:     false,
					UIWidget:    wp.WidgetSwitch,
					Order:       2,
				}},
			}},
			Required:             []string{{"baseUrl"}},
			AdditionalProperties: false,
		}},
		SecretFields: []wp.FieldSpec{{
			{{
				Key:      secretKeyName,
				Label:    {secret_label_q},
				Type:     "secret",
				Required: true,
				UIWidget: wp.WidgetPassword,
			}},
		}},
	}}
}}

func validSecret(v string) bool {{
	return v != "" && len(v) <= 4096 && utf8.ValidString(v) && strings.TrimSpace(v) == v &&
		!strings.ContainsAny(v, " \\t\\r\\n") &&
		strings.IndexFunc(v, func(r rune) bool {{ return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }}) < 0
}}

func (p *scaffoldWorkflowProvider) ValidateConnection(_ context.Context, req wp.ValidateConnectionRequest) (wp.ValidateConnectionResult, error) {{
	var cfg providerConfig
	if err := wp.DecodeStrictWithLimit(req.Config, &cfg, maxFrameBytes); err != nil {{
		return wp.ValidateConnectionResult{{
			Valid:  false,
			Issues: []wp.ValidationIssue{{{{Field: "config", Code: "invalid_format", Message: "invalid connection config"}}}},
		}}, nil
	}}
	var issues []wp.ValidationIssue
	if _, _, err := egress.ParseEndpointURL(strings.TrimSpace(cfg.BaseURL), cfg.AllowLoopbackHTTP); err != nil {{
		code := "invalid_url"
		if errors.Is(err, egress.ErrSSRFBlocked) {{
			code = "blocked_endpoint"
		}}
		issues = append(issues, wp.ValidationIssue{{Field: "baseUrl", Code: code, Message: "endpoint rejected by SSRF/URL policy"}})
	}}
	if !req.HasSecret(secretKeyName) {{
		issues = append(issues, wp.ValidationIssue{{Field: secretKeyName, Code: "required", Message: "required API secret missing"}})
	}} else if raw, ok := req.Secrets[secretKeyName]; ok && !validSecret(raw) {{
		issues = append(issues, wp.ValidationIssue{{Field: secretKeyName, Code: "invalid_secret", Message: "invalid secret format"}})
	}}
	return wp.ValidateConnectionResult{{Valid: len(issues) == 0, Issues: issues}}, nil
}}

func (p *scaffoldWorkflowProvider) newClient(rawCfg json.RawMessage, secrets map[string]string, proxyURL string) (*egress.Client, string, error) {{
	var cfg providerConfig
	if err := wp.DecodeStrictWithLimit(rawCfg, &cfg, maxFrameBytes); err != nil {{
		return nil, "", wp.NewProviderError(wp.CodeInvalidInput, "invalid config")
	}}
	apiKey := secrets[secretKeyName]
	if !validSecret(apiKey) {{
		return nil, "", wp.NewProviderError(wp.CodeInvalidInput, "invalid or missing secret")
	}}
	client, err := egress.NewClient(egress.Config{{
		BaseURL:           strings.TrimSpace(cfg.BaseURL),
		AllowLoopbackHTTP: cfg.AllowLoopbackHTTP,
		ProxyURL:          proxyURL,
		Timeout:           20 * time.Second,
		Secrets:           secrets,
		LookupNetIP:       p.lookupNetIP,
		DialRaw:           p.dialRaw,
	}})
	if err != nil {{
		if errors.Is(err, egress.ErrSSRFBlocked) {{
			return nil, "", wp.NewProviderError(wp.CodeSSRFBlocked, "endpoint blocked by SSRF boundary")
		}}
		return nil, "", wp.NewProviderError(wp.CodeInvalidInput, "cannot build egress client")
	}}
	return client, apiKey, nil
}}

func (p *scaffoldWorkflowProvider) TestConnection(ctx context.Context, req wp.TestConnectionRequest) (wp.TestConnectionResult, error) {{
	c, apiKey, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {{
		return wp.TestConnectionResult{{}}, err
	}}
	started := time.Now().UTC()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.EndpointURL("/health", nil), nil)
	if err != nil {{
		return wp.TestConnectionResult{{}}, wp.NewProviderError(wp.CodeInvalidInput, "invalid request")
	}}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	res, err := c.Do(httpReq)
	if err != nil {{
		return wp.TestConnectionResult{{OK: false, ErrorCode: wp.CodeUnavailable, ErrorSummary: "upstream unreachable", Retryable: true}}, nil
	}}
	_, _ = c.ReadBody(res, 16<<10)
	if res.StatusCode < 200 || res.StatusCode >= 300 {{
		return wp.TestConnectionResult{{OK: false, ErrorCode: wp.CodeAuthFailed, ErrorSummary: fmt.Sprintf("HTTP %d", res.StatusCode)}}, nil
	}}
	return wp.TestConnectionResult{{OK: true, Summary: "connected", LatencyMS: max(time.Since(started).Milliseconds(), 0)}}, nil
}}

func (p *scaffoldWorkflowProvider) StartRun(ctx context.Context, req wp.StartRunRequest) (wp.RunReceipt, error) {{
	c, apiKey, err := p.newClient(req.Config, req.Secrets, req.ProxyURL)
	if err != nil {{
		return wp.RunReceipt{{}}, err
	}}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.EndpointURL("/runs", nil), strings.NewReader(`{{}}`))
	if err != nil {{
		return wp.RunReceipt{{}}, wp.NewProviderError(wp.CodeInvalidInput, "invalid start_run request")
	}}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Idempotency-Key", req.IdempotencyKey)
	res, err := c.Do(httpReq)
	if err != nil {{
		return wp.RunReceipt{{
			Status:       wp.StatusUnknown,
			WorkflowRef:  req.WorkflowRef,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: "upstream outcome unknown; do not retry automatically",
			Retryable:    false,
		}}, nil
	}}
	raw, readErr := c.ReadBody(res, maxBodyBytes)
	if readErr != nil || res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {{
		return wp.RunReceipt{{
			Status:       wp.StatusUnknown,
			WorkflowRef:  req.WorkflowRef,
			ErrorCode:    wp.CodeUnavailable,
			ErrorSummary: "ambiguous upstream response; remote outcome unknown",
			Retryable:    false,
		}}, nil
	}}
	if res.StatusCode < 200 || res.StatusCode >= 300 {{
		return wp.RunReceipt{{
			Status:       wp.StatusFailed,
			WorkflowRef:  req.WorkflowRef,
			ErrorCode:    wp.CodeInvalidInput,
			ErrorSummary: fmt.Sprintf("HTTP %d", res.StatusCode),
			Retryable:    false,
		}}, nil
	}}
	var body struct {{
		RunID string `json:"runId"`
	}}
	_ = json.Unmarshal(raw, &body)
	if body.RunID == "" {{
		body.RunID = "run-1"
	}}
	return wp.RunReceipt{{
		Status:        wp.StatusSucceeded,
		ExternalRunID: body.RunID,
		WorkflowRef:   req.WorkflowRef,
		Outputs:       json.RawMessage(`{{"ok":true}}`),
	}}, nil
}}

func main() {{
	if len(os.Args) != 1 {{
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}}
	if err := wp.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, newScaffoldProvider(), wp.ServeOptions{{MaxFrameBytes: maxFrameBytes}}); err != nil {{
		fmt.Fprintln(os.Stderr, "workflow provider worker failed")
		os.Exit(1)
	}}
}}
"""

    main_test_go = f"""package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/testkit"
)

const testFixtureKey = "fixture-wf-secret-token-5678"

func TestScaffoldWorkflowProviderCompliance(t *testing.T) {{
	raw, err := os.ReadFile("manifest.json")
	if err != nil {{
		t.Fatal(err)
	}}
	var m sdk.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {{
		t.Fatal(err)
	}}
	m.Platform = sdk.PlatformWindowsAMD64
	if err := m.Validate(); err != nil {{
		t.Fatalf("manifest.json invalid: %v", err)
	}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {{
		if r.Header.Get("Authorization") != "Bearer "+testFixtureKey {{
			w.WriteHeader(http.StatusUnauthorized)
			return
		}}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {{
		case "/health":
			_, _ = io.WriteString(w, `{{"ok":true}}`)
		case "/runs":
			_, _ = io.WriteString(w, `{{"runId":"run-ok-1"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}}
	}}))
	defer srv.Close()

	validCfg, _ := json.Marshal(providerConfig{{BaseURL: srv.URL, AllowLoopbackHTTP: true}})
	invalidCfg, _ := json.Marshal(providerConfig{{BaseURL: "http://169.254.169.254", AllowLoopbackHTTP: true}})

	testkit.RunComplianceSuite(t, newScaffoldProvider(), testkit.ComplianceOptions{{
		ValidConfig:     validCfg,
		InvalidConfig:   invalidCfg,
		SecretKeys:      []string{{secretKeyName}},
		Secrets:         map[string]string{{secretKeyName: testFixtureKey}},
		WorkflowRef:     "wf-1",
		Inputs:          json.RawMessage(`{{"input":"demo"}}`),
		Dispatch:        wp.DispatchSync,
		ExchangeOptions: wp.ExchangeOptions{{MaxFrameBytes: maxFrameBytes, SecretValues: map[string]string{{secretKeyName: testFixtureKey}}}},
	}})
}}
"""
    return main_go, main_test_go


def _render_tool_go(spec: dict[str, Any]) -> tuple[str, str, list[dict[str, Any]]]:
    actions = spec["actions"]
    templates: dict[str, dict[str, Any]] = {}
    vectors: list[dict[str, Any]] = []
    for act in actions:
        sample_in = forge._sample_object_for_schema(act["input"])
        sample_out = forge._sample_object_for_schema(act["output"])
        templates[act["id"]] = sample_out
        vectors.append({"action": act["id"], "input": sample_in, "output": sample_out})

    max_frame = int(spec["maxFrameBytes"])
    handler_entries: list[str] = []
    for act in actions:
        out_json = json.dumps(templates[act["id"]], ensure_ascii=False, separators=(",", ":"))
        handler_entries.append(
            f'\t{json.dumps(act["id"])}: func(_ context.Context, input json.RawMessage) (json.RawMessage, error) {{\n'
            f'\t\tvar req map[string]any\n'
            f'\t\tif err := sdk.DecodeStrict(input, &req); err != nil {{\n'
            f'\t\t\treturn nil, sdk.NewToolError(sdk.CodeInvalidInput, "invalid action input")\n'
            f'\t\t}}\n'
            f'\t\treturn json.RawMessage({json.dumps(out_json)}), nil\n'
            f'\t}},'
        )
    handlers_str = "\n".join(handler_entries)
    first_action = json.dumps(actions[0]["id"])
    first_in = json.dumps(json.dumps(vectors[0]["input"], ensure_ascii=False, separators=(",", ":")))

    main_go = f"""package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

var handlers = map[string]sdk.Handler{{
{handlers_str}
}}

func main() {{
	if len(os.Args) != 1 {{
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}}
	if err := sdk.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, handlers, sdk.ServeOptions{{
		MaxFrameBytes: {max_frame},
	}}); err != nil {{
		fmt.Fprintln(os.Stderr, "tool worker failed")
		os.Exit(1)
	}}
}}
"""

    main_test_go = f"""package main

import (
	"encoding/json"
	"os"
	"testing"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func TestScaffoldToolManifestAndHandler(t *testing.T) {{
	raw, err := os.ReadFile("manifest.json")
	if err != nil {{
		t.Fatal(err)
	}}
	var m sdk.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {{
		t.Fatal(err)
	}}
	m.Platform = sdk.PlatformWindowsAMD64
	if err := m.Validate(); err != nil {{
		t.Fatalf("manifest.json invalid: %v", err)
	}}
	fn, ok := handlers[{first_action}]
	if !ok {{
		t.Fatalf("missing handler for %s", {first_action})
	}}
	out, err := fn(t.Context(), json.RawMessage({first_in}))
	if err != nil || len(out) == 0 {{
		t.Fatalf("handler failed: out=%s err=%v", string(out), err)
	}}
}}
"""
    return main_go, main_test_go, vectors


def scaffold_from_plugin_spec(
    spec_path: Path | str,
    out_dir: Path | str,
    *,
    repo_root: Path = ctl.REPO_ROOT,
) -> dict[str, Any]:
    """Validate a PluginSpecIR/1 file and scaffold an offline-buildable Go plugin skeleton."""
    spec = load_and_validate_plugin_spec(spec_path)
    sdks = ctl.load_sdk_locks(repo_root)

    target_dir = Path(out_dir).resolve()
    if target_dir.exists():
        ctl.require(target_dir.is_dir(), f"output path exists and is not a directory: {target_dir}")
        ctl.require(not any(target_dir.iterdir()), f"output directory already exists and is not empty: {target_dir}")

    primary = spec["primaryContract"]
    sdk_keys = ["platform"]
    if primary == ctl.KNOWLEDGE_PROVIDER_CONTRACT:
        sdk_keys.append("knowledge-provider")
    elif primary == ctl.WORKFLOW_PROVIDER_CONTRACT:
        sdk_keys.append("workflow-provider")
    for k in sdk_keys:
        ctl.require(k in sdks, f"required SDK {k!r} missing from sdk/sdk-locks.json")

    manifest: dict[str, Any] = {
        "format": "aboard.plugin.v2",
        "id": spec["id"],
        "version": spec["version"],
        "publisher": spec["publisher"],
        "source": spec["source"],
        "license": spec["license"],
        "maxFrameBytes": spec["maxFrameBytes"],
    }
    perms: dict[str, Any] = {"network": spec["network"]}
    if spec["storage"]:
        perms["storage"] = spec["storage"]
    if spec["declarativeData"] is not None:
        perms["declarativeData"] = spec["declarativeData"]
    manifest["permissions"] = perms

    if primary == ctl.KNOWLEDGE_PROVIDER_CONTRACT:
        manifest["domains"] = [
            {
                "id": "knowledge.provider",
                "label": spec["displayName"],
                "contract": ctl.KNOWLEDGE_PROVIDER_CONTRACT,
            }
        ]
    elif primary == ctl.WORKFLOW_PROVIDER_CONTRACT:
        manifest["domains"] = [
            {
                "id": "workflow.provider",
                "label": spec["displayName"],
                "contract": ctl.WORKFLOW_PROVIDER_CONTRACT,
            }
        ]
    else:
        manifest["actions"] = spec["actions"]

    if spec["hasUiApp"]:
        ui_spec = spec["uiAppSpec"]
        manifest["uiApp"] = {
            "title": str(ui_spec.get("title") or spec["displayName"]),
            "entry": "ui/index.html",
            "allowedActions": list(ui_spec.get("allowedActions") or []),
            "maxBytes": int(ui_spec.get("maxBytes") or 65536),
            "allowForms": bool(ui_spec.get("allowForms", False)),
        }

    meta: dict[str, Any] = {
        "title": spec["displayName"],
        "summary": spec["summary"],
        "category": spec["category"],
        "tags": sorted({_slug_token(spec["providerType"]), "workshop"}),
        "platforms": list(ctl.PLATFORMS),
        "build": {
            "entry": ".",
            "sdks": sdk_keys,
            "thirdPartyProxy": False,
        },
        "compatibility": {
            "pluginFormat": "aboard.plugin.v2",
            "platformSdk": sdks["platform"]["version"],
        },
    }
    if spec["upstreamWatch"] is not None:
        meta["upstreamWatch"] = spec["upstreamWatch"]

    today = datetime.now(timezone.utc).strftime("%Y-%m-%d")
    changelog = f"# Changelog\n\n## [{spec['version']}] - {today}\n\n- Initial clean-room scaffold generated from PluginSpecIR/1.\n"
    readme = (
        f"# {spec['displayName']}\n\n"
        f"{spec['summary']}\n\n"
        f"- Plugin ID: `{spec['id']}`\n"
        f"- Contract: `{primary}`\n"
        f"- License: `{spec['license']}`\n"
    )

    vectors: list[dict[str, Any]] | None = None
    if primary == ctl.KNOWLEDGE_PROVIDER_CONTRACT:
        main_go, main_test_go = _render_knowledge_provider_go(spec)
    elif primary == ctl.WORKFLOW_PROVIDER_CONTRACT:
        main_go, main_test_go = _render_workflow_provider_go(spec)
    else:
        main_go, main_test_go, vectors = _render_tool_go(spec)

    module_path = f"example.com/{spec['publisher']}/{_slug_token(spec['id'])}"
    files: dict[str, str] = {
        "manifest.json": ctl.format_json(manifest),
        "plugin.meta.json": ctl.format_json(meta),
        "go.mod": forge._render_go_mod(module_path, sdks, sdk_keys),
        "go.sum": forge._render_go_sum(sdks, sdk_keys),
        "main.go": main_go,
        "main_test.go": main_test_go,
        "CHANGELOG.md": changelog,
        "README.md": readme,
    }
    if vectors is not None:
        files["vectors.json"] = ctl.format_json(vectors)
    if spec["hasUiApp"]:
        files["ui/index.html"] = _render_ui_html(spec["displayName"], spec["id"])

    target_dir.mkdir(parents=True, exist_ok=True)
    for rel, content in files.items():
        dest = target_dir / rel
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_text(content, encoding="utf-8", newline="\n")

    return {
        "outDir": str(target_dir),
        "id": spec["id"],
        "version": spec["version"],
        "contract": primary,
        "sdks": {k: sdks[k]["version"] for k in sdk_keys},
        "files": sorted(files.keys()),
    }
