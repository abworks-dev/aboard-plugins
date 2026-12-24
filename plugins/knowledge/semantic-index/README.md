# Semantic Vector Index Plugin (`aboard.knowledge.index.semantic@1.0.0`)

Pure Go `1.27.2` standard-library + locked `pluginsdk/knowledge@v1.0.0` v2 `knowledge.index` plugin (zero network access, zero third-party Go dependencies).

## Capabilities

- Accepts `existing`, `srt`, `vtt`, `txt`, `xlsx`, and `pdf-text` parsed source documents over `aboard.knowledge-runtime/1`.
- Supports two index formats:
  - `semantic-vec-v1`: computes a deterministic 128-dimensional L2-normalized `int8`-quantized dense vector (`vec1:<base64>`) strictly from each unit's own bytes (sublinear TF over char n-grams, normalized Latin stems, CJK unigrams/bigrams/trigrams, and bilingual EN/CJK concept clusters via signed 2-projection FNV-1a feature hashing — **zero cross-source IDF leakage**), stored in `entry.Terms[0]` alongside lexical tokens.
  - `index-v1`: emits strictly verbatim substrings from `entry.Text` in `entry.Terms` for full compatibility with Host partial-view substring verification.
- Validates outer platform binding `frame.Generation` independently from inner Knowledge index `generation.ID` UUID, rejects mismatched bindings/digests fail-closed, and produces byte-identical artifacts across repeated builds.
