package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

func baseFrame(op string) GatewayRequest {
	return GatewayRequest{
		Version:             knowledge.PluginProtocolVersion,
		Operation:           op,
		Generation:          "7",
		PackageDigest:       strings.Repeat("1", 64),
		ConfigurationDigest: strings.Repeat("2", 64),
	}
}

func TestEndToEndPreparePackAndScoreQuery(t *testing.T) {
	c1 := strings.Repeat("a", 64)
	c2 := strings.Repeat("b", 64)
	t1 := "Warranty policy: 12-month hardware repair coverage"
	t2 := "Billing invoice and electronic receipt guide"
	t3 := "Express courier shipping dispatch SLA"

	// 1. prepare-batches (deterministic UTF-8 normalization & batch sizing)
	prepReq := baseFrame("prepare-batches")
	prepReq.PrepareBatches = &PrepareBatchesRequest{
		WorkspaceID:   "ws-emb-1",
		PrincipalID:   "principal-emb-1",
		ModelID:       "text-embedding-3-small",
		MaxBatchTexts: 2,
		MaxBatchBytes: 256,
		Units: []DocumentUnitInput{
			{SourceID: "src-ship", Version: 2, ContentDigest: c2, UnitID: "u-3", Text: t3, ByteStart: 0, ByteEnd: len(t3)},
			{SourceID: "src-docs", Version: 1, ContentDigest: c1, UnitID: "u-1", Text: t1, ByteStart: 0, ByteEnd: len(t1)},
			{SourceID: "src-docs", Version: 1, ContentDigest: c1, UnitID: "u-2", Text: t2, ByteStart: 100, ByteEnd: 100 + len(t2)},
		},
	}
	prepRes1, err := handleGateway(context.Background(), prepReq)
	if err != nil || prepRes1.Status != "ok" || prepRes1.PrepareBatches == nil {
		t.Fatalf("prepare-batches failed: res=%+v err=%v", prepRes1, err)
	}
	prepRes2, err := handleGateway(context.Background(), prepReq)
	if err != nil || prepRes1.PrepareBatches.BatchSetDigest != prepRes2.PrepareBatches.BatchSetDigest {
		t.Fatalf("prepare-batches non-deterministic")
	}
	if prepRes1.PrepareBatches.TotalUnits != 3 || prepRes1.PrepareBatches.BatchCount != 2 {
		t.Fatalf("expected 3 units in 2 batches, got %+v", prepRes1.PrepareBatches)
	}

	// Flatten prepared items (deterministic sorted order: src-docs/u-1, src-docs/u-2, src-ship/u-3)
	var packedUnits []PackedUnitInput
	origTexts := map[string]string{"u-1": t1, "u-2": t2, "u-3": t3}
	for _, b := range prepRes1.PrepareBatches.Batches {
		for _, item := range b.Items {
			packedUnits = append(packedUnits, PackedUnitInput{
				SourceID: item.SourceID, Version: item.Version, ContentDigest: item.ContentDigest,
				UnitID: item.UnitID, Text: origTexts[item.UnitID],
				ByteStart: item.ByteStart, ByteEnd: item.ByteEnd, InputSha256: item.InputSha256,
			})
		}
	}

	// 2. pack-embeddings (unnormalized host vectors -> L2-normalized embedding-vec-v1 artifact)
	packReq := baseFrame("pack-embeddings")
	packReq.PackEmbeddings = &PackEmbeddingsRequest{
		GenerationID:  "55555555-5555-4555-8555-555555555555",
		PackageDigest: packReq.PackageDigest,
		ConfigDigest:  packReq.ConfigurationDigest,
		ModelID:       "text-embedding-3-small",
		Dimensions:    4,
		Units:         packedUnits,
		Vectors: []HostEmbeddingVector{
			{UnitID: "u-1", InputSha256: packedUnits[0].InputSha256, Values: []float64{3.0, 4.0, 0.0, 0.0}},  // norm [0.6, 0.8, 0, 0]
			{UnitID: "u-2", InputSha256: packedUnits[1].InputSha256, Values: []float64{0.0, 0.0, 10.0, 0.0}}, // norm [0, 0, 1, 0]
			{UnitID: "u-3", InputSha256: packedUnits[2].InputSha256, Values: []float64{0.0, 0.0, 0.0, 5.0}},  // norm [0, 0, 0, 1]
		},
	}
	packRes, err := handleGateway(context.Background(), packReq)
	if err != nil || packRes.Status != "ok" || packRes.PackEmbeddings == nil {
		t.Fatalf("pack-embeddings failed: res=%+v err=%v", packRes, err)
	}
	art := packRes.PackEmbeddings.EmbeddingIndex
	if art.Format != embeddingFormatV1 || art.EntryCount() != 3 || !validDigest(art.IndexSha256) {
		t.Fatalf("invalid packed artifact: %+v", packRes.PackEmbeddings)
	}

	// 3. score-query (hybrid fusion + exact byte spans + unauthorized source filtering)
	scoreReq := baseFrame("score-query")
	scoreReq.ScoreQuery = &ScoreQueryRequest{
		WorkspaceID:  "ws-emb-1",
		PrincipalID:  "principal-emb-1",
		ModelID:      "text-embedding-3-small",
		Dimensions:   4,
		QueryVector:  []float64{0.0, 0.0, 2.0, 0.1},
		LexicalQuery: "invoice receipt",
		MinCosine:    0.1,
		MaxResults:   5,
		AllowedSourceVersions: []AllowedSourceVersion{
			{SourceID: "src-docs", Version: 1, ContentDigest: c1},
			// src-ship intentionally NOT allowed (revoked/unauthorized)!
		},
		EmbeddingIndex: art,
	}
	scoreRes, err := handleGateway(context.Background(), scoreReq)
	if err != nil || scoreRes.Status != "ok" || scoreRes.ScoreQuery == nil {
		t.Fatalf("score-query failed: res=%+v err=%v", scoreRes, err)
	}
	cits := scoreRes.ScoreQuery.Citations
	if len(cits) != 1 || cits[0].SourceID != "src-docs" || cits[0].UnitID != "u-2" ||
		cits[0].ByteStart != 100 || cits[0].ByteEnd != 100+len(t2) || cits[0].Snippet != t2 {
		t.Fatalf("unexpected citations: %+v", cits)
	}
	for _, c := range cits {
		if c.SourceID == "src-ship" {
			t.Fatalf("unauthorized source src-ship leaked: %+v", c)
		}
	}
}

func (a EmbeddingIndexArtifact) EntryCount() int { return len(a.Entries) }

func TestSecurityAndDriftNegatives(t *testing.T) {
	c1 := strings.Repeat("a", 64)
	txt := "Warranty guide"
	normHash := sha256Hex([]byte(txt))
	unit := PackedUnitInput{
		SourceID: "src-1", Version: 1, ContentDigest: c1,
		UnitID: "u-1", Text: txt, ByteStart: 0, ByteEnd: len(txt), InputSha256: normHash,
	}

	// Build a valid artifact first.
	packReq := baseFrame("pack-embeddings")
	packReq.PackEmbeddings = &PackEmbeddingsRequest{
		GenerationID: "55555555-5555-4555-8555-555555555555",
		PackageDigest: packReq.PackageDigest, ConfigDigest: packReq.ConfigurationDigest,
		ModelID: "embed-v1", Dimensions: 3, Units: []PackedUnitInput{unit},
		Vectors: []HostEmbeddingVector{{UnitID: "u-1", InputSha256: normHash, Values: []float64{1, 0, 0}}},
	}
	packed, err := handleGateway(context.Background(), packReq)
	if err != nil || packed.Status != "ok" {
		t.Fatalf("setup pack failed: %+v err=%v", packed, err)
	}
	validArt := packed.PackEmbeddings.EmbeddingIndex

	// 1. Zero vector rejected
	zeroReq := *packReq.PackEmbeddings
	zeroReq.Vectors = []HostEmbeddingVector{{UnitID: "u-1", InputSha256: normHash, Values: []float64{0, 0, 0}}}
	if _, err := runPackEmbeddings(context.Background(), packReq, &zeroReq); !errors.Is(err, errZeroVector) {
		t.Fatalf("expected errZeroVector, got %v", err)
	}

	// 2. NaN / Inf / float32 overflow rejected
	for _, bad := range [][]float64{{math.NaN(), 1, 0}, {math.Inf(1), 0, 0}, {1e40, 0, 0}, {1, 0}} {
		badReq := *packReq.PackEmbeddings
		badReq.Vectors = []HostEmbeddingVector{{UnitID: "u-1", InputSha256: normHash, Values: bad}}
		if _, err := runPackEmbeddings(context.Background(), packReq, &badReq); !errors.Is(err, errInvalidVector) {
			t.Fatalf("expected errInvalidVector for %v, got %v", bad, err)
		}
	}

	// 3. Vector count mismatch rejected
	cntReq := *packReq.PackEmbeddings
	cntReq.Vectors = nil
	if _, err := runPackEmbeddings(context.Background(), packReq, &cntReq); !errors.Is(err, errVectorCountMismatch) {
		t.Fatalf("expected errVectorCountMismatch, got %v", err)
	}

	// 4. Model ID drift rejected at score-query
	modelDrift := &ScoreQueryRequest{
		WorkspaceID: "ws-1", PrincipalID: "p-1", ModelID: "embed-v2", Dimensions: 3,
		QueryVector: []float64{1, 0, 0}, MaxResults: 5,
		AllowedSourceVersions: []AllowedSourceVersion{{SourceID: "src-1", Version: 1, ContentDigest: c1}},
		EmbeddingIndex:        validArt,
	}
	if _, err := runScoreQuery(context.Background(), modelDrift); !errors.Is(err, errModelDrift) {
		t.Fatalf("expected errModelDrift on modelId mismatch, got %v", err)
	}

	// 5. Dimensions drift rejected at score-query
	dimDrift := *modelDrift
	dimDrift.ModelID = "embed-v1"
	dimDrift.Dimensions = 4
	dimDrift.QueryVector = []float64{1, 0, 0, 0}
	if _, err := runScoreQuery(context.Background(), &dimDrift); !errors.Is(err, errModelDrift) {
		t.Fatalf("expected errModelDrift on dimensions mismatch, got %v", err)
	}

	// 6. Tampered embedding index digest rejected
	tampered := validArt
	tampered.IndexSha256 = strings.Repeat("f", 64)
	tampReq := *modelDrift
	tampReq.ModelID = "embed-v1"
	tampReq.EmbeddingIndex = tampered
	if _, err := runScoreQuery(context.Background(), &tampReq); !errors.Is(err, errTamperedIndex) {
		t.Fatalf("expected errTamperedIndex, got %v", err)
	}

	// 7. Unknown field rejected at stdio framing layer (zero output)
	var outBuf bytes.Buffer
	badJSON := `{"version":"aboard.knowledge-runtime/1","operation":"prepare-batches","generation":"1","packageDigest":"` +
		strings.Repeat("1", 64) + `","configurationDigest":"` + strings.Repeat("2", 64) + `","unexpectedField":true}` + "\n"
	if err := serveGateway(context.Background(), strings.NewReader(badJSON), &outBuf, handleGateway); !errors.Is(err, knowledge.ErrPluginProtocol) || outBuf.Len() != 0 {
		t.Fatalf("expected ErrPluginProtocol with empty stdout, got err=%v out=%q", err, outBuf.String())
	}

	// 8. Round-trip stdio framing happy path
	validLine, _ := json.Marshal(packReq)
	outBuf.Reset()
	if err := serveGateway(context.Background(), bytes.NewReader(append(validLine, '\n')), &outBuf, handleGateway); err != nil {
		t.Fatalf("serveGateway happy path failed: %v", err)
	}
	var decoded GatewayResult
	if err := decodeGatewayFrame(bytes.TrimSuffix(outBuf.Bytes(), []byte("\n")), &decoded); err != nil || decoded.Status != "ok" {
		t.Fatalf("decoded result invalid: %+v err=%v", decoded, err)
	}
}
