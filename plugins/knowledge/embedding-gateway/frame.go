package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

// pluginFrameMaxBytes matches the 32 MiB Knowledge stdio frame ceiling used
// across Aboard's v2 Knowledge workers without mutating the locked SDK ZIP.
const pluginFrameMaxBytes = 32 << 20

type GatewayRequest struct {
	Version             string                 `json:"version"`
	Operation           string                 `json:"operation"`
	Generation          string                 `json:"generation"`
	PackageDigest       string                 `json:"packageDigest"`
	ConfigurationDigest string                 `json:"configurationDigest"`
	PrepareBatches      *PrepareBatchesRequest `json:"prepareBatches,omitempty"`
	PackEmbeddings      *PackEmbeddingsRequest `json:"packEmbeddings,omitempty"`
	ScoreQuery          *ScoreQueryRequest     `json:"scoreQuery,omitempty"`
}

type GatewayResult struct {
	Version             string                `json:"version"`
	Operation           string                `json:"operation"`
	Generation          string                `json:"generation"`
	PackageDigest       string                `json:"packageDigest"`
	ConfigurationDigest string                `json:"configurationDigest"`
	Status              string                `json:"status"`
	Error               string                `json:"error,omitempty"`
	PrepareBatches      *PrepareBatchesResult `json:"prepareBatches,omitempty"`
	PackEmbeddings      *PackEmbeddingsResult `json:"packEmbeddings,omitempty"`
	ScoreQuery          *ScoreQueryResult     `json:"scoreQuery,omitempty"`
}

func encodeGatewayFrame(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > pluginFrameMaxBytes {
		return nil, knowledge.ErrPluginProtocol
	}
	return append(raw, '\n'), nil
}

func decodeGatewayFrame(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return knowledge.ErrPluginProtocol
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return knowledge.ErrPluginProtocol
	}
	return nil
}

func serveGateway(ctx context.Context, r io.Reader, w io.Writer, handle func(context.Context, GatewayRequest) (GatewayResult, error)) error {
	if ctx == nil || r == nil || w == nil || handle == nil {
		return knowledge.ErrPluginProtocol
	}
	scanner := bufio.NewScanner(io.LimitReader(r, pluginFrameMaxBytes+1))
	scanner.Buffer(make([]byte, 4096), pluginFrameMaxBytes)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	var request GatewayRequest
	if err := decodeGatewayFrame(scanner.Bytes(), &request); err != nil ||
		request.Version != knowledge.PluginProtocolVersion ||
		request.Generation == "" || request.PackageDigest == "" || request.ConfigurationDigest == "" {
		return knowledge.ErrPluginProtocol
	}
	result, err := handle(ctx, request)
	if err != nil {
		return err
	}
	frame, err := encodeGatewayFrame(result)
	if err != nil {
		return err
	}
	_, err = w.Write(frame)
	return err
}
