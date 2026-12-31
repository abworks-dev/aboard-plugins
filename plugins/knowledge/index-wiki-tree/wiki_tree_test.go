package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

func testDigest(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

func sampleWikiBuildRequest(format string) (knowledge.PluginRequest, string) {
	text := "# 插件工坊架构\n\n参见 [[安全边界]] 与 [执行隔离](#执行隔离) 了解核心设计。\n\n## 安全边界\n\n所有插件只消费锁定 SDK，且通过 host_verified 锚点校验字节偏移。\n\n### 执行隔离\n\n禁止写入宿主数据库或泄露凭据。\n"
	pkg := testDigest("pkg-index-wiki-tree")
	cfg := testDigest("cfg-index-wiki-tree")
	contentDig := testDigest(text)
	src := knowledge.PluginSourceVersion{
		SourceID:      "src-wiki-1",
		Version:       1,
		ContentDigest: contentDig,
	}
	req := knowledge.PluginRequest{
		Version:             knowledge.PluginProtocolVersion,
		Operation:           "index",
		Generation:          "gen-wiki-1",
		PackageDigest:       pkg,
		ConfigurationDigest: cfg,
		Index: &knowledge.PluginIndexBuildRequest{
			Generation: knowledge.PluginIndexGeneration{
				ID:            "idx-gen-1",
				Sources:       []knowledge.PluginSourceVersion{src},
				PackageDigest: pkg,
				ConfigDigest:  cfg,
				Format:        format,
				State:         "building",
				Budget:        knowledge.PluginBudget{MaxBytes: 1 << 20, MaxResults: 500, Timeout: int64(5e9)},
			},
			Documents: []knowledge.PluginSourceDocument{
				{
					Source: src,
					Document: knowledge.PluginDocument{
						Contract:    documentContract,
						Kind:        "existing",
						InputSHA256: contentDig,
						InputBytes:  int64(len(text)),
						Adapter:     "test-source",
						Units: []knowledge.PluginUnit{
							{
								ID:       "u1",
								Text:     text,
								Location: knowledge.PluginLocation{Kind: "existing-text"},
							},
						},
					},
				},
			},
		},
	}
	return req, text
}

func TestBuildWikiAndTreeDerivedIndexWithCrossReferencesAndExactAnchors(t *testing.T) {
	for _, format := range []string{knowledge.DerivedFormatWikiV1, knowledge.DerivedFormatTreeV1, knowledge.DerivedFormatGraphV1} {
		t.Run(format, func(t *testing.T) {
			req, rawText := sampleWikiBuildRequest(format)
			res, err := handle(context.Background(), req)
			if err != nil || res.Status != "ok" || res.Index == nil {
				t.Fatalf("build failed: err=%v status=%q msg=%q", err, res.Status, res.Error)
			}
			proj := res.Index.DerivedProjection
			if proj == nil || res.Index.Artifact.DerivedProjection == nil {
				t.Fatalf("expected non-nil DerivedProjection on both result and artifact")
			}
			if proj.Format != format {
				t.Fatalf("projection format=%q want %q", proj.Format, format)
			}
			if len(proj.Nodes) != 3 || len(proj.Outline) != 3 {
				t.Fatalf("expected 3 hierarchical nodes/outline entries, got nodes=%d outline=%d", len(proj.Nodes), len(proj.Outline))
			}

			// Verify every derived anchor maps to exact UTF-8 byte boundaries inside rawText.
			for _, node := range proj.Nodes {
				if len(node.Anchors) == 0 {
					t.Fatalf("node %s missing anchor", node.ID)
				}
				for _, a := range node.Anchors {
					if a.StartByte < 0 || a.EndByte <= a.StartByte || a.EndByte > len(rawText) {
						t.Fatalf("anchor out of bounds: %+v", a)
					}
					if !utf8.RuneStart(rawText[a.StartByte]) || (a.EndByte < len(rawText) && !utf8.RuneStart(rawText[a.EndByte])) {
						t.Fatalf("anchor not on UTF-8 rune boundary: %+v", a)
					}
					slice := rawText[a.StartByte:a.EndByte]
					if !strings.Contains(slice, node.Title) {
						t.Fatalf("anchor slice %q does not contain node title %q", slice, node.Title)
					}
				}
			}

			// Verify both contains and wiki/markdown cross-reference edges exist.
			containsCount, refCount := 0, 0
			for _, e := range proj.Edges {
				switch e.Relation {
				case "contains":
					containsCount++
				case "references":
					refCount++
				}
			}
			if containsCount < 2 || refCount < 2 {
				t.Fatalf("expected >=2 contains and >=2 references edges, got contains=%d references=%d edges=%+v", containsCount, refCount, proj.Edges)
			}

			// Verify IndexDigest == Artifact.Digest covers full PluginIndexArtifact including DerivedProjection.
			canonical := res.Index.Artifact
			canonical.Digest = ""
			raw, err := json.Marshal(canonical)
			if err != nil {
				t.Fatalf("marshal artifact: %v", err)
			}
			wantDigest := hex.EncodeToString(sha256.New().Sum(nil))
			sum := sha256.Sum256(raw)
			wantDigest = hex.EncodeToString(sum[:])
			if res.Index.IndexDigest != wantDigest || res.Index.Artifact.Digest != wantDigest {
				t.Fatalf("digest mismatch: indexDigest=%s artifactDigest=%s want=%s", res.Index.IndexDigest, res.Index.Artifact.Digest, wantDigest)
			}
		})
	}
}

func TestRetrieveWikiTreeHostVerifiedSpansAndTamperRejection(t *testing.T) {
	buildReq, rawText := sampleWikiBuildRequest(knowledge.DerivedFormatWikiV1)
	buildRes, err := handle(context.Background(), buildReq)
	if err != nil || buildRes.Status != "ok" || buildRes.Index == nil {
		t.Fatalf("build failed: %v %+v", err, buildRes)
	}

	gen := buildReq.Index.Generation
	gen.State = "published"
	retReq := knowledge.PluginRequest{
		Version:             knowledge.PluginProtocolVersion,
		Operation:           "retrieval",
		Generation:          "gen-ret-1",
		PackageDigest:       buildReq.PackageDigest,
		ConfigurationDigest: buildReq.ConfigurationDigest,
		Retrieval: &knowledge.PluginRetrievalRequest{
			WorkspaceID:   "ws-demo",
			PrincipalID:   "user-demo",
			Query:         "安全边界",
			Limit:         5,
			Allowed:       []knowledge.PluginAllowedSource{{PluginSourceVersion: gen.Sources[0]}},
			Generation:    gen,
			PackageDigest: gen.PackageDigest,
			ConfigDigest:  gen.ConfigDigest,
			Budget:        knowledge.PluginBudget{MaxBytes: 1 << 20, MaxResults: 10, Timeout: int64(5e9)},
			Index:         buildRes.Index.Artifact,
		},
	}

	inFrame, err := knowledge.EncodePluginFrame(retReq)
	if err != nil {
		t.Fatalf("EncodePluginFrame: %v", err)
	}
	var out bytes.Buffer
	if err := knowledge.ServePlugin(context.Background(), bytes.NewReader(inFrame), &out, handle); err != nil {
		t.Fatalf("ServePlugin retrieval: %v", err)
	}
	var retRes knowledge.PluginResult
	if err := knowledge.DecodePluginFrame(out.Bytes(), &retRes); err != nil {
		t.Fatalf("DecodePluginFrame: %v", err)
	}
	if retRes.Status != "ok" || retRes.Retrieval == nil || len(retRes.Retrieval.Candidates) == 0 {
		t.Fatalf("expected retrieval hits, got %+v", retRes)
	}
	for _, c := range retRes.Retrieval.Candidates {
		if c.Start < 0 || c.End <= c.Start || c.End > len(rawText) {
			t.Fatalf("candidate span out of bounds: [%d:%d]", c.Start, c.End)
		}
		if rawText[c.Start:c.End] != c.Text {
			t.Fatalf("host_verified span mismatch: raw[%d:%d]=%q != %q", c.Start, c.End, rawText[c.Start:c.End], c.Text)
		}
	}

	// Tamper DerivedProjection without updating IndexDigest -> must fail closed as stale!
	tampered := retReq
	tamperedIdx := buildRes.Index.Artifact
	tamperedProj := *buildRes.Index.Artifact.DerivedProjection
	tamperedProj.Title = "Tampered Title"
	tamperedIdx.DerivedProjection = &tamperedProj
	tamperedRet := *retReq.Retrieval
	tamperedRet.Index = tamperedIdx
	tampered.Retrieval = &tamperedRet

	badRes, err := handle(context.Background(), tampered)
	if err != nil || badRes.Status != "error" {
		t.Fatalf("expected stale artifact rejection on tampered DerivedProjection, got err=%v status=%q", err, badRes.Status)
	}
}

func TestUIAppAssetCompliance(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	if len(raw) == 0 || len(raw) > 65536 || !utf8.Valid(raw) {
		t.Fatalf("ui/index.html invalid size=%d or UTF-8", len(raw))
	}
	lower := strings.ToLower(string(raw))
	for _, forbidden := range []string{"<meta", "<base", "<iframe", "<object", "<embed", "localstorage", "document.cookie"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("ui/index.html contains forbidden pattern %q", forbidden)
		}
	}
}
