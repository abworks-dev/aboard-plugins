package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
	"github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider/egress"
)

const (
	maxQueryBytes      = 8192
	maxCandidates      = 500
	maxSnippetBytes    = 65536
	maxRemoteBodyBytes = 4 << 20
	maxRationaleBytes  = 256
	bm25K1             = 1.2
	bm25B              = 0.75
	defaultRemoteModel = "rerank-v1"
)

var (
	errRerankBinding  = errors.New("invalid Knowledge rerank binding")
	errRerankRequest  = errors.New("invalid Knowledge rerank request")
	errRerankBudget   = errors.New("Knowledge rerank budget exceeded")
	errRerankScores   = errors.New("invalid Knowledge rerank score invariants")
	errRerankUpstream = errors.New("external rerank gateway request failed")
)

// gatewayConfig configures the optional external Rerank API gateway.
// When Endpoint is empty, rerank runs 100% offline with zero network calls.
type gatewayConfig struct {
	Endpoint          string
	APIKey            string
	Model             string
	AllowLoopbackHTTP bool
	ProxyURL          string
	LookupNetIP       func(ctx context.Context, network, host string) ([]netip.Addr, error)
}

func gatewayConfigFromEnv() gatewayConfig {
	allowLoopback := strings.EqualFold(strings.TrimSpace(os.Getenv("ABOARD_RERANK_ALLOW_LOOPBACK")), "true") ||
		strings.TrimSpace(os.Getenv("ABOARD_RERANK_ALLOW_LOOPBACK")) == "1"
	return gatewayConfig{
		Endpoint:          strings.TrimSpace(os.Getenv("ABOARD_RERANK_ENDPOINT")),
		APIKey:            strings.TrimSpace(os.Getenv("ABOARD_RERANK_API_KEY")),
		Model:             strings.TrimSpace(os.Getenv("ABOARD_RERANK_MODEL")),
		AllowLoopbackHTTP: allowLoopback,
		ProxyURL:          strings.TrimSpace(os.Getenv("ABOARD_RERANK_PROXY_URL")),
	}
}

func handle(ctx context.Context, frame knowledge.PluginRequest) (knowledge.PluginResult, error) {
	return handleWithConfig(ctx, frame, gatewayConfigFromEnv())
}

func handleWithConfig(ctx context.Context, frame knowledge.PluginRequest, cfg gatewayConfig) (knowledge.PluginResult, error) {
	if frame.Operation != "rerank" || frame.Rerank == nil ||
		frame.Source != nil || frame.Index != nil || frame.Retrieval != nil || frame.Chunk != nil {
		return knowledge.PluginResult{}, knowledge.ErrPluginProtocol
	}
	result := knowledge.PluginResult{
		Version:             frame.Version,
		Operation:           frame.Operation,
		Generation:          frame.Generation,
		PackageDigest:       frame.PackageDigest,
		ConfigurationDigest: frame.ConfigurationDigest,
		Status:              "ok",
	}
	reranked, err := rerankCandidates(ctx, frame, cfg)
	if err != nil {
		secrets := secretMap(cfg.APIKey)
		result.Status = "error"
		result.Error = egress.RedactText(err.Error(), secrets, 512)
		return result, nil
	}
	result.Rerank = &reranked
	if _, err := knowledge.EncodePluginFrame(result); err != nil {
		result.Rerank = nil
		result.Status, result.Error = "error", "Knowledge rerank result exceeds the frame budget"
	}
	return result, nil
}

func rerankCandidates(ctx context.Context, frame knowledge.PluginRequest, cfg gatewayConfig) (knowledge.PluginRerankResult, error) {
	if ctx == nil {
		return knowledge.PluginRerankResult{}, errRerankRequest
	}
	in := frame.Rerank
	if frame.Version != knowledge.PluginProtocolVersion || !validID(frame.Generation, 128) ||
		!validDigest(frame.PackageDigest) || !validDigest(frame.ConfigurationDigest) ||
		!validDigest(in.PackageDigest) || !validDigest(in.ConfigDigest) ||
		frame.PackageDigest != in.PackageDigest || frame.ConfigurationDigest != in.ConfigDigest {
		return knowledge.PluginRerankResult{}, errRerankBinding
	}
	trimmedQuery := strings.TrimSpace(in.Query)
	if !validID(in.WorkspaceID, 128) || !validID(in.PrincipalID, 128) ||
		!utf8.ValidString(in.Query) || strings.ContainsRune(in.Query, 0) ||
		trimmedQuery == "" || len(in.Query) > maxQueryBytes ||
		in.TopK < 0 || len(in.Candidates) == 0 || len(in.Candidates) > maxCandidates ||
		in.Budget.MaxBytes < 0 || in.Budget.MaxResults < 0 || in.Budget.Timeout < 0 {
		return knowledge.PluginRerankResult{}, errRerankRequest
	}

	if in.Budget.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(in.Budget.Timeout))
		defer cancel()
	}

	limitBytes := int64(maxCandidates * maxSnippetBytes)
	if in.Budget.MaxBytes > 0 {
		limitBytes = min(limitBytes, in.Budget.MaxBytes)
	}

	seenIdx := make(map[int]bool, len(in.Candidates))
	var totalBytes int64
	for _, c := range in.Candidates {
		if c.CandidateIndex < 0 || c.CandidateIndex >= len(in.Candidates) || seenIdx[c.CandidateIndex] {
			return knowledge.PluginRerankResult{}, errRerankRequest
		}
		seenIdx[c.CandidateIndex] = true
		if !utf8.ValidString(c.Snippet) || strings.ContainsRune(c.Snippet, 0) || len(c.Snippet) > maxSnippetBytes ||
			!utf8.ValidString(c.Title) || strings.ContainsRune(c.Title, 0) ||
			math.IsNaN(c.InitialScore) || math.IsInf(c.InitialScore, 0) {
			return knowledge.PluginRerankResult{}, errRerankRequest
		}
		for _, h := range c.HeadingPath {
			if !utf8.ValidString(h) || strings.ContainsRune(h, 0) {
				return knowledge.PluginRerankResult{}, errRerankRequest
			}
		}
		totalBytes += int64(len(c.Snippet) + len(c.Title))
		if totalBytes > limitBytes {
			return knowledge.PluginRerankResult{}, errRerankBudget
		}
	}

	topK := len(in.Candidates)
	if in.TopK > 0 && in.TopK < topK {
		topK = in.TopK
	}
	if in.Budget.MaxResults > 0 && in.Budget.MaxResults < topK {
		topK = in.Budget.MaxResults
	}

	var (
		scores []knowledge.PluginRerankScore
		mode   string
		err    error
	)
	if cfg.Endpoint != "" {
		mode = "external-gateway"
		scores, err = rerankExternalGateway(ctx, in, topK, cfg)
	} else {
		mode = "offline-bm25"
		scores, err = rerankOfflineBM25(ctx, in, topK)
	}
	if err != nil {
		return knowledge.PluginRerankResult{}, err
	}
	if err := validateEmittedScores(in.Candidates, scores, topK); err != nil {
		return knowledge.PluginRerankResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return knowledge.PluginRerankResult{}, err
	}
	return knowledge.PluginRerankResult{
		GenerationID:  frame.Generation,
		PackageDigest: in.PackageDigest,
		ConfigDigest:  in.ConfigDigest,
		Scores:        scores,
		Summary:       fmt.Sprintf("reranked mode=%s candidates=%d returned=%d", mode, len(in.Candidates), len(scores)),
	}, nil
}

func rerankOfflineBM25(ctx context.Context, in *knowledge.PluginRerankRequest, topK int) ([]knowledge.PluginRerankScore, error) {
	queryLower := strings.ToLower(strings.TrimSpace(in.Query))
	qTerms := uniqueTerms(tokenize(queryLower))

	n := len(in.Candidates)
	docTerms := make([][]string, n)
	docFreq := make(map[string]int, len(qTerms))
	totalLen := 0
	for i, c := range in.Candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		combined := strings.Join([]string{c.Title, strings.Join(c.HeadingPath, " "), c.Snippet}, " ")
		toks := tokenize(strings.ToLower(combined))
		docTerms[i] = toks
		totalLen += len(toks)
		seen := make(map[string]bool, len(qTerms))
		for _, tok := range toks {
			if !seen[tok] {
				seen[tok] = true
				docFreq[tok]++
			}
		}
	}
	avgDL := 1.0
	if n > 0 && totalLen > 0 {
		avgDL = float64(totalLen) / float64(n)
	}

	scored := make([]knowledge.PluginRerankScore, 0, n)
	for i, c := range in.Candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tf := make(map[string]int, len(qTerms))
		for _, tok := range docTerms[i] {
			tf[tok]++
		}
		dl := float64(len(docTerms[i]))
		bm25 := 0.0
		matched := 0
		for _, qt := range qTerms {
			f := tf[qt]
			if f == 0 {
				continue
			}
			matched++
			df := float64(docFreq[qt])
			idf := math.Log(1.0 + (float64(n)-df+0.5)/(df+0.5))
			denom := float64(f) + bm25K1*(1.0-bm25B+bm25B*(dl/avgDL))
			bm25 += idf * (float64(f) * (bm25K1 + 1.0)) / denom
		}

		// Normalize BM25 smoothly into [0, 1) and fuse phrase + heading/title + clamped initial score.
		bm25Norm := 0.0
		if bm25 > 0 {
			bm25Norm = bm25 / (bm25 + 1.5)
		}
		snippetLower := strings.ToLower(c.Snippet)
		titleHeadingLower := strings.ToLower(c.Title + " " + strings.Join(c.HeadingPath, " "))
		exactPhrase := queryLower != "" && (strings.Contains(snippetLower, queryLower) || strings.Contains(titleHeadingLower, queryLower))
		phraseBonus := 0.0
		if exactPhrase {
			phraseBonus = 0.35
		}
		headingMatch := 0
		for _, qt := range qTerms {
			if strings.Contains(titleHeadingLower, qt) {
				headingMatch++
			}
		}
		headingBonus := 0.0
		if len(qTerms) > 0 && headingMatch > 0 {
			headingBonus = 0.20 * (float64(headingMatch) / float64(len(qTerms)))
		}
		initClamped := math.Max(0, math.Min(1, c.InitialScore))
		finalScore := roundScore(0.55*bm25Norm + phraseBonus + headingBonus + 0.25*initClamped)

		scored = append(scored, knowledge.PluginRerankScore{
			CandidateIndex: c.CandidateIndex,
			Score:          finalScore,
			Rationale: fmt.Sprintf(
				"offline-bm25: matched=%d/%d phrase=%t heading=%d",
				matched, len(qTerms), exactPhrase, headingMatch,
			),
		})
	}

	slices.SortStableFunc(scored, func(a, b knowledge.PluginRerankScore) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.CandidateIndex, b.CandidateIndex)
	})
	if len(scored) > topK {
		scored = scored[:topK]
	}
	return scored, nil
}

type remoteRerankPayload struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n"`
}

type remoteRerankResponse struct {
	Results []struct {
		Index          *int     `json:"index"`
		RelevanceScore *float64 `json:"relevance_score"`
		Score          *float64 `json:"score"`
	} `json:"results"`
}

func rerankExternalGateway(ctx context.Context, in *knowledge.PluginRerankRequest, topK int, cfg gatewayConfig) ([]knowledge.PluginRerankScore, error) {
	secrets := secretMap(cfg.APIKey)
	timeout := egress.DefaultTimeout
	if in.Budget.Timeout > 0 {
		timeout = min(timeout, time.Duration(in.Budget.Timeout))
	}
	client, err := egress.NewClient(egress.Config{
		BaseURL:           cfg.Endpoint,
		AllowLoopbackHTTP: cfg.AllowLoopbackHTTP,
		ProxyURL:          cfg.ProxyURL,
		Timeout:           timeout,
		Secrets:           secrets,
		LookupNetIP:       cfg.LookupNetIP,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %s", errRerankUpstream, egress.RedactText(err.Error(), secrets, 256))
	}

	model := cfg.Model
	if model == "" {
		model = defaultRemoteModel
	}
	docs := make([]string, len(in.Candidates))
	for i, c := range in.Candidates {
		if c.Title != "" {
			docs[i] = c.Title + "\n" + c.Snippet
		} else {
			docs[i] = c.Snippet
		}
	}
	bodyBytes, err := json.Marshal(remoteRerankPayload{
		Model:     model,
		Query:     in.Query,
		Documents: docs,
		TopN:      topK,
	})
	if err != nil {
		return nil, errRerankUpstream
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.EndpointURL("", nil), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid request", errRerankUpstream)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", errRerankUpstream, client.RedactText(err.Error(), 256))
	}
	rawBody, readErr := client.ReadBody(resp, maxRemoteBodyBytes)
	if readErr != nil {
		return nil, fmt.Errorf("%w: %s", errRerankUpstream, client.RedactText(readErr.Error(), 256))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := client.RedactText(string(rawBody), 256)
		return nil, fmt.Errorf("%w: status=%d body=%s", errRerankUpstream, resp.StatusCode, msg)
	}

	var parsed remoteRerankResponse
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return nil, fmt.Errorf("%w: malformed JSON response", errRerankUpstream)
	}
	if len(parsed.Results) == 0 || len(parsed.Results) > len(in.Candidates) {
		return nil, errRerankScores
	}

	scores := make([]knowledge.PluginRerankScore, 0, len(parsed.Results))
	seen := make(map[int]bool, len(parsed.Results))
	for _, item := range parsed.Results {
		if item.Index == nil {
			return nil, errRerankScores
		}
		pos := *item.Index
		if pos < 0 || pos >= len(in.Candidates) {
			return nil, errRerankScores
		}
		var scoreVal float64
		switch {
		case item.RelevanceScore != nil:
			scoreVal = *item.RelevanceScore
		case item.Score != nil:
			scoreVal = *item.Score
		default:
			return nil, errRerankScores
		}
		if math.IsNaN(scoreVal) || math.IsInf(scoreVal, 0) {
			return nil, errRerankScores
		}
		candIdx := in.Candidates[pos].CandidateIndex
		if seen[candIdx] {
			return nil, errRerankScores
		}
		seen[candIdx] = true
		scores = append(scores, knowledge.PluginRerankScore{
			CandidateIndex: candIdx,
			Score:          roundScore(scoreVal),
			Rationale:      client.RedactText(fmt.Sprintf("external-gateway:%s", model), maxRationaleBytes),
		})
	}
	slices.SortStableFunc(scores, func(a, b knowledge.PluginRerankScore) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.CandidateIndex, b.CandidateIndex)
	})
	if len(scores) > topK {
		scores = scores[:topK]
	}
	return scores, nil
}

func validateEmittedScores(candidates []knowledge.PluginRerankCandidate, scores []knowledge.PluginRerankScore, topK int) error {
	if len(scores) == 0 || len(scores) > topK || len(scores) > len(candidates) {
		return errRerankScores
	}
	allowed := make(map[int]bool, len(candidates))
	for _, c := range candidates {
		allowed[c.CandidateIndex] = true
	}
	seen := make(map[int]bool, len(scores))
	for _, s := range scores {
		if !allowed[s.CandidateIndex] || seen[s.CandidateIndex] {
			return errRerankScores
		}
		if math.IsNaN(s.Score) || math.IsInf(s.Score, 0) {
			return errRerankScores
		}
		seen[s.CandidateIndex] = true
	}
	return nil
}

func tokenize(text string) []string {
	var tokens []string
	var hanRun []rune
	flushHan := func() {
		for _, r := range hanRun {
			tokens = append(tokens, string(r))
		}
		for i := 0; i+1 < len(hanRun); i++ {
			tokens = append(tokens, string(hanRun[i:i+2]))
		}
		hanRun = hanRun[:0]
	}
	start := -1
	flushWord := func(end int) {
		if start >= 0 {
			tokens = append(tokens, text[start:end])
			start = -1
		}
	}
	for offset, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord(offset)
			hanRun = append(hanRun, r)
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			flushHan()
			if start < 0 {
				start = offset
			}
		default:
			flushWord(offset)
			flushHan()
		}
	}
	flushWord(len(text))
	flushHan()
	return tokens
}

func uniqueTerms(terms []string) []string {
	seen := make(map[string]bool, len(terms))
	out := make([]string, 0, len(terms))
	for _, t := range terms {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func roundScore(v float64) float64 {
	return math.Round(v*1e6) / 1e6
}

func secretMap(apiKey string) map[string]string {
	if apiKey == "" {
		return nil
	}
	return map[string]string{"apiKey": apiKey}
}

func validID(value string, limit int) bool {
	return value != "" && len(value) <= limit*utf8.UTFMax && utf8.ValidString(value) &&
		utf8.RuneCountInString(value) <= limit && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
