package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestOnlyExplicitExecutionIdentityIsAccepted(t *testing.T) {
	for _, tc := range []struct {
		name         string
		body         map[string]any
		header, want string
	}{
		{"business id", map[string]any{"id": "order-33"}, "", ""},
		{"business id and execution header", map[string]any{"id": "order-33"}, "exec-77", "exec-77"},
		{"conflicting explicit identities", map[string]any{"executionId": "exec-99"}, "exec-77", ""},
		{"numeric explicit identity", map[string]any{"execution_id": json.Number("77")}, "", "77"},
		{"immediate acknowledgement", map[string]any{"message": "Workflow got started"}, "", ""},
		{"unsafe execution path", map[string]any{"executionId": ".."}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			if tc.header != "" {
				h.Set("X-N8N-Execution-Id", tc.header)
			}
			if got := extractExecutionID(tc.body, h); got != tc.want {
				t.Fatalf("execution identity mismatch, got %q want %q", got, tc.want)
			}
		})
	}
}
