package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

// pluginFrameMaxBytes aligns with Host's 32 MiB Knowledge stdio frame ceiling
// so base64-encoded 16 MiB raw attachments and large parsed/index payloads
// round-trip cleanly without mutating the locked pluginsdk/knowledge@v1.0.0 ZIP.
const pluginFrameMaxBytes = 32 << 20

func encodePluginFrame(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > pluginFrameMaxBytes {
		return nil, knowledge.ErrPluginProtocol
	}
	return append(raw, '\n'), nil
}

func decodePluginFrame(raw []byte, out any) error {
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

func servePlugin(ctx context.Context, r io.Reader, w io.Writer, handle func(context.Context, knowledge.PluginRequest) (knowledge.PluginResult, error)) error {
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
	var request knowledge.PluginRequest
	if err := decodePluginFrame(scanner.Bytes(), &request); err != nil ||
		request.Version != knowledge.PluginProtocolVersion ||
		request.Generation == "" || request.PackageDigest == "" || request.ConfigurationDigest == "" {
		return knowledge.ErrPluginProtocol
	}
	result, err := handle(ctx, request)
	if err != nil {
		return err
	}
	frame, err := encodePluginFrame(result)
	if err != nil {
		return err
	}
	_, err = w.Write(frame)
	return err
}
