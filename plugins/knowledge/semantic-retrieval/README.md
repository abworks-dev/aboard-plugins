# Semantic Vector Hybrid Retrieval Plugin (`aboard.knowledge.retrieval.semantic@1.0.0`)

Pure Go `1.27.2` standard-library + locked `pluginsdk/knowledge@v1.0.0` v2 `knowledge.retrieval` plugin (zero network access, zero third-party Go dependencies).

## Capabilities

- Supports both `semantic-vec-v1` (decodes and validates precomputed 128-dim L2-normalized `int8` vectors from `entry.Terms[0]`) and `index-v1` (computes identical deterministic vectors on the fly for Host partial-view compatibility).
- Scores units via hybrid cosine + lexical ranking (`0.65 * cosine + 0.35 * lexical`), enabling cross-lingual EN/CJK, synonym, fuzzy morphology, and CJK sub-word semantic retrieval even with zero exact lexical overlap.
- Returns exact verifiable UTF-8 byte spans inside `entry.Text` (`unit.Text[start:end] == candidate.Text`) for every semantic or lexical hit.
- Enforces decoupled outer `frame.Generation` vs inner Knowledge `generation.ID` UUID, strict outer-vs-inner package/config lock separation, canonical index artifact SHA-256 verification, and fail-closed `allowed`-set revocation isolation.
