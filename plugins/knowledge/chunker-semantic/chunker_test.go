package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"unicode/utf8"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

func testDigest(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

func makeChunkRequest(raw string, policy knowledge.PluginChunkPolicy) knowledge.PluginRequest {
	pkg := testDigest("pkg-chunker-semantic")
	cfg := testDigest("cfg-chunker-semantic")
	content := testDigest(raw)
	return knowledge.PluginRequest{
		Version:             knowledge.PluginProtocolVersion,
		Operation:           "chunk",
		Generation:          "gen-chunk-1",
		PackageDigest:       pkg,
		ConfigurationDigest: cfg,
		Chunk: &knowledge.PluginChunkRequest{
			WorkspaceID:   "ws-demo",
			PrincipalID:   "user-demo",
			SourceID:      "src-md-1",
			Version:       1,
			ContentDigest: content,
			PackageDigest: pkg,
			ConfigDigest:  cfg,
			Raw:           raw,
			Policy:        policy,
			Budget: knowledge.PluginBudget{
				MaxBytes:   1 << 20,
				MaxResults: 128,
				Timeout:    int64(5e9),
			},
		},
	}
}

func assertExactUTF8Slices(t *testing.T, raw string, chunks []knowledge.PluginChunk) {
	t.Helper()
	if len(chunks) == 0 {
		t.Fatal("expected at least one chunk")
	}
	for i, c := range chunks {
		if c.StartByte < 0 || c.EndByte <= c.StartByte || c.EndByte > len(raw) {
			t.Fatalf("chunk[%d] out-of-bounds [%d:%d] for len=%d", i, c.StartByte, c.EndByte, len(raw))
		}
		if !utf8.RuneStart(raw[c.StartByte]) {
			t.Fatalf("chunk[%d] StartByte=%d is not on a UTF-8 rune boundary", i, c.StartByte)
		}
		if c.EndByte < len(raw) && !utf8.RuneStart(raw[c.EndByte]) {
			t.Fatalf("chunk[%d] EndByte=%d is not on a UTF-8 rune boundary", i, c.EndByte)
		}
		got := raw[c.StartByte:c.EndByte]
		if !utf8.ValidString(got) {
			t.Fatalf("chunk[%d] slice is invalid UTF-8", i)
		}
		if c.Text != got {
			t.Fatalf("chunk[%d] text mismatch:\n got=%q\nwant=%q", i, c.Text, got)
		}
	}
}

func TestMarkdownHeadingAwareChunkingWithCJKAndFencedCode(t *testing.T) {
	raw := "# 系统总览\n\n本系统遵循微内核冻结规则，支持中文🚀精确偏移切片。\n\n```python\n# 这不是标题，而是代码块中的注释\nprint('hello')\n```\n\n## 安全边界\n\n所有插件在隔离进程中运行，不能越权访问宿主数据库。第一句结束。第二句继续说明细节。\n\n### 密钥零回显\n\n严禁在返回结果、日志或摘要中回显原始访问令牌。\n"
	req := makeChunkRequest(raw, knowledge.PluginChunkPolicy{
		Strategy:         "markdown-heading",
		MaxRunes:         48,
		OverlapRunes:     8,
		PreserveHeadings: true,
	})
	res, err := handle(context.Background(), req)
	if err != nil {
		t.Fatalf("handle returned protocol error: %v", err)
	}
	if res.Status != "ok" || res.Chunk == nil {
		t.Fatalf("expected ok status, got status=%q err=%q", res.Status, res.Error)
	}
	assertExactUTF8Slices(t, raw, res.Chunk.Chunks)

	sawSubHeading := false
	for _, c := range res.Chunk.Chunks {
		for _, h := range c.HeadingPath {
			if strings.Contains(h, "这不是标题") {
				t.Fatalf("fenced code comment leaked into HeadingPath: %v", c.HeadingPath)
			}
		}
		if len(c.HeadingPath) == 3 && c.HeadingPath[0] == "系统总览" && c.HeadingPath[1] == "安全边界" && c.HeadingPath[2] == "密钥零回显" {
			sawSubHeading = true
		}
	}
	if !sawSubHeading {
		t.Fatalf("expected 3-level HeadingPath [系统总览 安全边界 密钥零回显], got chunks=%+v", res.Chunk.Chunks)
	}
}

func TestSlidingWindowDeterministicAndCJKBoundaries(t *testing.T) {
	raw := strings.Repeat("知识库分块器保证多字节汉字与Emoji🔍切片永不截断。", 8)
	req := makeChunkRequest(raw, knowledge.PluginChunkPolicy{
		Strategy:     "sliding-window",
		MaxRunes:     32,
		OverlapRunes: 6,
	})
	res1, err := handle(context.Background(), req)
	if err != nil || res1.Status != "ok" || res1.Chunk == nil {
		t.Fatalf("first run failed: err=%v status=%q msg=%q", err, res1.Status, res1.Error)
	}
	res2, err := handle(context.Background(), req)
	if err != nil || res2.Status != "ok" || res2.Chunk == nil {
		t.Fatalf("second run failed: err=%v status=%q msg=%q", err, res2.Status, res2.Error)
	}
	assertExactUTF8Slices(t, raw, res1.Chunk.Chunks)
	if len(res1.Chunk.Chunks) < 4 {
		t.Fatalf("expected multiple overlapping chunks, got %d", len(res1.Chunk.Chunks))
	}
	if len(res1.Chunk.Chunks) != len(res2.Chunk.Chunks) || res1.Chunk.Summary != res2.Chunk.Summary {
		t.Fatalf("chunking must be deterministic: %d vs %d", len(res1.Chunk.Chunks), len(res2.Chunk.Chunks))
	}
	// Verify overlap exists between adjacent chunks.
	hasOverlap := false
	for i := 1; i < len(res1.Chunk.Chunks); i++ {
		if res1.Chunk.Chunks[i].StartByte < res1.Chunk.Chunks[i-1].EndByte {
			hasOverlap = true
			break
		}
	}
	if !hasOverlap {
		t.Fatalf("expected byte-range overlap between adjacent sliding-window chunks")
	}
}

func TestParentChildChunkingLinksExactParentIDs(t *testing.T) {
	raw := "# 指南\n\n" + strings.Repeat("父子分块策略会先切分大粒度父段落，再在大段落内生成细粒度子片段并回指父节点编号。", 6)
	req := makeChunkRequest(raw, knowledge.PluginChunkPolicy{
		Strategy:         "parent-child",
		MaxRunes:         36,
		OverlapRunes:     6,
		PreserveHeadings: true,
	})
	res, err := handle(context.Background(), req)
	if err != nil || res.Status != "ok" || res.Chunk == nil {
		t.Fatalf("parent-child failed: err=%v status=%q msg=%q", err, res.Status, res.Error)
	}
	assertExactUTF8Slices(t, raw, res.Chunk.Chunks)

	parents := 0
	children := 0
	for _, c := range res.Chunk.Chunks {
		if c.ParentChunkID == "" {
			parents++
		} else {
			children++
			if !strings.HasPrefix(c.ParentChunkID, "parent-") {
				t.Fatalf("unexpected ParentChunkID=%q", c.ParentChunkID)
			}
		}
	}
	if parents == 0 || children < 2 {
		t.Fatalf("expected >=1 parent and >=2 children, got parents=%d children=%d", parents, children)
	}
}

func TestServePluginStdioFrameRoundTrip(t *testing.T) {
	raw := "# 标题\n\n端到端协议帧校验正文内容。"
	req := makeChunkRequest(raw, knowledge.PluginChunkPolicy{
		Strategy:         "markdown-heading",
		MaxRunes:         64,
		OverlapRunes:     8,
		PreserveHeadings: true,
	})
	inFrame, err := knowledge.EncodePluginFrame(req)
	if err != nil {
		t.Fatalf("EncodePluginFrame: %v", err)
	}
	var out bytes.Buffer
	if err := knowledge.ServePlugin(context.Background(), bytes.NewReader(inFrame), &out, handle); err != nil {
		t.Fatalf("ServePlugin: %v", err)
	}
	var got knowledge.PluginResult
	if err := knowledge.DecodePluginFrame(out.Bytes(), &got); err != nil {
		t.Fatalf("DecodePluginFrame: %v", err)
	}
	if got.Status != "ok" || got.Chunk == nil {
		t.Fatalf("unexpected frame result: %+v", got)
	}
	assertExactUTF8Slices(t, raw, got.Chunk.Chunks)
}

func TestChunkValidationRejectsInvalidInputs(t *testing.T) {
	cases := []struct {
		name string
		edit func(r *knowledge.PluginRequest)
	}{
		{
			name: "empty_raw",
			edit: func(r *knowledge.PluginRequest) { r.Chunk.Raw = "   \n\t" },
		},
		{
			name: "invalid_utf8",
			edit: func(r *knowledge.PluginRequest) { r.Chunk.Raw = string([]byte{0xff, 0xfe, 'a'}) },
		},
		{
			name: "unknown_strategy",
			edit: func(r *knowledge.PluginRequest) { r.Chunk.Policy.Strategy = "magic-ai" },
		},
		{
			name: "overlap_ge_max",
			edit: func(r *knowledge.PluginRequest) {
				r.Chunk.Policy.MaxRunes = 32
				r.Chunk.Policy.OverlapRunes = 32
			},
		},
		{
			name: "digest_mismatch",
			edit: func(r *knowledge.PluginRequest) { r.Chunk.PackageDigest = testDigest("other") },
		},
		{
			name: "budget_max_bytes",
			edit: func(r *knowledge.PluginRequest) { r.Chunk.Budget.MaxBytes = 4 },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := makeChunkRequest("# 标题\n\n测试正文内容超过四个字节。", knowledge.PluginChunkPolicy{Strategy: "markdown-heading", MaxRunes: 32, OverlapRunes: 4})
			tc.edit(&req)
			res, err := handle(context.Background(), req)
			if err != nil {
				t.Fatalf("expected structured error result, got protocol err: %v", err)
			}
			if res.Status != "error" || res.Error == "" {
				t.Fatalf("expected error status for %s, got status=%q err=%q", tc.name, res.Status, res.Error)
			}
		})
	}
}
