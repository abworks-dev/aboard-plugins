package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const (
	maxAllowedFields = 32
	maxAllowedSource = 256
	maxHits          = 128
	maxDSLSteps      = 64
	maxQueryLimit    = 50
	maxOutJSONRunes  = 8192
)

var (
	errInvalidInput   = errors.New("invalid external knowledge connector input")
	errForbiddenField = errors.New("forbidden credential, secret, or cross-workspace field")
	errUndeclared     = errors.New("undeclared outbound filter field")
	errBindingDrift   = errors.New("upstream hit instance or resource binding mismatch")
	errUnsupportedVnd = errors.New("unsupported upstream knowledge DSL vendor")
	errOutputLimit    = errors.New("canonical output exceeds tool schema maxLength")
)

var secretKeyFragments = []string{
	"apikey",
	"accesstoken",
	"refreshtoken",
	"authorization",
	"bearer",
	"clientsecret",
	"cookie",
	"credential",
	"passwd",
	"password",
	"privatekey",
	"secret",
	"sessionid",
	"token",
	"webhooksecret",
}

var secretExactKeys = map[string]bool{
	"auth":          true,
	"authheader":    true,
	"xauth":         true,
	"xapikey":       true,
	"accesskey":     true,
	"secretkey":     true,
	"signingkey":    true,
	"signingsecret": true,
}

var scopeOverrideKeys = map[string]bool{
	"workspace":       true,
	"workspaceid":     true,
	"workspaces":      true,
	"crossworkspace":  true,
	"tenant":          true,
	"tenantid":        true,
	"installation":    true,
	"installationid":  true,
	"principal":       true,
	"principalid":     true,
	"openepoch":       true,
	"allworkspaces":   true,
	"globalscope":     true,
}

func normalizeKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for _, r := range strings.ToLower(strings.TrimSpace(key)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isSecretKey(key string) bool {
	norm := normalizeKey(key)
	if norm == "" {
		return false
	}
	if secretExactKeys[norm] {
		return true
	}
	for _, frag := range secretKeyFragments {
		if strings.Contains(norm, frag) {
			return true
		}
	}
	return false
}

func isScopeOverrideKey(key string) bool {
	norm := normalizeKey(key)
	if scopeOverrideKeys[norm] {
		return true
	}
	return strings.Contains(norm, "workspace") || strings.Contains(norm, "tenant") ||
		strings.Contains(norm, "installation") || strings.Contains(norm, "openepoch")
}

func validSafeID(value string, limit int) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit &&
		strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) < 0 &&
		!strings.ContainsAny(value, "\\/")
}

func validFieldKey(value string) bool {
	if !validSafeID(value, 64) {
		return false
	}
	for _, r := range value {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

func validSHA256Hex(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func digestHex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func marshalCanonicalBounded(v any, maxRunes int) (string, string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", "", err
	}
	text := string(raw)
	if utf8.RuneCountInString(text) > maxRunes {
		return "", "", errOutputLimit
	}
	return text, digestHex(raw), nil
}

// --- Action 1: external.knowledge.prepare-query ---

type prepareQueryInput struct {
	InstanceID        *string `json:"instanceId"`
	ResourceID        *string `json:"resourceId"`
	WorkspaceID       *string `json:"workspaceId"`
	Query             *string `json:"query"`
	Limit             *int    `json:"limit"`
	AllowedFieldsJSON *string `json:"allowedFieldsJson"`
	FiltersJSON       *string `json:"filtersJson"`
}

type prepareQueryOutput struct {
	CanonicalRequestJSON string `json:"canonicalRequestJson"`
	RequestDigest        string `json:"requestDigest"`
	AllowedFieldCount    int    `json:"allowedFieldCount"`
	AppliedFilterCount   int    `json:"appliedFilterCount"`
}

type canonicalOutboundQuery struct {
	Filters     map[string]any `json:"filters"`
	InstanceID  string         `json:"instanceId"`
	Limit       int            `json:"limit"`
	Query       string         `json:"query"`
	ResourceID  string         `json:"resourceId"`
	WorkspaceID string         `json:"workspaceId"`
}

func handlePrepareQuery(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var req prepareQueryInput
	if err := sdk.DecodeStrict(input, &req); err != nil {
		return nil, errInvalidInput
	}
	if req.InstanceID == nil || req.ResourceID == nil || req.WorkspaceID == nil ||
		req.Query == nil || req.Limit == nil || req.AllowedFieldsJSON == nil || req.FiltersJSON == nil {
		return nil, errInvalidInput
	}
	if !validSafeID(*req.InstanceID, 128) || !validSafeID(*req.ResourceID, 128) || !validSafeID(*req.WorkspaceID, 128) {
		return nil, errInvalidInput
	}
	query := strings.TrimSpace(*req.Query)
	if query == "" || !utf8.ValidString(query) || strings.ContainsRune(query, 0) || utf8.RuneCountInString(query) > 2048 {
		return nil, errInvalidInput
	}
	if *req.Limit < 1 || *req.Limit > maxQueryLimit {
		return nil, errInvalidInput
	}

	var allowedFields []string
	if err := sdk.DecodeStrict([]byte(*req.AllowedFieldsJSON), &allowedFields); err != nil ||
		len(allowedFields) == 0 || len(allowedFields) > maxAllowedFields {
		return nil, errInvalidInput
	}
	allowedSet := make(map[string]bool, len(allowedFields))
	for _, field := range allowedFields {
		if !validFieldKey(field) || allowedSet[field] {
			return nil, errInvalidInput
		}
		if isSecretKey(field) || isScopeOverrideKey(field) {
			return nil, errForbiddenField
		}
		allowedSet[field] = true
	}

	var rawFilters map[string]any
	if err := sdk.DecodeStrict([]byte(*req.FiltersJSON), &rawFilters); err != nil || rawFilters == nil {
		return nil, errInvalidInput
	}
	if len(rawFilters) > maxAllowedFields {
		return nil, errInvalidInput
	}
	cleanFilters := make(map[string]any, len(rawFilters))
	for key, val := range rawFilters {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if isSecretKey(key) || isScopeOverrideKey(key) {
			return nil, errForbiddenField
		}
		if !allowedSet[key] {
			return nil, errUndeclared
		}
		cleanVal, err := validateFilterValue(val)
		if err != nil {
			return nil, err
		}
		cleanFilters[key] = cleanVal
	}

	outbound := canonicalOutboundQuery{
		Filters:     cleanFilters,
		InstanceID:  *req.InstanceID,
		Limit:       *req.Limit,
		Query:       query,
		ResourceID:  *req.ResourceID,
		WorkspaceID: *req.WorkspaceID,
	}
	canonicalText, reqDigest, err := marshalCanonicalBounded(outbound, maxOutJSONRunes)
	if err != nil {
		return nil, err
	}
	return json.Marshal(prepareQueryOutput{
		CanonicalRequestJSON: canonicalText,
		RequestDigest:        reqDigest,
		AllowedFieldCount:    len(allowedSet),
		AppliedFilterCount:   len(cleanFilters),
	})
}

func validateFilterValue(val any) (any, error) {
	switch v := val.(type) {
	case string:
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) || utf8.RuneCountInString(v) > 512 {
			return nil, errInvalidInput
		}
		return v, nil
	case bool:
		return v, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errInvalidInput
		}
		return v, nil
	case json.Number:
		return v, nil
	case []any:
		if len(v) > 32 {
			return nil, errInvalidInput
		}
		out := make([]any, 0, len(v))
		for _, item := range v {
			switch iv := item.(type) {
			case string:
				if !utf8.ValidString(iv) || strings.ContainsRune(iv, 0) || utf8.RuneCountInString(iv) > 256 {
					return nil, errInvalidInput
				}
				out = append(out, iv)
			case bool:
				out = append(out, iv)
			case float64:
				if math.IsNaN(iv) || math.IsInf(iv, 0) {
					return nil, errInvalidInput
				}
				out = append(out, iv)
			default:
				return nil, errInvalidInput
			}
		}
		return out, nil
	default:
		// Reject nested maps or nil values in outbound filters to block hidden credential smuggling.
		return nil, errForbiddenField
	}
}

// --- Action 2: external.knowledge.verify-result ---

type verifyResultInput struct {
	InstanceID           *string `json:"instanceId"`
	ResourceID           *string `json:"resourceId"`
	ExpectedVersion      *string `json:"expectedVersion"`
	AllowedSourceIDsJSON *string `json:"allowedSourceIdsJson"`
	HitsJSON             *string `json:"hitsJson"`
}

type upstreamHit struct {
	InstanceID    string  `json:"instanceId"`
	ResourceID    string  `json:"resourceId"`
	SourceID      string  `json:"sourceId"`
	Version       string  `json:"version,omitempty"`
	ContentDigest string  `json:"contentDigest,omitempty"`
	UnitID        string  `json:"unitId"`
	Snippet       string  `json:"snippet"`
	Score         float64 `json:"score"`
}

type verifiedHit struct {
	InstanceID           string  `json:"instanceId"`
	ResourceID           string  `json:"resourceId"`
	SourceID             string  `json:"sourceId"`
	Version              string  `json:"version,omitempty"`
	ContentDigest        string  `json:"contentDigest,omitempty"`
	UnitID               string  `json:"unitId"`
	Snippet              string  `json:"snippet"`
	Score                float64 `json:"score"`
	Classification       string  `json:"classification"`
	PromotableToCitation bool    `json:"promotableToCitation"`
}

type verifyResultOutput struct {
	VerifiedHitsJSON          string `json:"verifiedHitsJson"`
	ResultDigest              string `json:"resultDigest"`
	VerifiableCount           int    `json:"verifiableCount"`
	UnverifiedClueCount       int    `json:"unverifiedClueCount"`
	RevokedExcludedCount      int    `json:"revokedExcludedCount"`
	VersionDriftRejectedCount int    `json:"versionDriftRejectedCount"`
}

func handleVerifyResult(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var req verifyResultInput
	if err := sdk.DecodeStrict(input, &req); err != nil {
		return nil, errInvalidInput
	}
	if req.InstanceID == nil || req.ResourceID == nil || req.ExpectedVersion == nil ||
		req.AllowedSourceIDsJSON == nil || req.HitsJSON == nil {
		return nil, errInvalidInput
	}
	if !validSafeID(*req.InstanceID, 128) || !validSafeID(*req.ResourceID, 128) || !validSafeID(*req.ExpectedVersion, 128) {
		return nil, errInvalidInput
	}

	var allowedSources []string
	if err := sdk.DecodeStrict([]byte(*req.AllowedSourceIDsJSON), &allowedSources); err != nil ||
		len(allowedSources) == 0 || len(allowedSources) > maxAllowedSource {
		return nil, errInvalidInput
	}
	allowedSet := make(map[string]bool, len(allowedSources))
	for _, src := range allowedSources {
		if !validSafeID(src, 128) || allowedSet[src] {
			return nil, errInvalidInput
		}
		allowedSet[src] = true
	}

	var hits []upstreamHit
	if err := sdk.DecodeStrict([]byte(*req.HitsJSON), &hits); err != nil || hits == nil || len(hits) > maxHits {
		return nil, errInvalidInput
	}

	verified := make([]verifiedHit, 0, len(hits))
	var verifiableCount, clueCount, revokedCount, driftCount int

	for _, hit := range hits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if hit.InstanceID != *req.InstanceID || hit.ResourceID != *req.ResourceID {
			return nil, errBindingDrift
		}
		if !validSafeID(hit.SourceID, 128) || !validSafeID(hit.UnitID, 128) ||
			!utf8.ValidString(hit.Snippet) || strings.ContainsRune(hit.Snippet, 0) ||
			strings.TrimSpace(hit.Snippet) == "" ||
			math.IsNaN(hit.Score) || math.IsInf(hit.Score, 0) || hit.Score < 0 || hit.Score > 1 {
			return nil, errInvalidInput
		}
		if hit.ContentDigest != "" && !validSHA256Hex(hit.ContentDigest) {
			return nil, errInvalidInput
		}
		if !allowedSet[hit.SourceID] {
			revokedCount++
			continue
		}
		trimmedVersion := strings.TrimSpace(hit.Version)
		if trimmedVersion != "" && trimmedVersion != *req.ExpectedVersion {
			driftCount++
			continue
		}

		classification := "unverified_clue"
		promotable := false
		if trimmedVersion == *req.ExpectedVersion {
			classification = "verifiable_citation"
			promotable = true
			verifiableCount++
		} else {
			// Unversioned hits are strictly unverified_clue and NEVER upgraded to verifiable_citation.
			clueCount++
		}
		verified = append(verified, verifiedHit{
			InstanceID:           hit.InstanceID,
			ResourceID:           hit.ResourceID,
			SourceID:             hit.SourceID,
			Version:              trimmedVersion,
			ContentDigest:        hit.ContentDigest,
			UnitID:               hit.UnitID,
			Snippet:              hit.Snippet,
			Score:                math.Round(hit.Score*10000) / 10000,
			Classification:       classification,
			PromotableToCitation: promotable,
		})
	}

	slices.SortStableFunc(verified, func(a, b verifiedHit) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		if a.SourceID != b.SourceID {
			return strings.Compare(a.SourceID, b.SourceID)
		}
		return strings.Compare(a.UnitID, b.UnitID)
	})

	verifiedText, resultDigest, err := marshalCanonicalBounded(verified, maxOutJSONRunes)
	if err != nil {
		return nil, err
	}
	return json.Marshal(verifyResultOutput{
		VerifiedHitsJSON:          verifiedText,
		ResultDigest:              resultDigest,
		VerifiableCount:           verifiableCount,
		UnverifiedClueCount:       clueCount,
		RevokedExcludedCount:      revokedCount,
		VersionDriftRejectedCount: driftCount,
	})
}

// --- Action 3: external.knowledge.convert-dsl (K-015) ---

type convertDSLInput struct {
	SourceVendor *string `json:"sourceVendor"`
	DSLJSON      *string `json:"dslJson"`
}

type knowledgeDSLDoc struct {
	Name        string              `json:"name"`
	Version     string              `json:"version,omitempty"`
	Credentials map[string]any      `json:"credentials,omitempty"`
	Secrets     map[string]any      `json:"secrets,omitempty"`
	Steps       []knowledgeDSLStep  `json:"steps"`
}

type knowledgeDSLStep struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"`
	Required *bool          `json:"required,omitempty"`
	Config   map[string]any `json:"config,omitempty"`
}

type dslDiffEntry struct {
	StepID         string         `json:"stepId"`
	SourceKind     string         `json:"sourceKind"`
	Required       bool           `json:"required"`
	Classification string         `json:"classification"`
	AboardTarget   string         `json:"aboardTarget,omitempty"`
	Note           string         `json:"note"`
	SanitizedCfg   map[string]any `json:"sanitizedConfig,omitempty"`
}

type dslDiffDocument struct {
	PipelineName            string         `json:"pipelineName"`
	SourceVendor            string         `json:"sourceVendor"`
	Entries                 []dslDiffEntry `json:"entries"`
	StrippedCredentialPaths []string       `json:"strippedCredentialPaths"`
	PublishBlocked          bool           `json:"publishBlocked"`
}

type convertDSLOutput struct {
	SourceVendor            string `json:"sourceVendor"`
	DiffJSON                string `json:"diffJson"`
	DiffDigest              string `json:"diffDigest"`
	CredentialsStripped     bool   `json:"credentialsStripped"`
	StrippedCredentialCount int    `json:"strippedCredentialCount"`
	MappableCount           int    `json:"mappableCount"`
	RewriteRequiredCount    int    `json:"rewriteRequiredCount"`
	VendorSpecificCount     int    `json:"vendorSpecificCount"`
	UnsupportedCount        int    `json:"unsupportedCount"`
	PublishBlocked          bool   `json:"publishBlocked"`
}

var knowledgeStepMappings = map[string]struct {
	class  string
	target string
	note   string
}{
	"document_loader":    {"mappable", "aboard.knowledge.source.*", "Maps directly to governed v2 Knowledge source plugins."},
	"text_splitter":      {"mappable", "aboard.knowledge.source.txt", "Maps to deterministic bounded UTF-8 block splitter."},
	"chunker":            {"mappable", "aboard.knowledge.source.txt", "Maps to deterministic bounded unit chunking."},
	"srt_parser":         {"mappable", "aboard.knowledge.source.srt", "Maps directly to SRT subtitle source plugin."},
	"vtt_parser":         {"mappable", "aboard.knowledge.source.vtt", "Maps directly to WebVTT subtitle source plugin."},
	"txt_parser":         {"mappable", "aboard.knowledge.source.txt", "Maps directly to plain-text source plugin."},
	"xlsx_parser":        {"mappable", "aboard.knowledge.source.xlsx", "Maps directly to bounded XLSX source plugin."},
	"pdf_parser":         {"mappable", "aboard.knowledge.source.pdf", "Maps directly to bounded PDF text source plugin."},
	"lexical_index":      {"mappable", "aboard.knowledge.index.attachment", "Maps directly to lexical attachment index builder."},
	"semantic_index":     {"mappable", "aboard.knowledge.embedding.gateway", "Maps directly to model-backed knowledge embedding gateway plugin."},
	"keyword_retrieval":  {"mappable", "aboard.knowledge.retrieval.terms", "Maps directly to lexical terms retrieval plugin."},
	"vector_retrieval":   {"mappable", "aboard.knowledge.embedding.gateway", "Maps directly to model-backed knowledge embedding gateway plugin."},
	"hybrid_retrieval":   {"mappable", "aboard.knowledge.embedding.gateway", "Maps directly to model-backed hybrid embedding+lexical retrieval gateway plugin."},
	"reranker":           {"rewrite_required", "host.mediated.rerank", "Requires Host-mediated reranker binding without worker credentials."},
	"metadata_filter":    {"rewrite_required", "external.knowledge.prepare-query", "Requires explicit allowlisted filter schema binding."},
	"query_rewrite":      {"rewrite_required", "workflow.step.query-rewrite", "Rewrite as explicit governed pre-retrieval workflow step."},
	"ocr_extract":        {"rewrite_required", "aboard.knowledge.source.pdf", "Requires explicit offline OCR/PDF extraction approval."},
	"external_kb_query":  {"rewrite_required", "external.knowledge.prepare-query", "Rewrite to pinned external connector instance + version verification."},
	"dify_dataset_sync":  {"vendor_specific", "", "Dify proprietary dataset sync; isolate outside core Aboard Knowledge."},
	"dify_annotation":    {"vendor_specific", "", "Dify proprietary annotation reply cache; non-portable extension."},
	"ragflow_raptor":     {"vendor_specific", "", "RAGFlow proprietary RAPTOR hierarchical summarizer; vendor-specific."},
	"ragflow_graphrag":   {"vendor_specific", "", "RAGFlow proprietary GraphRAG builder; vendor-specific."},
	"vendor_telemetry":   {"vendor_specific", "", "Vendor-specific telemetry hook; omitted from Aboard Knowledge pipeline."},
	"arbitrary_python":   {"unsupported", "", "Arbitrary code execution inside Knowledge pipeline is forbidden."},
	"shell_exec":         {"unsupported", "", "Host shell execution inside Knowledge pipeline is forbidden."},
	"direct_db_sql":      {"unsupported", "", "Direct SQL execution bypasses workspace authorization and is forbidden."},
	"unmanaged_webhook":  {"unsupported", "", "Unmanaged outbound webhook bypasses Host egress governance."},
	"credential_forward": {"unsupported", "", "Forwarding raw credentials into workers is forbidden."},
}

func handleConvertDSL(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var req convertDSLInput
	if err := sdk.DecodeStrict(input, &req); err != nil || req.SourceVendor == nil || req.DSLJSON == nil {
		return nil, errInvalidInput
	}
	vendor := strings.ToLower(strings.TrimSpace(*req.SourceVendor))
	if vendor != "dify" && vendor != "ragflow" {
		return nil, errUnsupportedVnd
	}

	var doc knowledgeDSLDoc
	if err := sdk.DecodeStrict([]byte(*req.DSLJSON), &doc); err != nil {
		return nil, errInvalidInput
	}
	if !validSafeID(doc.Name, 128) || len(doc.Steps) == 0 || len(doc.Steps) > maxDSLSteps {
		return nil, errInvalidInput
	}

	var strippedPaths []string
	if len(doc.Credentials) > 0 {
		for k := range doc.Credentials {
			strippedPaths = append(strippedPaths, "credentials."+k)
		}
	}
	if len(doc.Secrets) > 0 {
		for k := range doc.Secrets {
			strippedPaths = append(strippedPaths, "secrets."+k)
		}
	}

	seenSteps := make(map[string]bool, len(doc.Steps))
	entries := make([]dslDiffEntry, 0, len(doc.Steps))
	var mappable, rewriteReq, vendorSpec, unsupported int
	publishBlocked := false

	for _, step := range doc.Steps {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !validSafeID(step.ID, 128) || seenSteps[step.ID] || !validFieldKey(step.Kind) {
			return nil, errInvalidInput
		}
		seenSteps[step.ID] = true

		required := true
		if step.Required != nil {
			required = *step.Required
		}

		var sanitized map[string]any
		if len(step.Config) > 0 {
			sanitized = stripSecretsFromMap(step.Config, "steps."+step.ID+".config", &strippedPaths)
		}

		kindKey := strings.ToLower(strings.TrimSpace(step.Kind))
		mapping, known := knowledgeStepMappings[kindKey]
		if !known {
			mapping = struct {
				class  string
				target string
				note   string
			}{
				class: "unsupported",
				note:  fmt.Sprintf("Unknown step kind %q cannot be safely mapped.", step.Kind),
			}
		}

		switch mapping.class {
		case "mappable":
			mappable++
		case "rewrite_required":
			rewriteReq++
		case "vendor_specific":
			vendorSpec++
		default:
			unsupported++
		}
		// Only directly mappable steps can satisfy a required dependency.
		if required && mapping.class != "mappable" {
			publishBlocked = true
		}

		entries = append(entries, dslDiffEntry{
			StepID:         step.ID,
			SourceKind:     step.Kind,
			Required:       required,
			Classification: mapping.class,
			AboardTarget:   mapping.target,
			Note:           mapping.note,
			SanitizedCfg:   sanitized,
		})
	}

	slices.Sort(strippedPaths)
	if strippedPaths == nil {
		strippedPaths = []string{}
	}
	diffDoc := dslDiffDocument{
		PipelineName:            doc.Name,
		SourceVendor:            vendor,
		Entries:                 entries,
		StrippedCredentialPaths: strippedPaths,
		PublishBlocked:          publishBlocked,
	}
	diffText, diffDigest, err := marshalCanonicalBounded(diffDoc, maxOutJSONRunes)
	if err != nil {
		return nil, err
	}
	return json.Marshal(convertDSLOutput{
		SourceVendor:            vendor,
		DiffJSON:                diffText,
		DiffDigest:              diffDigest,
		CredentialsStripped:     len(strippedPaths) > 0,
		StrippedCredentialCount: len(strippedPaths),
		MappableCount:           mappable,
		RewriteRequiredCount:    rewriteReq,
		VendorSpecificCount:     vendorSpec,
		UnsupportedCount:        unsupported,
		PublishBlocked:          publishBlocked,
	})
}

func stripSecretsFromMap(src map[string]any, prefix string, stripped *[]string) map[string]any {
	out := make(map[string]any, len(src))
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		path := prefix + "." + k
		if isSecretKey(k) {
			*stripped = append(*stripped, path)
			continue
		}
		v := src[k]
		switch typed := v.(type) {
		case map[string]any:
			out[k] = stripSecretsFromMap(typed, path, stripped)
		case []any:
			out[k] = stripSecretsFromSlice(typed, path, stripped)
		default:
			out[k] = v
		}
	}
	return out
}

func stripSecretsFromSlice(src []any, prefix string, stripped *[]string) []any {
	out := make([]any, 0, len(src))
	for idx, item := range src {
		path := fmt.Sprintf("%s[%d]", prefix, idx)
		switch typed := item.(type) {
		case map[string]any:
			out = append(out, stripSecretsFromMap(typed, path, stripped))
		case []any:
			out = append(out, stripSecretsFromSlice(typed, path, stripped))
		default:
			out = append(out, item)
		}
	}
	return out
}
