package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider/testkit"
)

const (
	testComfyAuthToken = "synthetic-comfy-proxy-token-445566"
	testComfyBaseURL   = "http://127.0.0.1:18188"
)

const sampleComfyTemplatesJSON = `[
  {
    "id": "txt2img-sdxl",
    "name": "文生图标准流",
    "description": "通过基础模型与 KSampler 生成高分辨率图像",
    "version": "1.0.0",
    "tags": ["image", "sdxl"],
    "graph": {
      "3": {
        "class_type": "KSampler",
        "inputs": {
          "seed": 42,
          "steps": 20,
          "cfg": 7.5,
          "sampler_name": "euler",
          "scheduler": "normal",
          "denoise": 1,
          "model": ["4", 0],
          "positive": ["6", 0],
          "negative": ["7", 0],
          "latent_image": ["5", 0]
        }
      },
      "4": {
        "class_type": "CheckpointLoaderSimple",
        "inputs": {
          "ckpt_name": "sd_xl_base_1.0.safetensors"
        }
      },
      "5": {
        "class_type": "EmptyLatentImage",
        "inputs": {
          "width": 1024,
          "height": 1024,
          "batch_size": 1
        }
      },
      "6": {
        "class_type": "CLIPTextEncode",
        "inputs": {
          "text": "a sunlit mountain valley",
          "clip": ["4", 1]
        }
      },
      "7": {
        "class_type": "CLIPTextEncode",
        "inputs": {
          "text": "blurry, watermark",
          "clip": ["4", 1]
        }
      },
      "8": {
        "class_type": "VAEDecode",
        "inputs": {
          "samples": ["3", 0],
          "vae": ["4", 2]
        }
      },
      "9": {
        "class_type": "SaveImage",
        "inputs": {
          "filename_prefix": "aboard",
          "images": ["8", 0]
        }
      }
    },
    "bindings": [
      {"name": "prompt", "label": "正向提示词", "nodeId": "6", "inputKey": "text", "type": "string", "required": true},
      {"name": "checkpoint", "label": "基础模型", "nodeId": "4", "inputKey": "ckpt_name", "type": "string"},
      {"name": "sampler_name", "label": "采样器", "nodeId": "3", "inputKey": "sampler_name", "type": "string"},
      {"name": "seed", "label": "随机种子", "nodeId": "3", "inputKey": "seed", "type": "integer", "minimum": 0},
      {"name": "steps", "label": "采样步数", "nodeId": "3", "inputKey": "steps", "type": "integer", "minimum": 1, "maximum": 100},
      {"name": "width", "label": "宽度", "nodeId": "5", "inputKey": "width", "type": "integer", "minimum": 64, "maximum": 4096},
      {"name": "height", "label": "高度", "nodeId": "5", "inputKey": "height", "type": "integer", "minimum": 64, "maximum": 4096}
    ]
  }
]`

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeHTTPServer(t *testing.T, handler http.Handler) func(context.Context, string, string) (net.Conn, error) {
	t.Helper()
	ln := &pipeListener{
		conns:  make(chan net.Conn, 64),
		closed: make(chan struct{}),
	}
	srv := &http.Server{Handler: handler}
	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		ln.once.Do(func() { close(ln.closed) })
		_ = srv.Close()
	})
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		select {
		case ln.conns <- serverConn:
			return clientConn, nil
		case <-ln.closed:
			_ = clientConn.Close()
			_ = serverConn.Close()
			return nil, net.ErrClosed
		case <-ctx.Done():
			_ = clientConn.Close()
			_ = serverConn.Close()
			return nil, ctx.Err()
		}
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr("127.0.0.1:18188") }

type mockComfyState struct {
	mu                sync.Mutex
	lastPromptGraph   map[string]any
	deletedQueueIDs   []string
	interruptedPrompt string
	nextPromptID      string
	failPrompt500     bool
	failCancel500     bool
}

func newSyntheticComfyProvider(t *testing.T, requireToken bool) (*comfyProvider, *mockComfyState) {
	t.Helper()
	st := &mockComfyState{nextPromptID: "prompt-queued-01"}
	mux := http.NewServeMux()

	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if !requireToken {
			return true
		}
		if r.Header.Get("Authorization") != "Bearer "+testComfyAuthToken {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}

	mux.HandleFunc("/system_stats", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"system":{"os":"posix","comfyui_version":"0.3.28","python_version":"3.12.1"}}`))
	})

	mux.HandleFunc("/object_info", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"CLIPTextEncode": {
				"input": {
					"required": {
						"text": ["STRING", {"multiline": true, "default": ""}]
					}
				}
			},
			"CheckpointLoaderSimple": {
				"input": {
					"required": {
						"ckpt_name": ["COMBO", {"options": ["sd_xl_base_1.0.safetensors", "flux1-dev.safetensors"], "default": "sd_xl_base_1.0.safetensors"}]
					}
				}
			},
			"KSampler": {
				"input": {
					"required": {
						"seed": ["INT", {"default": 0, "min": 0, "max": 18446744073709551615}],
						"steps": ["INT", {"default": 20, "min": 1, "max": 10000}],
						"sampler_name": [["euler", "euler_ancestral", "dpmpp_2m", "ddim"]]
					}
				}
			},
			"EmptyLatentImage": {
				"input": {
					"required": {
						"width": ["INT", {"default": 512, "min": 16, "max": 16384}],
						"height": ["INT", {"default": 512, "min": 16, "max": 16384}]
					}
				}
			}
		}`))
	})

	mux.HandleFunc("/prompt", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		st.mu.Lock()
		fail500 := st.failPrompt500
		pid := st.nextPromptID
		st.mu.Unlock()
		if fail500 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"cuda out of memory"}}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		st.mu.Lock()
		if g, ok := body["prompt"].(map[string]any); ok {
			st.lastPromptGraph = g
		}
		st.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"prompt_id":"` + pid + `","number":12,"node_errors":{}}`))
	})

	mux.HandleFunc("/queue", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method == http.MethodPost {
			st.mu.Lock()
			failCancel := st.failCancel500
			st.mu.Unlock()
			if failCancel {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			var body struct {
				Delete []string `json:"delete"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			st.mu.Lock()
			st.deletedQueueIDs = append(st.deletedQueueIDs, body.Delete...)
			st.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"queue_running": [
				[11, "prompt-running-01", {}, {"aboard_template_id": "txt2img-sdxl"}, ["9"]]
			],
			"queue_pending": [
				[12, "prompt-queued-01", {}, {"aboard_template_id": "txt2img-sdxl"}, ["9"]]
			]
		}`))
	})

	mux.HandleFunc("/interrupt", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		st.mu.Lock()
		failCancel := st.failCancel500
		st.mu.Unlock()
		if failCancel {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var body struct {
			PromptID string `json:"prompt_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		st.mu.Lock()
		st.interruptedPrompt = body.PromptID
		st.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("/history/", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		pid := strings.TrimPrefix(r.URL.Path, "/history/")
		w.Header().Set("Content-Type", "application/json")
		switch pid {
		case "prompt-done-99":
			_, _ = w.Write([]byte(`{
				"prompt-done-99": {
					"prompt": [10, "prompt-done-99", {}, {"aboard_template_id": "txt2img-sdxl"}, ["9"]],
					"outputs": {
						"9": {
							"images": [
								{"filename": "aboard_00001_.png", "subfolder": "2026-12/renders", "type": "output"},
								{"filename": "../../etc/passwd", "subfolder": "", "type": "output"},
								{"filename": "C:\\Users\\admin\\secret.png", "subfolder": "", "type": "output"}
							],
							"audio": [
								{"filename": "soundtrack_01.wav", "subfolder": "audio", "type": "temp"}
							]
						}
					},
					"status": {
						"status_str": "success",
						"completed": true,
						"messages": [
							["execution_start", {"prompt_id": "prompt-done-99", "timestamp": 1767092400000}],
							["execution_success", {"prompt_id": "prompt-done-99", "timestamp": 1767092404500}]
						]
					}
				}
			}`))
		case "prompt-err-77":
			_, _ = w.Write([]byte(`{
				"prompt-err-77": {
					"prompt": [9, "prompt-err-77", {}, {"aboard_template_id": "txt2img-sdxl"}, ["9"]],
					"outputs": {},
					"status": {
						"status_str": "error",
						"completed": false,
						"messages": [
							["execution_start", {"prompt_id": "prompt-err-77", "timestamp": 1767092300000}],
							["execution_error", {"prompt_id": "prompt-err-77", "node_id": "4", "node_type": "CheckpointLoaderSimple", "exception_message": "missing weights at C:\\Users\\alice\\ComfyUI\\models\\missing.safetensors and /home/alice/secret", "timestamp": 1767092301000}]
						]
					}
				}
			}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	mux.HandleFunc("/history", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"prompt-done-99": {
				"prompt": [10, "prompt-done-99", {}, {"aboard_template_id": "txt2img-sdxl"}, ["9"]],
				"outputs": {"9": {"images": [{"filename": "aboard_00001_.png", "subfolder": "", "type": "output"}]}},
				"status": {
					"status_str": "success",
					"completed": true,
					"messages": [
						["execution_start", {"timestamp": 1767092400000}],
						["execution_success", {"timestamp": 1767092404500}]
					]
				}
			},
			"prompt-err-77": {
				"prompt": [9, "prompt-err-77", {}, {"aboard_template_id": "txt2img-sdxl"}, ["9"]],
				"outputs": {},
				"status": {
					"status_str": "error",
					"completed": false,
					"messages": [
						["execution_start", {"timestamp": 1767092300000}],
						["execution_error", {"node_type": "CheckpointLoaderSimple", "exception_message": "failed", "timestamp": 1767092301000}]
					]
				}
			}
		}`))
	})

	p := newProvider()
	p.dialRaw = newPipeHTTPServer(t, mux)
	p.pollInterval = 10 * time.Millisecond
	p.syncPollMax = 100 * time.Millisecond
	return p, st
}

func TestComfyUIComplianceSuite(t *testing.T) {
	provider, _ := newSyntheticComfyProvider(t, true)
	brokenProvider := newProvider()
	brokenProvider.dialRaw = newPipeHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))

	validCfg, _ := json.Marshal(comfyConfig{
		BaseURL:               testComfyBaseURL,
		AllowLoopbackHTTP:     true,
		WorkflowTemplatesJSON: sampleComfyTemplatesJSON,
	})
	invalidCfg := json.RawMessage(`{"baseUrl":"http://127.0.0.1:8188","allowLoopbackHttp":false,"workflowTemplatesJson":"[]"}`)

	testkit.RunComplianceSuite(t, provider, testkit.ComplianceOptions{
		ValidConfig:               validCfg,
		InvalidConfig:             invalidCfg,
		SecretKeys:                []string{"authToken"},
		Secrets:                   map[string]string{"authToken": testComfyAuthToken},
		WorkflowRef:               "txt2img-sdxl",
		Inputs:                    json.RawMessage(`{"prompt":"cyberpunk skyline","seed":777,"steps":25}`),
		Dispatch:                  wp.DispatchAsync,
		AmbiguousStartRunProvider: brokenProvider,
	})
}

func TestComfyUIOfflineGraphValidationAndDNSRebinding(t *testing.T) {
	ctx := context.Background()

	// 1. Reject dangling node link ["999", 0].
	danglingCfg, _ := json.Marshal(comfyConfig{
		BaseURL:           "https://comfy.example.com",
		AllowLoopbackHTTP: false,
		WorkflowTemplatesJSON: `[{
			"id": "bad-graph",
			"name": "坏图",
			"graph": {
				"1": {"class_type": "KSampler", "inputs": {"model": ["999", 0]}}
			}
		}]`,
	})
	res, hErr, sErr := testkit.ValidateConnection(ctx, newProvider(), testkit.SampleValidateConnectionRequest(danglingCfg, nil, nil), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || res.Valid {
		t.Fatalf("expected dangling node link to fail offline validation: %+v host=%v serve=%v", res, hErr, sErr)
	}

	// 2. Reject binding targeting a node link input.
	linkBindCfg, _ := json.Marshal(comfyConfig{
		BaseURL:           "https://comfy.example.com",
		AllowLoopbackHTTP: false,
		WorkflowTemplatesJSON: `[{
			"id": "bad-bind",
			"name": "误绑连线",
			"graph": {
				"1": {"class_type": "Loader", "inputs": {}},
				"2": {"class_type": "KSampler", "inputs": {"model": ["1", 0]}}
			},
			"bindings": [{"name": "model", "nodeId": "2", "inputKey": "model", "type": "string"}]
		}]`,
	})
	res2, hErr, sErr := testkit.ValidateConnection(ctx, newProvider(), testkit.SampleValidateConnectionRequest(linkBindCfg, nil, nil), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || res2.Valid {
		t.Fatalf("expected binding onto node link to fail offline validation: %+v", res2)
	}

	// 3. Reject loopback HTTP when allowLoopbackHttp=false.
	loopCfg, _ := json.Marshal(comfyConfig{
		BaseURL:               "http://127.0.0.1:8188",
		AllowLoopbackHTTP:     false,
		WorkflowTemplatesJSON: sampleComfyTemplatesJSON,
	})
	res3, hErr, sErr := testkit.ValidateConnection(ctx, newProvider(), testkit.SampleValidateConnectionRequest(loopCfg, nil, nil), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || res3.Valid || res3.Issues[0].Code != "ssrf_blocked" {
		t.Fatalf("expected ssrf_blocked on loopback without opt-in: %+v", res3)
	}

	// 4. DNS rebinding to private IPv6 ULA must fail SSRF before dialing.
	dialed := false
	rebindProvider := newProvider()
	rebindProvider.lookupNetIP = func(_ context.Context, _, _ string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("fd00::1")}, nil
	}
	rebindProvider.dialRaw = func(_ context.Context, _, _ string) (net.Conn, error) {
		dialed = true
		return nil, errors.New("must not be dialed")
	}
	pubCfg, _ := json.Marshal(comfyConfig{
		BaseURL:               "https://comfy.example.com",
		AllowLoopbackHTTP:     false,
		WorkflowTemplatesJSON: sampleComfyTemplatesJSON,
	})
	tcRes, hErr, sErr := testkit.TestConnection(ctx, rebindProvider, testkit.SampleTestConnectionRequest(pubCfg, nil), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || tcRes.OK || tcRes.ErrorCode != wp.CodeSSRFBlocked || dialed {
		t.Fatalf("expected SSRF_BLOCKED on IPv6 ULA DNS answer, got %+v dialed=%t host=%v serve=%v", tcRes, dialed, hErr, sErr)
	}
}

func TestComfyUIObjectInfoIntrospectionStartGetListAndCancel(t *testing.T) {
	provider, st := newSyntheticComfyProvider(t, true)
	ctx := context.Background()
	secrets := map[string]string{"authToken": testComfyAuthToken}
	cfg, _ := json.Marshal(comfyConfig{
		BaseURL:               testComfyBaseURL,
		AllowLoopbackHTTP:     true,
		WorkflowTemplatesJSON: sampleComfyTemplatesJSON,
	})

	// 1. GetInputSchema merges template bindings + /object_info dropdown enums & multiline textarea.
	schemaRes, hErr, sErr := testkit.GetInputSchema(ctx, provider, testkit.SampleGetInputSchemaRequest(cfg, secrets, "txt2img-sdxl"), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil {
		t.Fatalf("get_input_schema failed: host=%v serve=%v", hErr, sErr)
	}
	props := schemaRes.Schema.Properties
	if props["prompt"].UIWidget != wp.WidgetTextarea {
		t.Fatalf("expected prompt textarea widget from /object_info multiline=true, got %+v", props["prompt"])
	}
	if props["checkpoint"].UIWidget != wp.WidgetSelect || len(props["checkpoint"].Enum) != 2 {
		t.Fatalf("expected checkpoint COMBO enum dropdown, got %+v", props["checkpoint"])
	}
	if props["sampler_name"].UIWidget != wp.WidgetSelect || len(props["sampler_name"].Enum) != 4 {
		t.Fatalf("expected sampler_name enum dropdown, got %+v", props["sampler_name"])
	}
	if props["seed"].Type != "integer" || props["seed"].Maximum == nil || *props["seed"].Maximum > float64(maxSafeJSONInt) {
		t.Fatalf("expected seed integer clamped to safe JSON range, got %+v", props["seed"])
	}

	// 2. StartRun injects validated user inputs into graph and rejects undeclared keys.
	rec, hErr, sErr := testkit.StartRun(ctx, provider, testkit.SampleStartRunRequest(cfg, secrets, "txt2img-sdxl", wp.DispatchAsync, json.RawMessage(`{
		"prompt": "aurora over alpine fjord",
		"checkpoint": "flux1-dev.safetensors",
		"sampler_name": "dpmpp_2m",
		"seed": 123456,
		"steps": 30,
		"width": 768,
		"height": 1024
	}`)), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || rec.Status != wp.StatusQueued || rec.ExternalRunID != "prompt-queued-01" {
		t.Fatalf("start_run failed: %+v host=%v serve=%v", rec, hErr, sErr)
	}
	st.mu.Lock()
	node6 := st.lastPromptGraph["6"].(map[string]any)["inputs"].(map[string]any)
	node3 := st.lastPromptGraph["3"].(map[string]any)["inputs"].(map[string]any)
	node4 := st.lastPromptGraph["4"].(map[string]any)["inputs"].(map[string]any)
	st.mu.Unlock()
	if node6["text"] != "aurora over alpine fjord" || node4["ckpt_name"] != "flux1-dev.safetensors" || node3["sampler_name"] != "dpmpp_2m" {
		t.Fatalf("graph injection mismatch: node6=%v node4=%v node3=%v", node6, node4, node3)
	}

	// Bounded sync polling returns completed artifacts immediately when /history/{id} finishes.
	st.mu.Lock()
	st.nextPromptID = "prompt-done-99"
	st.mu.Unlock()
	syncRec, hErr, sErr := testkit.StartRun(ctx, provider, testkit.SampleStartRunRequest(cfg, secrets, "txt2img-sdxl", wp.DispatchSync, json.RawMessage(`{"prompt":"fast render"}`)), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || syncRec.Status != wp.StatusSucceeded || len(syncRec.Artifacts) != 2 {
		t.Fatalf("sync start_run failed: %+v host=%v serve=%v", syncRec, hErr, sErr)
	}
	st.mu.Lock()
	st.nextPromptID = "prompt-queued-01"
	st.mu.Unlock()

	// Reject undeclared input parameter.
	_, hErr, _ = testkit.StartRun(ctx, provider, testkit.SampleStartRunRequest(cfg, secrets, "txt2img-sdxl", wp.DispatchAsync, json.RawMessage(`{
		"prompt": "ok",
		"evilRawGraph": "nope"
	}`)), wp.ExchangeOptions{})
	if !errors.Is(hErr, wp.ErrRejected) {
		t.Fatalf("expected unknown input parameter rejection, got %v", hErr)
	}

	// 3. GetRun returns structured media_ref artifacts and drops traversal/raw-path filenames.
	doneRec, hErr, sErr := testkit.GetRun(ctx, provider, testkit.SampleGetRunRequest(cfg, secrets, "prompt-done-99", "txt2img-sdxl"), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || doneRec.Status != wp.StatusSucceeded {
		t.Fatalf("get_run completed failed: %+v host=%v serve=%v", doneRec, hErr, sErr)
	}
	if len(doneRec.Artifacts) != 2 {
		t.Fatalf("expected exactly 2 sanitized media_ref artifacts (dropping traversal & Windows path), got %+v", doneRec.Artifacts)
	}
	if doneRec.Artifacts[0].Kind != wp.ArtifactMediaRef || doneRec.Artifacts[0].MimeType != "image/png" ||
		doneRec.Artifacts[0].Metadata["filename"] != "aboard_00001_.png" ||
		doneRec.Artifacts[0].Metadata["subfolder"] != "2026-12/renders" ||
		doneRec.Artifacts[0].Metadata["storageType"] != "output" {
		t.Fatalf("unexpected image artifact: %+v", doneRec.Artifacts[0])
	}
	if doneRec.Artifacts[1].MimeType != "audio/wav" || doneRec.Artifacts[1].Metadata["mediaKind"] != "audio" {
		t.Fatalf("unexpected audio artifact: %+v", doneRec.Artifacts[1])
	}

	// Error run must strip raw Windows/Unix filesystem paths!
	errRec, hErr, sErr := testkit.GetRun(ctx, provider, testkit.SampleGetRunRequest(cfg, secrets, "prompt-err-77", "txt2img-sdxl"), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || errRec.Status != wp.StatusFailed {
		t.Fatalf("get_run failed job unexpected: %+v host=%v serve=%v", errRec, hErr, sErr)
	}
	if strings.Contains(errRec.ErrorSummary, `C:\Users`) || strings.Contains(errRec.ErrorSummary, `/home/alice`) {
		t.Fatalf("raw filesystem path leaked into errorSummary: %q", errRec.ErrorSummary)
	}

	// 4. ListRuns merges /queue + /history with opaque cursor pagination.
	lr1 := testkit.SampleListRunsRequest(cfg, secrets)
	lr1.Limit = 2
	runsP1, hErr, sErr := testkit.ListRuns(ctx, provider, lr1, wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || len(runsP1.Runs) != 2 || runsP1.NextCursor == "" {
		t.Fatalf("list_runs page 1 unexpected: %+v host=%v serve=%v", runsP1, hErr, sErr)
	}
	if runsP1.Runs[0].Status != wp.StatusRunning || runsP1.Runs[1].Status != wp.StatusQueued {
		t.Fatalf("expected running then queued first, got %+v", runsP1.Runs)
	}
	lr2 := testkit.SampleListRunsRequest(cfg, secrets)
	lr2.Limit = 2
	lr2.Cursor = runsP1.NextCursor
	runsP2, hErr, sErr := testkit.ListRuns(ctx, provider, lr2, wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || len(runsP2.Runs) != 2 || runsP2.NextCursor != "" {
		t.Fatalf("list_runs page 2 unexpected: %+v host=%v serve=%v", runsP2, hErr, sErr)
	}

	// 5. CancelRun: queued -> POST /queue delete; running -> POST /interrupt; 5xx -> C-07 unknown.
	cQueued, hErr, sErr := testkit.CancelRun(ctx, provider, testkit.SampleCancelRunRequest(cfg, secrets, "prompt-queued-01", ""), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || !cQueued.Canceled || cQueued.Status != wp.StatusCanceled {
		t.Fatalf("cancel queued run failed: %+v host=%v serve=%v", cQueued, hErr, sErr)
	}
	cRunning, hErr, sErr := testkit.CancelRun(ctx, provider, testkit.SampleCancelRunRequest(cfg, secrets, "prompt-running-01", ""), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || !cRunning.Canceled || cRunning.Status != wp.StatusCanceled {
		t.Fatalf("cancel running run failed: %+v host=%v serve=%v", cRunning, hErr, sErr)
	}
	st.mu.Lock()
	gotDeleted := append([]string(nil), st.deletedQueueIDs...)
	gotInterrupted := st.interruptedPrompt
	st.failCancel500 = true
	st.mu.Unlock()
	if len(gotDeleted) == 0 || gotDeleted[0] != "prompt-queued-01" || gotInterrupted != "prompt-running-01" {
		t.Fatalf("expected queue delete and interrupt calls, got deleted=%v interrupted=%q", gotDeleted, gotInterrupted)
	}

	cUnk, hErr, sErr := testkit.CancelRun(ctx, provider, testkit.SampleCancelRunRequest(cfg, secrets, "prompt-running-01", ""), wp.ExchangeOptions{})
	if hErr != nil || sErr != nil || cUnk.Status != wp.StatusUnknown || cUnk.Canceled || cUnk.Retryable || cUnk.Investigation == nil {
		t.Fatalf("expected C-07 unknown on 5xx cancel, got %+v host=%v serve=%v", cUnk, hErr, sErr)
	}
}

func TestComfyUIAppBundleStrictCSPAndMetadata(t *testing.T) {
	uiPath := filepath.Join("ui", "index.html")
	raw, err := os.ReadFile(uiPath)
	if err != nil {
		t.Fatalf("failed to read %s: %v", uiPath, err)
	}
	if len(raw) == 0 || len(raw) >= 64*1024 {
		t.Fatalf("ui/index.html size %d bytes must be in (0, 65536)", len(raw))
	}
	text := string(raw)
	for _, pat := range []struct {
		name string
		re   *regexp.Regexp
	}{
		{"forbidden_tag", regexp.MustCompile(`(?i)<\s*(?:base|meta|iframe|object|embed)\b`)},
		{"external_url", regexp.MustCompile(`(?i)https?://`)},
		{"sensitive_ref", regexp.MustCompile(`(?i)\bBearer\s+|X-Aboard-|aboard\.web-continuation|document\.cookie|localStorage`)},
		{"inner_html", regexp.MustCompile(`\binnerHTML\b`)},
	} {
		if pat.re.MatchString(text) {
			t.Fatalf("ui/index.html violated %s check", pat.name)
		}
	}
	metaRe := regexp.MustCompile(`(?s)<script\s+type="application/json"\s+id="aboard-ui-app-meta">(.*?)</script>`)
	m := metaRe.FindStringSubmatch(text)
	if len(m) < 2 {
		t.Fatal("ui/index.html missing aboard-ui-app-meta script block")
	}
	var meta struct {
		Navigation struct {
			MountToSidebar bool   `json:"mountToSidebar"`
			NavGroup       string `json:"navGroup"`
			Label          string `json:"label"`
			Icon           string `json:"icon"`
			Order          int    `json:"order"`
		} `json:"navigation"`
		AllowedEventTopics []string `json:"allowedEventTopics"`
	}
	if err := json.Unmarshal([]byte(m[1]), &meta); err != nil {
		t.Fatalf("invalid aboard-ui-app-meta JSON: %v", err)
	}
	if len(meta.AllowedEventTopics) != 1 || meta.AllowedEventTopics[0] != "workflow.run.*" {
		t.Fatalf("unexpected allowedEventTopics: %+v", meta.AllowedEventTopics)
	}
	if !strings.Contains(text, "aboard.isolated-app/1") || !strings.Contains(text, "theme.sync") {
		t.Fatal("ui/index.html must implement aboard.isolated-app/1 and theme.sync")
	}
}
