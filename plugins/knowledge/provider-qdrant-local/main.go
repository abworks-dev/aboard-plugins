package main

import (
	"context"
	"errors"
	"fmt"
	"net"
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
	maxFrameBytes      = 4 << 20
	maxBodyBytes       = 2 << 20
	defaultPageLimit   = 20
	maxPageLimit       = 100
	runtimeTokenHeader = "api-key"
)

type object = map[string]any

type qdrantLocalConfig struct {
	EndpointURL       string `json:"endpointUrl,omitempty"`
	ManagedRuntimeID  string `json:"managedRuntimeId,omitempty"`
	DefaultDatasetID  string `json:"defaultDatasetId,omitempty"`
}

type qdrantLocalProvider struct {
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
	now         func() time.Time
}

var (
	_ kp.Provider       = (*qdrantLocalProvider)(nil)
	_ kp.DatasetLister  = (*qdrantLocalProvider)(nil)
	_ kp.DatasetGetter  = (*qdrantLocalProvider)(nil)
	_ kp.DocumentLister = (*qdrantLocalProvider)(nil)
	_ kp.ChunkLister    = (*qdrantLocalProvider)(nil)
)

func newQdrantLocalProvider() *qdrantLocalProvider {
	return &qdrantLocalProvider{now: time.Now}
}

func (p *qdrantLocalProvider) nowUTC() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *qdrantLocalProvider) Describe() kp.ProviderDescriptor {
	zero, one := 0.0, 1.0
	return kp.ProviderDescriptor{
		Contract:          kp.Contract,
		ProviderType:      "qdrant-local",
		DisplayName:       "Qdrant 本地向量知识引擎",
		Description:       "基于通用 aboard.managed-runtime/1 托管本地运行时连接本机 Qdrant 向量集合，仅允许 127.0.0.1 回环令牌通信，支持集合浏览、文档与分段列表及语义/混合检索。",
		TopologyMode:      kp.TopologyManagedLocal,
		CitationGuarantee: kp.CitationGuaranteeSnapshotVerifiable,
		Capabilities: []kp.Capability{
			kp.CapabilityListDatasets,
			kp.CapabilityGetDataset,
			kp.CapabilityListDocuments,
			kp.CapabilityListChunks,
			kp.CapabilityMetadataFilter,
			kp.CapabilityHybridSearch,
		},
		ConnectionConfigSchema: kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"endpointUrl": {
					Type:        "string",
					Title:       "本机回环服务地址",
					Description: "由 Host 托管本地运行时自动注入（仅接受 127.0.0.1 或 ::1 回环 HTTP 地址）。",
					Placeholder: "http://127.0.0.1:16333",
					MaxLength:   512,
					UIWidget:    kp.WidgetURL,
					Order:       1,
				},
				"managedRuntimeId": {
					Type:        "string",
					Title:       "托管运行时标识",
					Default:     "qdrant-local",
					MaxLength:   64,
					UIWidget:    kp.WidgetInput,
					Order:       2,
				},
				"defaultDatasetId": {
					Type:        "string",
					Title:       "默认集合名称",
					Placeholder: "workspace_kb",
					MaxLength:   128,
					UIWidget:    kp.WidgetInput,
					Order:       3,
				},
			},
			Required:             []string{},
			AdditionalProperties: false,
		},
		SecretFields: []kp.FieldSpec{
			{
				Key:         "runtimeToken",
				Label:       "本机运行时 API Key",
				Type:        "secret",
				Required:    true,
				UIWidget:    kp.WidgetPassword,
				Placeholder: "由 Host 托管本地运行时自动生成并注入",
				Description: "仅在单次运行期通过 api-key 请求头发送到 127.0.0.1 回环服务，受 Route-A 零回显守卫保护。",
			},
		},
		RetrievalConfigSchema: &kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"scoreThreshold": {
					Type:     "number",
					Title:    "最低得分阈值",
					Minimum:  &zero,
					Maximum:  &one,
					Default:  0.2,
					UIWidget: kp.WidgetNumber,
					Order:    1,
				},
			},
			Required:             []string{},
			AdditionalProperties: false,
		},
	}
}

func validateLoopbackEndpoint(raw string) error {
	parsed, _, err := egress.ParseEndpointURL(raw, true)
	if err != nil {
		return err
	}
	addr, parseErr := netip.ParseAddr(parsed.Hostname())
	if parseErr != nil || !addr.IsLoopback() {
		return egress.ErrSSRFBlocked
	}
	return nil
}

func (p *qdrantLocalProvider) ValidateConnection(_ context.Context, req kp.ValidateConnectionRequest) (kp.ValidateConnectionResult, error) {
	var cfg qdrantLocalConfig
	if err := kp.DecodeStrictWithLimit(req.Config, &cfg, maxFrameBytes); err != nil {
		return kp.ValidateConnectionResult{
			Valid:  false,
			Issues: []kp.ValidationIssue{{Field: "config", Code: "invalid_format", Message: "连接配置格式无效。"}},
		}, nil
	}

	var issues []kp.ValidationIssue
	if ep := strings.TrimSpace(cfg.EndpointURL); ep != "" {
		err := validateLoopbackEndpoint(ep)
		switch {
		case errors.Is(err, egress.ErrSSRFBlocked):
			issues = append(issues, kp.ValidationIssue{
				Field:   "endpointUrl",
				Code:    "blocked_endpoint",
				Message: "managed_local 模式仅允许本机回环地址（127.0.0.1 或 ::1）。",
			})
		case err != nil:
			issues = append(issues, kp.ValidationIssue{
				Field:   "endpointUrl",
				Code:    "invalid_url",
				Message: "本机回环地址格式无效。",
			})
		}
	}
	if rid := strings.TrimSpace(cfg.ManagedRuntimeID); rid != "" && !safeIDRe.MatchString(rid) {
		issues = append(issues, kp.ValidationIssue{Field: "managedRuntimeId", Code: "invalid_id", Message: "托管运行时标识格式无效。"})
	}
	if ds := strings.TrimSpace(cfg.DefaultDatasetID); ds != "" && !safeIDRe.MatchString(ds) {
		issues = append(issues, kp.ValidationIssue{Field: "defaultDatasetId", Code: "invalid_id", Message: "默认集合名格式无效。"})
	}
	if !req.HasSecret("runtimeToken") {
		issues = append(issues, kp.ValidationIssue{Field: "runtimeToken", Code: "required", Message: "缺少本机运行时访问令牌（runtimeToken）。"})
	} else if rawTok, ok := req.Secrets["runtimeToken"]; ok && !validToken(rawTok) {
		issues = append(issues, kp.ValidationIssue{Field: "runtimeToken", Code: "invalid_secret", Message: "运行时令牌格式无效。"})
	}
	return kp.ValidateConnectionResult{Valid: len(issues) == 0, Issues: issues}, nil
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := kp.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, newQdrantLocalProvider(), kp.ServeOptions{
		MaxFrameBytes: maxFrameBytes,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "Qdrant local managed_local provider worker failed")
		os.Exit(1)
	}
}

func validToken(tok string) bool {
	return tok != "" && len(tok) <= 4096 && utf8.ValidString(tok) &&
		strings.TrimSpace(tok) == tok && !strings.ContainsAny(tok, " \t\r\n") &&
		strings.IndexFunc(tok, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
		}) < 0
}
