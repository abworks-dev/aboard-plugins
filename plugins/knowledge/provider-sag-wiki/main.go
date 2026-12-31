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
	runtimeTokenHeader = "X-Aboard-Runtime-Token"
)

type object = map[string]any

type sagWikiConfig struct {
	EndpointURL      string `json:"endpointUrl,omitempty"`
	ManagedRuntimeID string `json:"managedRuntimeId,omitempty"`
	DefaultDatasetID string `json:"defaultDatasetId,omitempty"`
}

type sagWikiProvider struct {
	lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	dialRaw     func(ctx context.Context, network, pinnedAddress string) (net.Conn, error)
	now         func() time.Time
}

var (
	_ kp.Provider       = (*sagWikiProvider)(nil)
	_ kp.DatasetLister  = (*sagWikiProvider)(nil)
	_ kp.DatasetGetter  = (*sagWikiProvider)(nil)
	_ kp.DocumentLister = (*sagWikiProvider)(nil)
	_ kp.DocumentGetter = (*sagWikiProvider)(nil)
	_ kp.ChunkLister    = (*sagWikiProvider)(nil)
)

func newSAGWikiProvider() *sagWikiProvider {
	return &sagWikiProvider{now: time.Now}
}

func (p *sagWikiProvider) nowUTC() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *sagWikiProvider) Describe() kp.ProviderDescriptor {
	zero, one := 0.0, 1.0
	return kp.ProviderDescriptor{
		Contract:          kp.Contract,
		ProviderType:      "sag-wiki",
		DisplayName:       "SAG Wiki 本地知识引擎",
		Description:       "基于通用托管本地运行时（managed_local）接入 SAG Wiki 本地检索服务，仅允许本机回环地址与 Host 注入令牌访问，提供段落大纲阅读与快照可核验引用。",
		TopologyMode:      kp.TopologyManagedLocal,
		CitationGuarantee: kp.CitationGuaranteeSnapshotVerifiable,
		Capabilities: []kp.Capability{
			kp.CapabilityListDatasets,
			kp.CapabilityGetDataset,
			kp.CapabilityListDocuments,
			kp.CapabilityGetDocument,
			kp.CapabilityListChunks,
			kp.CapabilityUIApp,
		},
		ConnectionConfigSchema: kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"endpointUrl": {
					Type:        "string",
					Title:       "本机回环服务地址",
					Description: "由 Host 托管本地运行时自动注入（仅接受 127.0.0.1 或 ::1 回环 HTTP 地址，留空将自动绑定当前运行实例）。",
					Placeholder: "http://127.0.0.1:18080",
					MaxLength:   512,
					UIWidget:    kp.WidgetURL,
					Order:       1,
				},
				"managedRuntimeId": {
					Type:        "string",
					Title:       "托管运行时标识",
					Description: "对应 plugin.meta.json#managedRuntime.runtimeId，默认 sag-wiki。",
					Default:     "sag-wiki",
					MaxLength:   64,
					UIWidget:    kp.WidgetInput,
					Order:       2,
				},
				"defaultDatasetId": {
					Type:        "string",
					Title:       "默认知识库 ID",
					Description: "可选。检索未指定 datasetRef 时回退到此本地 Wiki 数据集。",
					Placeholder: "wiki-main",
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
				Label:       "本机运行时访问令牌",
				Type:        "secret",
				Required:    true,
				UIWidget:    kp.WidgetPassword,
				Placeholder: "由 Host 托管本地运行时自动生成并注入",
				Description: "仅在单次运行期通过 X-Aboard-Runtime-Token 请求头发送到 127.0.0.1 回环服务，受 Route-A 零回显守卫保护。",
			},
		},
		RetrievalConfigSchema: &kp.OptionsSchema{
			Type: "object",
			Properties: map[string]kp.OptionProperty{
				"mode": {
					Type:        "enum",
					Title:       "检索模式",
					Enum:        []string{"fast", "outline"},
					Default:     "fast",
					UIWidget:    kp.WidgetSelect,
					Order:       1,
				},
				"minimumScore": {
					Type:     "number",
					Title:    "最低相关性阈值",
					Minimum:  &zero,
					Maximum:  &one,
					Default:  0.1,
					UIWidget: kp.WidgetNumber,
					Order:    2,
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
	host := parsed.Hostname()
	addr, parseErr := netip.ParseAddr(host)
	if parseErr != nil || !addr.IsLoopback() {
		return egress.ErrSSRFBlocked
	}
	return nil
}

func (p *sagWikiProvider) ValidateConnection(_ context.Context, req kp.ValidateConnectionRequest) (kp.ValidateConnectionResult, error) {
	var cfg sagWikiConfig
	if err := kp.DecodeStrictWithLimit(req.Config, &cfg, maxFrameBytes); err != nil {
		return kp.ValidateConnectionResult{
			Valid: false,
			Issues: []kp.ValidationIssue{
				{
					Field:   "config",
					Code:    "invalid_format",
					Message: "连接配置格式无效，请检查字段类型。",
				},
			},
		}, nil
	}

	var issues []kp.ValidationIssue
	endpoint := strings.TrimSpace(cfg.EndpointURL)
	if endpoint != "" {
		err := validateLoopbackEndpoint(endpoint)
		switch {
		case errors.Is(err, egress.ErrSSRFBlocked):
			issues = append(issues, kp.ValidationIssue{
				Field:   "endpointUrl",
				Code:    "blocked_endpoint",
				Message: "managed_local 模式仅允许本机回环地址（127.0.0.1 或 ::1），禁止连接公网或局域网地址。",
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
		issues = append(issues, kp.ValidationIssue{
			Field:   "managedRuntimeId",
			Code:    "invalid_id",
			Message: "托管运行时标识格式无效。",
		})
	}
	if ds := strings.TrimSpace(cfg.DefaultDatasetID); ds != "" && !safeIDRe.MatchString(ds) {
		issues = append(issues, kp.ValidationIssue{
			Field:   "defaultDatasetId",
			Code:    "invalid_id",
			Message: "默认数据集 ID 格式无效。",
		})
	}

	if !req.HasSecret("runtimeToken") {
		issues = append(issues, kp.ValidationIssue{
			Field:   "runtimeToken",
			Code:    "required",
			Message: "缺少托管本地运行时访问令牌（runtimeToken）。",
		})
	} else if rawTok, ok := req.Secrets["runtimeToken"]; ok && !validToken(rawTok) {
		issues = append(issues, kp.ValidationIssue{
			Field:   "runtimeToken",
			Code:    "invalid_secret",
			Message: "运行时访问令牌不能包含空白或控制字符。",
		})
	}

	return kp.ValidateConnectionResult{Valid: len(issues) == 0, Issues: issues}, nil
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := kp.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, newSAGWikiProvider(), kp.ServeOptions{
		MaxFrameBytes: maxFrameBytes,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "SAG Wiki managed_local provider worker failed")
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
