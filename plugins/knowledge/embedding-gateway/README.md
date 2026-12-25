# Model-Backed Knowledge Embedding Gateway Plugin (`aboard.knowledge.embedding.gateway@1.0.0`)

Pure Go `1.27.2` standard-library + locked `pluginsdk/knowledge@v1.0.0` v2 `knowledge.embedding` plugin (zero direct network access, zero secret access, zero third-party Go dependencies, bounded `32 MiB` stdio NDJSON framing).

## Security Boundary

- The worker **never** holds provider API keys, **never** reads environment secrets, and **never** opens network sockets.
- Host executes external/model embedding calls via its controlled `OpenAICompatEmbeddingGateway` and passes only normalized vectors and authorized units to this worker over framed stdio.

## Operations (`aboard.knowledge-runtime/1`)

1. `prepare-batches`: Validates document units (`sourceId`, `version`, `contentDigest`, `unitId`, `text`, `byteStart`, `byteEnd`), deterministically normalizes UTF-8 text (`\r\n` -> `\n`, trimmed), enforces `maxBatchTexts` / `maxBatchBytes`, and returns ordered `batches[]` + per-unit `inputSha256` and `batchSetDigest`.
2. `pack-embeddings`: Ingests Host-returned `modelId`, `dimensions`, and `float32` vectors (`embedding-vec-v1`), verifies vector count == unit count, exact `unitId` + `inputSha256` alignment, finite float32 values (rejecting `NaN`, `Inf`, overflow, wrong dimensions, and all-zero vectors), L2-normalizes deterministically, and emits `embeddingIndex` with canonical `indexSha256` and `modelFingerprint`.
3. `score-query`: Validates canonical `indexSha256`, exact `modelId`/`dimensions`/`modelFingerprint` parity against the Host-embedded `queryVector`, enforces `allowedSourceVersions` revocation filtering, fuses cosine + optional lexical scoring, and returns deterministically ranked verifiable citations bounded by `maxResults`.
