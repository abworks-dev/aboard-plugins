package channel

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

const testDeviceKey = "BarkDeviceKey_0123456789abcdef"

func TestValidateBarkConfigAndSecrets(t *testing.T) {
	t.Parallel()

	cfgCases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "default official bark server",
			cfg:  Config{},
		},
		{
			name: "official bark server with trailing slash only",
			cfg:  Config{ServerURL: "https://api.day.app/"},
		},
		{
			name:    "reject deviceKey embedded in official api.day.app serverUrl path",
			cfg:     Config{ServerURL: "https://api.day.app/MySecretDeviceKey123"},
			wantErr: "serverUrl",
		},
		{
			name:    "reject deviceKey embedded in official api.day.app serverUrl path with trailing slash",
			cfg:     Config{ServerURL: "https://api.day.app/MySecretDeviceKey123/"},
			wantErr: "serverUrl",
		},
		{
			name:    "reject deviceKey embedded in day.app subdomain path",
			cfg:     Config{ServerURL: "https://push.day.app/MySecretDeviceKey123"},
			wantErr: "serverUrl",
		},
		{
			name:    "reject 0.0.0.0/8 ssrf",
			cfg:     Config{ServerURL: "https://0.1.2.3"},
			wantErr: "private",
		},
		{
			name:    "reject limited broadcast 255.255.255.255 ssrf",
			cfg:     Config{ServerURL: "https://255.255.255.255"},
			wantErr: "private",
		},
		{
			name: "self-hosted https bark server with group sound level icon",
			cfg: Config{
				ServerURL: "https://bark.example.com",
				Group:     "OpsAlerts",
				Sound:     "alarm",
				Level:     LevelTimeSensitive,
				Icon:      "https://cdn.example.com/icon.png",
				IsArchive: true,
			},
		},
		{
			name:    "reject non-https serverUrl",
			cfg:     Config{ServerURL: "http://api.day.app"},
			wantErr: "https",
		},
		{
			name:    "reject ssrf private ip",
			cfg:     Config{ServerURL: "https://10.0.0.5:8080"},
			wantErr: "private",
		},
		{
			name:    "reject ssrf metadata ip",
			cfg:     Config{ServerURL: "https://169.254.169.254"},
			wantErr: "private",
		},
		{
			name:    "reject ssrf localhost",
			cfg:     Config{ServerURL: "https://localhost:8080"},
			wantErr: "private",
		},
		{
			name:    "reject non-https icon",
			cfg:     Config{Icon: "http://cdn.example.com/icon.png"},
			wantErr: "https",
		},
		{
			name:    "reject private ip icon ssrf",
			cfg:     Config{Icon: "https://127.0.0.1/icon.png"},
			wantErr: "private",
		},
		{
			name:    "reject unsupported level",
			cfg:     Config{Level: "urgent"},
			wantErr: "level",
		},
		{
			name:    "reject invalid sound chars",
			cfg:     Config{Sound: "alarm;rm -rf"},
			wantErr: "sound",
		},
	}

	for _, tc := range cfgCases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.cfg)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErr)) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	if err := ValidateSecrets(Secrets{DeviceKey: testDeviceKey}, true); err != nil {
		t.Fatalf("expected valid deviceKey, got %v", err)
	}
	for _, bad := range []string{"", "shortkey", "key/with/slash123", "key with spaces 1234"} {
		if err := ValidateSecrets(Secrets{DeviceKey: bad}, true); err == nil {
			t.Fatalf("expected invalid deviceKey %q to fail", bad)
		}
	}
}

func TestBarkSeverityToLevelMapping(t *testing.T) {
	t.Parallel()

	cases := []struct {
		cfgLevel       string
		severity       string
		actionRequired bool
		want           string
	}{
		{"", "critical", false, LevelTimeSensitive},
		{LevelAuto, "critical", true, LevelTimeSensitive},
		{LevelAuto, "warning", false, LevelActive},
		{LevelAuto, "info", true, LevelActive},
		{LevelAuto, "info", false, LevelPassive},
		{LevelPassive, "critical", true, LevelPassive},
		{LevelCritical, "info", false, LevelCritical},
	}
	for _, tc := range cases {
		if got := ResolveLevel(tc.cfgLevel, tc.severity, tc.actionRequired); got != tc.want {
			t.Fatalf("ResolveLevel(%q, %q, %v) = %q, want %q", tc.cfgLevel, tc.severity, tc.actionRequired, got, tc.want)
		}
	}
}

func TestBarkTLSDeliveryAndDeviceKeyScrubbing(t *testing.T) {
	t.Parallel()

	fixedTime := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var gotPath string
	var gotPayload map[string]any

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "timestamp": fixedTime.Unix()})
	}))
	defer srv.Close()

	c := &Client{HTTPClient: srv.Client(), Now: func() time.Time { return fixedTime }}
	r := c.Deliver(context.Background(), Config{
		ServerURL:           srv.URL,
		Group:               "电商运维",
		Sound:               "alarm",
		Level:               LevelAuto,
		IsArchive:           true,
		AllowPrivateNetwork: true,
	}, Secrets{DeviceKey: testDeviceKey}, Message{
		OperationID:   "op-bk-1",
		Scope:         "workspace",
		WorkspaceName: "核心交易",
		Severity:      "critical",
		Title:         "支付网关超时",
		Summary:       "连续 3 次扣款回调失败。",
		DeepLink:      "https://aboard.example.com/ws/pay/incidents/3",
		CreatedAt:     fixedTime.Format(time.RFC3339),
	})

	if r.Status != StatusDelivered {
		t.Fatalf("expected delivered, got %+v", r)
	}
	if gotPath != "/"+testDeviceKey {
		t.Fatalf("unexpected bark path: %q", gotPath)
	}
	if gotPayload["level"] != LevelTimeSensitive {
		t.Fatalf("critical severity must map to timeSensitive, got %v", gotPayload["level"])
	}
	if gotPayload["group"] != "电商运维" || gotPayload["sound"] != "alarm" || gotPayload["isArchive"] != "1" {
		t.Fatalf("unexpected group/sound/isArchive: %+v", gotPayload)
	}
	if gotPayload["url"] != "https://aboard.example.com/ws/pay/incidents/3" {
		t.Fatalf("unexpected deepLink url: %v", gotPayload["url"])
	}

	// Unsafe javascript: deepLink must not be emitted.
	pXSS := BuildPayload(Config{}, Message{Title: "t", Summary: "s", DeepLink: "javascript:alert(1)"})
	if _, exists := pXSS["url"]; exists {
		t.Fatalf("unsafe javascript: deepLink should be omitted: %+v", pXSS)
	}

	t.Run("transport url.Error never leaks deviceKey", func(t *testing.T) {
		cErr := &Client{
			Now: time.Now,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return nil, &url.Error{
						Op:  "Post",
						URL: req.URL.String(),
						Err: errors.New("broken pipe on " + req.URL.String()),
					}
				}),
			},
		}
		res := cErr.Deliver(context.Background(), Config{}, Secrets{DeviceKey: testDeviceKey}, Message{Title: "t", Summary: "s"})
		if res.Status != StatusUnknown || res.Retryable {
			t.Fatalf("expected unknown non-retryable receipt, got %+v", res)
		}
		if strings.Contains(res.ErrorMessage, testDeviceKey) {
			t.Fatalf("deviceKey leaked in transport error: %s", res.ErrorMessage)
		}
	})

	t.Run("HTTP 400/429/502 and DNS SSRF guard", func(t *testing.T) {
		errSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasPrefix(r.URL.Path, "/400/"):
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":400,"message":"cannot find device key ` + testDeviceKey + `"}`))
			case strings.HasPrefix(r.URL.Path, "/429/"):
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"code":429,"message":"too many requests"}`))
			case strings.HasPrefix(r.URL.Path, "/502/"):
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte("proxy failed for " + testDeviceKey))
			}
		}))
		defer errSrv.Close()

		c2 := &Client{HTTPClient: errSrv.Client(), Now: time.Now}
		msg := Message{Title: "t", Summary: "s"}

		r400 := c2.Deliver(context.Background(), Config{ServerURL: errSrv.URL + "/400", AllowPrivateNetwork: true}, Secrets{DeviceKey: testDeviceKey}, msg)
		if r400.Status != StatusRejected || r400.ErrorCode != "invalid_device_key" || strings.Contains(r400.ErrorMessage, testDeviceKey) {
			t.Fatalf("unexpected 400 receipt or deviceKey leak: %+v", r400)
		}
		r429 := c2.Deliver(context.Background(), Config{ServerURL: errSrv.URL + "/429", AllowPrivateNetwork: true}, Secrets{DeviceKey: testDeviceKey}, msg)
		if r429.Status != StatusFailed || !r429.Retryable || r429.ErrorCode != "rate_limited" {
			t.Fatalf("want retryable rate_limited, got %+v", r429)
		}
		r502 := c2.Deliver(context.Background(), Config{ServerURL: errSrv.URL + "/502", AllowPrivateNetwork: true}, Secrets{DeviceKey: testDeviceKey}, msg)
		if r502.Status != StatusUnknown || r502.Retryable || strings.Contains(r502.ErrorMessage, testDeviceKey) {
			t.Fatalf("unexpected 502 receipt or deviceKey leak: %+v", r502)
		}

		cSSRF := &Client{
			Now: time.Now,
			ResolveIPs: func(_ context.Context, _ string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}, nil
			},
		}
		rSSRF := cSSRF.Deliver(context.Background(), Config{ServerURL: "https://selfhosted-bark.example.com"}, Secrets{DeviceKey: testDeviceKey}, msg)
		if rSSRF.Status != StatusRejected || rSSRF.ErrorCode != "ssrf_blocked" || strings.Contains(rSSRF.ErrorMessage, testDeviceKey) {
			t.Fatalf("unexpected ssrf receipt: %+v", rSSRF)
		}
	})
}
