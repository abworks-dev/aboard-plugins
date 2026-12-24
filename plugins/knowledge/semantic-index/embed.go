package main

import (
	"context"
	"encoding/base64"
	"hash/fnv"
	"math"
	"strings"
	"unicode"
)

const (
	embeddingDim    = 128
	vectorTermTag   = "vec1:"
	quantScale      = 127.0
	maxFeatureCount = 4096
)

var conceptClusters = map[string]string{
	// Refund / return / reimbursement
	"refund": "c:refund", "return": "c:refund", "reimburse": "c:refund", "chargeback": "c:refund",
	"退": "c:refund", "退款": "c:refund", "退货": "c:refund", "退费": "c:refund", "赔付": "c:refund", "补偿": "c:refund",
	// Billing / invoice / receipt / payment
	"invoice": "c:billing", "bill": "c:billing", "receipt": "c:billing", "payment": "c:billing", "tax": "c:billing",
	"发票": "c:billing", "账单": "c:billing", "收据": "c:billing", "开票": "c:billing", "付款": "c:billing", "结算": "c:billing",
	// Warranty / repair / after-sales support
	"warranty": "c:warranty", "guarantee": "c:warranty", "repair": "c:warranty", "support": "c:warranty", "aftersale": "c:warranty",
	"质保": "c:warranty", "保修": "c:warranty", "维修": "c:warranty", "售后": "c:warranty", "维保": "c:warranty",
	// Pricing / cost / fee / discount
	"price": "c:pricing", "cost": "c:pricing", "fee": "c:pricing", "discount": "c:pricing", "quote": "c:pricing", "amount": "c:pricing",
	"价格": "c:pricing", "费用": "c:pricing", "报价": "c:pricing", "优惠": "c:pricing", "金额": "c:pricing", "单价": "c:pricing",
	// Shipping / delivery / logistics
	"ship": "c:shipping", "deliver": "c:shipping", "freight": "c:shipping", "courier": "c:shipping", "dispatch": "c:shipping", "logistics": "c:shipping",
	"物流": "c:shipping", "发货": "c:shipping", "快递": "c:shipping", "配送": "c:shipping", "运费": "c:shipping", "签收": "c:shipping",
	// Cancellation / revoke / terminate
	"cancel": "c:cancel", "revoke": "c:cancel", "abort": "c:cancel", "void": "c:cancel", "terminate": "c:cancel",
	"取消": "c:cancel", "撤销": "c:cancel", "作废": "c:cancel", "终止": "c:cancel", "撤权": "c:cancel",
	// Policy / rule / clause / contract / guideline
	"policy": "c:policy", "rule": "c:policy", "clause": "c:policy", "term": "c:policy", "guideline": "c:policy", "contract": "c:policy",
	"政策": "c:policy", "规则": "c:policy", "条款": "c:policy", "细则": "c:policy", "协议": "c:policy", "说明": "c:policy",
	// Security / auth / permission / access
	"security": "c:security", "auth": "c:security", "permission": "c:security", "access": "c:security", "audit": "c:security", "token": "c:security",
	"安全": "c:security", "权限": "c:security", "授权": "c:security", "审计": "c:security", "鉴权": "c:security", "隔离": "c:security",
	// Inventory / stock / quantity
	"inventory": "c:inventory", "stock": "c:inventory", "quantity": "c:inventory", "warehouse": "c:inventory",
	"库存": "c:inventory", "数量": "c:inventory", "备货": "c:inventory", "仓储": "c:inventory",
}

func stemWord(word string) string {
	if len(word) <= 3 {
		return word
	}
	for _, s := range []struct {
		suffix string
		add    string
		minLen int
	}{
		{"ingly", "", 7},
		{"ation", "", 7},
		{"ments", "", 7},
		{"ment", "", 6},
		{"ness", "", 6},
		{"able", "", 6},
		{"ible", "", 6},
		{"ings", "", 6},
		{"ing", "", 5},
		{"ies", "y", 5},
		{"ied", "y", 5},
		{"ers", "", 5},
		{"ed", "", 4},
		{"es", "", 4},
		{"ly", "", 5},
		{"s", "", 4},
	} {
		if len(word) >= s.minLen && strings.HasSuffix(word, s.suffix) {
			stem := word[:len(word)-len(s.suffix)] + s.add
			if len(stem) >= 3 {
				if (s.suffix == "ing" || s.suffix == "ed") && len(stem) >= 4 && stem[len(stem)-1] == stem[len(stem)-2] {
					stem = stem[:len(stem)-1]
				}
				if _, ok := conceptClusters[stem+"e"]; ok {
					return stem + "e"
				}
				return stem
			}
		}
	}
	return word
}

func embedUnit(ctx context.Context, text string) ([embeddingDim]float32, error) {
	var vec [embeddingDim]float64
	type featEntry struct {
		count  float64
		weight float64
	}
	counts := make(map[string]featEntry)
	addFeat := func(key string, weight float64) {
		if existing, exists := counts[key]; exists {
			existing.count += 1.0
			if weight > existing.weight {
				existing.weight = weight
			}
			counts[key] = existing
			return
		}
		if len(counts) >= maxFeatureCount {
			return
		}
		counts[key] = featEntry{count: 1.0, weight: weight}
	}
	addConcept := func(concept string, weight float64) {
		addFeat(concept+"#0", weight)
		addFeat(concept+"#1", weight)
		addFeat(concept+"#2", weight)
	}

	var hanRun []rune
	flushHan := func() {
		for i, r := range hanRun {
			s1 := string(r)
			addFeat("h1:"+s1, 0.45)
			if c, ok := conceptClusters[s1]; ok {
				addConcept(c, 1.4)
			}
			if i+1 < len(hanRun) {
				bi := string([]rune{r, hanRun[i+1]})
				addFeat("h2:"+bi, 1.1)
				if c, ok := conceptClusters[bi]; ok {
					addConcept(c, 2.4)
				}
			}
			if i+2 < len(hanRun) {
				tri := string([]rune{r, hanRun[i+1], hanRun[i+2]})
				addFeat("h3:"+tri, 0.8)
			}
		}
		hanRun = hanRun[:0]
	}

	var wordBuf strings.Builder
	flushWord := func() {
		if wordBuf.Len() == 0 {
			return
		}
		w := strings.ToLower(wordBuf.String())
		wordBuf.Reset()
		stem := stemWord(w)
		addFeat("w:"+w, 1.0)
		if stem != w {
			addFeat("s:"+stem, 1.2)
		}
		if c, ok := conceptClusters[w]; ok {
			addConcept(c, 2.4)
		} else if c, ok := conceptClusters[stem]; ok {
			addConcept(c, 2.4)
		}
		runes := []rune(stem)
		if len(runes) >= 3 {
			padded := append([]rune{'^'}, append(runes, '$')...)
			for i := 0; i+3 <= len(padded); i++ {
				addFeat("c3:"+string(padded[i:i+3]), 0.35)
			}
		} else if len(runes) == 2 {
			addFeat("c2:"+string(runes), 0.5)
		}
	}

	for _, r := range text {
		if err := ctx.Err(); err != nil {
			return [embeddingDim]float32{}, err
		}
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			hanRun = append(hanRun, r)
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			flushHan()
			wordBuf.WriteRune(r)
		default:
			flushWord()
			flushHan()
		}
	}
	flushWord()
	flushHan()

	for feat, entry := range counts {
		if err := ctx.Err(); err != nil {
			return [embeddingDim]float32{}, err
		}
		w := entry.weight * (1.0 + math.Log(entry.count))
		b1, sign1 := hashFeature(feat, 0x9e3779b97f4a7c15)
		vec[b1] += sign1 * w
		b2, sign2 := hashFeature(feat, 0xbf58476d1ce4e5b9)
		vec[b2] += sign2 * w * 0.5
	}

	var normSq float64
	for _, v := range vec {
		normSq += v * v
	}
	var out [embeddingDim]float32
	if normSq == 0 {
		return out, nil
	}
	invNorm := 1.0 / math.Sqrt(normSq)
	for i, v := range vec {
		out[i] = float32(v * invNorm)
	}
	return out, nil
}

func hashFeature(feature string, salt uint64) (int, float64) {
	h := fnv.New64a()
	var buf [8]byte
	for i := 0; i < 8; i++ {
		buf[i] = byte(salt >> (i * 8))
	}
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte(feature))
	sum := h.Sum64()
	bucket := int(sum % embeddingDim)
	sign := 1.0
	if (sum>>63)&1 == 1 {
		sign = -1.0
	}
	return bucket, sign
}

func encodeVectorTerm(v [embeddingDim]float32) string {
	raw := make([]byte, embeddingDim)
	for i, x := range v {
		q := math.Round(float64(x) * quantScale)
		if q > quantScale {
			q = quantScale
		} else if q < -quantScale {
			q = -quantScale
		}
		raw[i] = byte(int8(q))
	}
	return vectorTermTag + base64.RawStdEncoding.EncodeToString(raw)
}

func decodeVectorTerm(term string) ([embeddingDim]float32, bool) {
	var out [embeddingDim]float32
	if !strings.HasPrefix(term, vectorTermTag) {
		return out, false
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(term, vectorTermTag))
	if err != nil || len(raw) != embeddingDim {
		return out, false
	}
	var normSq float64
	for i, b := range raw {
		val := float64(int8(b)) / quantScale
		out[i] = float32(val)
		normSq += val * val
	}
	if normSq == 0 {
		return out, false
	}
	inv := float32(1.0 / math.Sqrt(normSq))
	for i := range out {
		out[i] *= inv
	}
	return out, true
}

func cosineSimilarity(a, b [embeddingDim]float32) float64 {
	var dot float64
	for i := 0; i < embeddingDim; i++ {
		dot += float64(a[i]) * float64(b[i])
	}
	if dot < 0 {
		return 0
	}
	if dot > 1 {
		return 1
	}
	return dot
}
