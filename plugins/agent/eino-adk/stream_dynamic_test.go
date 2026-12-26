package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/agent/protocol"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

func TestHostModelStreamIncrementalDeltasLiveBeforeConfirm(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	runID := protocol.UUID("10000000-0000-4000-8000-000000000001")
	userText := "summarize q4 architecture"
	userMsg := protocol.AgentMessage{
		MessageId: protocol.UUID("10000000-0000-4000-8000-000000000002"),
		RunId:     runID,
		Cursor:    "1",
		Role:      protocol.AgentMessageRoleUser,
		Parts:     []protocol.AgentMessagePart{{Kind: protocol.AgentMessagePartKindText, Text: &userText}},
	}
	projected, err := projectMessages([]protocol.AgentMessage{userMsg})
	if err != nil {
		t.Fatal(err)
	}

	modelReq := make(chan protocol.AgentRuntimeModelRequest, 1)
	modelDelta := make(chan ModelStreamDelta, 16)
	modelRes := make(chan modelStepReply, 1)
	state := &turnState{
		ctx:                 ctx,
		runID:               runID,
		instruction:         "You are a concise analyst.",
		modelReq:            modelReq,
		modelDelta:          modelDelta,
		modelRes:            modelRes,
		allowedTools:        map[protocol.AgentToolName]bool{},
		allowedDynamicTools: map[string]dynamicToolSpec{},
		history:             []protocol.AgentMessage{userMsg},
		einoHistory:         projected,
		cursor:              1,
		confirmedCursor:     "1",
		nextStep:            1,
		seenCallIDs:         map[protocol.UUID]bool{},
		seenProviderIDs:     map[string]bool{},
	}
	gw := &hostModel{state: state}

	input := append([]*schema.Message{schema.SystemMessage(state.instruction)}, projected...)
	sr, err := gw.Stream(ctx, input)
	if err != nil {
		t.Fatalf("Stream() failed: %v", err)
	}
	defer sr.Close()

	req := <-modelReq

	// Emit delta chunks BEFORE sending confirming hostModelResult.
	// Recv() MUST deliver them incrementally without blocking on hostModelResult.
	modelDelta <- ModelStreamDelta{Seq: 1, Kind: "delta_thinking", Text: "checking evidence"}
	c1, err := sr.Recv()
	if err != nil || c1.ReasoningContent != "checking evidence" {
		t.Fatalf("expected live reasoning delta before confirm, got chunk=%+v err=%v", c1, err)
	}

	modelDelta <- ModelStreamDelta{Seq: 2, Kind: "delta_text", Text: "Hello, "}
	c2, err := sr.Recv()
	if err != nil || c2.Content != "Hello, " {
		t.Fatalf("expected live text delta #1 before confirm, got chunk=%+v err=%v", c2, err)
	}

	modelDelta <- ModelStreamDelta{Seq: 3, Kind: "delta_text", Text: "world!"}
	c3, err := sr.Recv()
	if err != nil || c3.Content != "world!" {
		t.Fatalf("expected live text delta #2 before confirm, got chunk=%+v err=%v", c3, err)
	}

	modelDelta <- ModelStreamDelta{Seq: 4, Kind: "done", FinishReason: "stop"}
	fullText := "Hello, world!"
	confirmedReply := protocol.AgentRuntimeModelResult{
		StepId:  req.StepId,
		Outcome: protocol.AgentRuntimeModelResultOutcomeConfirmed,
		Message: &protocol.AgentMessage{
			MessageId: protocol.UUID("10000000-0000-4000-8000-000000000003"),
			RunId:     runID,
			Cursor:    "2",
			Role:      protocol.AgentMessageRoleAssistant,
			Parts:     []protocol.AgentMessagePart{{Kind: protocol.AgentMessagePartKindText, Text: &fullText}},
		},
		Usage: protocol.AgentUsage{State: protocol.AgentUsageStateReported},
	}
	modelRes <- modelStepReply{standard: &confirmedReply}

	// Next Recv MUST reach EOF with zero duplicated text chunks.
	if extra, err := sr.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected clean EOF without duplicated text, got chunk=%+v err=%v", extra, err)
	}
	state.wg.Wait()
	if state.cursor != 2 || state.lastAssistantText != "Hello, world!" {
		t.Fatalf("unexpected final state: cursor=%d lastText=%q", state.cursor, state.lastAssistantText)
	}
}

func TestHostModelStreamToolCallDeltasAndDynamicMCPTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dynDesc := DynamicToolDescriptor{
		Name:        "mcp:docs:fetch_briefing",
		Description: "Fetch a research document with nested filter options",
		Risk:        "read",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"required": ["docId", "options"],
			"properties": {
				"docId": {"type": "string"},
				"options": {
					"type": "object",
					"additionalProperties": false,
					"required": ["maxSections"],
					"properties": {
						"maxSections": {"type": "integer"},
						"includeCitations": {"type": "boolean"}
					}
				}
			}
		}`),
	}
	info, normSchema, err := buildDynamicToolInfo(dynDesc)
	if err != nil {
		t.Fatalf("buildDynamicToolInfo failed: %v", err)
	}
	if info.Name != dynDesc.Name || info.ParamsOneOf == nil {
		t.Fatalf("unexpected dynamic ToolInfo: %+v", info)
	}

	runID := protocol.UUID("20000000-0000-4000-8000-000000000001")
	userText := "fetch roadmap briefing"
	userMsg := protocol.AgentMessage{
		MessageId: protocol.UUID("20000000-0000-4000-8000-000000000002"),
		RunId:     runID,
		Cursor:    "1",
		Role:      protocol.AgentMessageRoleUser,
		Parts:     []protocol.AgentMessagePart{{Kind: protocol.AgentMessagePartKindText, Text: &userText}},
	}
	projected, _ := projectMessages([]protocol.AgentMessage{userMsg})

	modelReq := make(chan protocol.AgentRuntimeModelRequest, 1)
	modelDelta := make(chan ModelStreamDelta, 16)
	modelRes := make(chan modelStepReply, 1)
	dynToolReqCh := make(chan dynamicToolReq, 1)
	dynToolResCh := make(chan DynamicToolResult, 1)
	state := &turnState{
		ctx:        ctx,
		runID:      runID,
		instruction: "Use MCP tools when helpful.",
		modelReq:   modelReq,
		modelDelta: modelDelta,
		modelRes:   modelRes,
		dynToolReq: dynToolReqCh,
		dynToolRes: dynToolResCh,
		allowedTools: map[protocol.AgentToolName]bool{},
		allowedDynamicTools: map[string]dynamicToolSpec{
			dynDesc.Name: {desc: dynDesc, schemaBytes: normSchema},
		},
		history:         []protocol.AgentMessage{userMsg},
		einoHistory:     projected,
		cursor:          1,
		confirmedCursor: "1",
		nextStep:        1,
		seenCallIDs:     map[protocol.UUID]bool{},
		seenProviderIDs: map[string]bool{},
	}
	gw := &hostModel{state: state, tools: []*schema.ToolInfo{info}}
	dynTool := &hostDynamicTool{state: state, name: dynDesc.Name, schemaBytes: normSchema, info: info}

	callID := protocol.UUID("20000000-0000-4000-8000-000000000010")
	argsJSON := `{"docId":"DOC-ROADMAP-2026Q4","options":{"includeCitations":true,"maxSections":3}}`

	sr, err := gw.Stream(ctx, append([]*schema.Message{schema.SystemMessage(state.instruction)}, projected...))
	if err != nil {
		t.Fatalf("Stream() failed: %v", err)
	}
	req := <-modelReq

	// Stream tool-call deltas in two fragments before confirmation.
	modelDelta <- ModelStreamDelta{
		Seq: 1, Kind: "tool_call_delta", ToolCallIndex: 0,
		ToolCallID: string(callID), ToolName: dynDesc.Name, ArgumentsDelta: `{"docId":"DOC-ROADMAP-2026Q4",`,
	}
	modelDelta <- ModelStreamDelta{
		Seq: 2, Kind: "tool_call_delta", ToolCallIndex: 0,
		ArgumentsDelta: `"options":{"includeCitations":true,"maxSections":3}}`,
	}
	modelDelta <- ModelStreamDelta{Seq: 3, Kind: "done", FinishReason: "tool_calls"}
	modelRes <- modelStepReply{
		dynamic: &AgentRuntimeExtFrame{
			Version:   1,
			Extension: agentRuntimeExtVersion,
			FrameID:   frameID(),
			Kind:      extKindHostDynamicModelRes,
			StepID:    req.StepId,
			DynamicModelResult: &DynamicModelResultPayload{
				StepID:        req.StepId,
				Outcome:       "confirmed",
				MessageCursor: "2",
				DynamicToolCalls: []DynamicToolCall{{
					ToolCallID:     callID,
					ProviderCallID: "prov-mcp-1",
					Name:           dynDesc.Name,
					Arguments:      json.RawMessage(argsJSON),
				}},
			},
		},
	}

	assembled, err := schema.ConcatMessageStream(sr)
	if err != nil {
		t.Fatalf("ConcatMessageStream failed: %v", err)
	}
	state.wg.Wait()
	if len(assembled.ToolCalls) != 1 || assembled.ToolCalls[0].Function.Name != dynDesc.Name {
		t.Fatalf("assembled dynamic tool call mismatch: %+v", assembled.ToolCalls)
	}

	// Execute dynamic tool via real Eino ToolsNode (populates compose.GetToolCallID(ctx)).
	go func() {
		dreq := <-dynToolReqCh
		if dreq.Call.Name != dynDesc.Name || dreq.Call.ToolCallID != callID {
			t.Errorf("unexpected dynamic tool request: %+v", dreq)
		}
		dynToolResCh <- DynamicToolResult{
			ToolCallID: callID,
			Name:       dynDesc.Name,
			Outcome:    "known",
			Text:       "Q4 roadmap summary loaded",
		}
	}()
	node, err := compose.NewToolNode(ctx, &compose.ToolsNodeConfig{
		Tools:               []tool.BaseTool{dynTool},
		ExecuteSequentially: true,
	})
	if err != nil {
		t.Fatalf("NewToolNode failed: %v", err)
	}
	toolMsgs, err := node.Invoke(ctx, assembled)
	if err != nil {
		t.Fatalf("ToolsNode.Invoke dynamic tool failed: %v", err)
	}
	if len(toolMsgs) != 1 || !strings.Contains(toolMsgs[0].Content, "Q4 roadmap summary loaded") || state.cursor != 3 {
		t.Fatalf("unexpected dynamic tool msgs=%+v cursor=%d", toolMsgs, state.cursor)
	}
}

func TestDynamicToolValidationRejectsBadArgsAndUnauthorizedTool(t *testing.T) {
	schemaRaw := []byte(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string"},"limit":{"type":"integer"}}}`)

	validObj, err := parseDynamicArgumentsObject([]byte(`{"query":"rag","limit":5}`))
	if err != nil || validateDynamicArgumentsAgainstSchema(schemaRaw, validObj) != nil {
		t.Fatalf("valid dynamic args rejected: %v", err)
	}

	missingReq, _ := parseDynamicArgumentsObject([]byte(`{"limit":5}`))
	if validateDynamicArgumentsAgainstSchema(schemaRaw, missingReq) == nil {
		t.Fatal("missing required field should be rejected")
	}

	extraProp, _ := parseDynamicArgumentsObject([]byte(`{"query":"rag","evil":true}`))
	if validateDynamicArgumentsAgainstSchema(schemaRaw, extraProp) == nil {
		t.Fatal("additional property should be rejected when additionalProperties=false")
	}

	if validateDynamicToolName("search_knowledge") {
		t.Fatal("dynamic tool name must not collide with builtin tool")
	}
	if !validateDynamicToolName("mcp:github:search_issues") {
		t.Fatal("valid mcp tool name rejected")
	}
}

func TestProcessStreamingDeltasEndToEnd(t *testing.T) {
	f := newHost(t).published()
	runID := f.p.id()
	user := userMessage(f.p.id(), runID, "1", "stream a briefing")
	f.p.sendRun(f.start(runID, "1", []protocol.AgentMessage{user}, 5000))

	mReq := f.p.next("runtimeModelRequest").run
	stepID := mReq.ModelRequest.StepId

	for _, d := range []ModelStreamDelta{
		{Seq: 1, Kind: "delta_thinking", Text: "planning briefing"},
		{Seq: 2, Kind: "delta_text", Text: "Briefing: "},
		{Seq: 3, Kind: "delta_text", Text: "all systems green."},
		{Seq: 4, Kind: "done", FinishReason: "stop"},
	} {
		dc := d
		f.p.sendExt(AgentRuntimeExtFrame{
			Version:   1,
			Extension: agentRuntimeExtVersion,
			FrameID:   f.p.id(),
			Scope:     mReq.Scope,
			Kind:      extKindHostModelDelta,
			StepID:    stepID,
			Delta:     &dc,
		})
	}
	f.modelResult(mReq.Scope, 2, confirmed(stepID, runID, f.p.id(), "2", "Briefing: all systems green."))

	end := f.p.next("runtimeEnd").run
	if end.End.LogicalState != protocol.AgentRuntimeEndLogicalStateSucceeded || end.End.LastMessageCursor != "2" {
		t.Fatalf("streaming turn failed: %+v", end.End)
	}
	expectQuiescedSeq(t, f, mReq.Scope, 3, 3, end)
	f.p.finish(0)
}

func TestProcessDynamicMCPToolsMultiStepAndGuardrails(t *testing.T) {
	t.Run("happy-path-streamed-mcp-tool", func(t *testing.T) {
		f := newHost(t).published()
		runID := f.p.id()
		runScope := f.scope
		runScope.RunId = runID

		// Host advertises dynamic MCP tools immediately before hostRunStart.
		f.p.sendExt(AgentRuntimeExtFrame{
			Version:   1,
			Extension: agentRuntimeExtVersion,
			FrameID:   f.p.id(),
			Scope:     runScope,
			Kind:      extKindHostDynamicTools,
			Tools: []DynamicToolDescriptor{
				{
					Name:        "mcp:kb:fetch_section",
					Description: "Read a knowledge section via MCP connector",
					Risk:        "read",
					InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["docId"],"properties":{"docId":{"type":"string"}}}`),
				},
			},
		})

		user := userMessage(f.p.id(), runID, "1", "fetch DOC-ROADMAP-2026Q4 via MCP")
		f.p.sendRun(f.start(runID, "1", []protocol.AgentMessage{user}, 5000))

		mReq1 := f.p.next("runtimeModelRequest").run
		callID := f.p.id()
		// Stream tool_call_delta + confirm with hostDynamicModelResult.
		f.p.sendExt(AgentRuntimeExtFrame{
			Version:   1,
			Extension: agentRuntimeExtVersion,
			FrameID:   f.p.id(),
			Scope:     mReq1.Scope,
			Kind:      extKindHostModelDelta,
			StepID:    mReq1.ModelRequest.StepId,
			Delta: &ModelStreamDelta{
				Seq: 1, Kind: "tool_call_delta", ToolCallIndex: 0,
				ToolCallID: string(callID), ToolName: "mcp:kb:fetch_section",
				ArgumentsDelta: `{"docId":"DOC-ROADMAP-2026Q4"}`,
			},
		})
		// Use Host's exact nested `dynamicModelResult` wire shape (`internal/agent/stream_ext.go`).
		f.p.sendExt(AgentRuntimeExtFrame{
			Version:   1,
			Extension: agentRuntimeExtVersion,
			FrameID:   f.p.id(),
			Scope:     mReq1.Scope,
			Kind:      extKindHostDynamicModelRes,
			StepID:    mReq1.ModelRequest.StepId,
			DynamicModelResult: &DynamicModelResultPayload{
				StepID:        mReq1.ModelRequest.StepId,
				Outcome:       "confirmed",
				MessageCursor: "2",
				DynamicToolCalls: []DynamicToolCall{{
					ToolCallID:     callID,
					ProviderCallID: "prov-mcp-call-1",
					Name:           "mcp:kb:fetch_section",
					Arguments:      json.RawMessage(`{"docId":"DOC-ROADMAP-2026Q4"}`),
				}},
				Usage: &DynamicModelUsage{PromptTokens: 42, CompletionTokens: 18, TotalTokens: 60, Reported: true},
			},
		})

		dynReq := f.p.next(extKindRuntimeDynamicToolReq).ext
		if dynReq.Call == nil || dynReq.Call.Name != "mcp:kb:fetch_section" || dynReq.Call.ToolCallID != callID {
			t.Fatalf("unexpected runtimeDynamicToolRequest: %+v", dynReq)
		}

		f.p.sendExt(AgentRuntimeExtFrame{
			Version:   1,
			Extension: agentRuntimeExtVersion,
			FrameID:   f.p.id(),
			Scope:     mReq1.Scope,
			Kind:      extKindHostDynamicToolRes,
			Result: &DynamicToolResult{
				ToolCallID: callID,
				Name:       "mcp:kb:fetch_section",
				Outcome:    "known",
				Text:       "Section 1: Parallel Workflow/2 & Isolated UI Apps",
			},
		})

		// Step 2: model request carries cursor="3" and strict OpenAPI prefix history.
		mReq2 := f.p.next("runtimeModelRequest").run
		if mReq2.ModelRequest.StepIndex != 2 || mReq2.ModelRequest.ExpectedMessageCursor != "3" {
			t.Fatalf("unexpected step 2 request: %+v", mReq2.ModelRequest)
		}
		f.p.sendExt(AgentRuntimeExtFrame{
			Version:   1,
			Extension: agentRuntimeExtVersion,
			FrameID:   f.p.id(),
			Scope:     mReq2.Scope,
			Kind:      extKindHostModelDelta,
			StepID:    mReq2.ModelRequest.StepId,
			Delta:     &ModelStreamDelta{Seq: 1, Kind: "delta_text", Text: "MCP evidence confirmed."},
		})
		f.modelResult(mReq2.Scope, 2, confirmed(mReq2.ModelRequest.StepId, runID, f.p.id(), "4", "MCP evidence confirmed."))

		end := f.p.next("runtimeEnd").run
		if end.End.LogicalState != protocol.AgentRuntimeEndLogicalStateSucceeded || end.End.LastMessageCursor != "4" {
			t.Fatalf("unexpected MCP turn end: %+v", end.End)
		}
		expectQuiescedSeq(t, f, mReq1.Scope, 3, 4, end)
		f.p.finish(0)
	})

	t.Run("unauthorized-dynamic-tool-fails-closed-before-dispatch", func(t *testing.T) {
		f := newHost(t).published()
		runID := f.p.id()
		user := userMessage(f.p.id(), runID, "1", "try unauthorized mcp tool")
		f.p.sendRun(f.start(runID, "1", []protocol.AgentMessage{user}, 5000))

		mReq := f.p.next("runtimeModelRequest").run
		f.p.sendExt(AgentRuntimeExtFrame{
			Version:   1,
			Extension: agentRuntimeExtVersion,
			FrameID:   f.p.id(),
			Scope:     mReq.Scope,
			Kind:      extKindHostDynamicModelRes,
			StepID:    mReq.ModelRequest.StepId,
			DynamicModelResult: &DynamicModelResultPayload{
				StepID:        mReq.ModelRequest.StepId,
				Outcome:       "confirmed",
				MessageCursor: "2",
				DynamicToolCalls: []DynamicToolCall{{
					ToolCallID:     f.p.id(),
					ProviderCallID: "prov-unauth-mcp",
					Name:           "mcp:unauthorized:exec",
					Arguments:      json.RawMessage(`{"cmd":"id"}`),
				}},
			},
		})
		// Must emit runtimeEnd(failed) directly without sending runtimeDynamicToolRequest!
		end := f.p.next("runtimeEnd").run
		if end.End.LogicalState != protocol.AgentRuntimeEndLogicalStateFailed || end.End.LastMessageCursor != "2" {
			t.Fatalf("unauthorized dynamic tool did not fail closed: %+v", end.End)
		}
		expectQuiescedSeq(t, f, mReq.Scope, 2, 3, end)
		f.p.finish(0)
	})

	t.Run("cancel-mid-stream-terminates-cleanly", func(t *testing.T) {
		f := newHost(t).published()
		runID := f.p.id()
		user := userMessage(f.p.id(), runID, "1", "long stream")
		f.p.sendRun(f.start(runID, "1", []protocol.AgentMessage{user}, 5000))

		mReq := f.p.next("runtimeModelRequest").run
		f.p.sendExt(AgentRuntimeExtFrame{
			Version:   1,
			Extension: agentRuntimeExtVersion,
			FrameID:   f.p.id(),
			Scope:     mReq.Scope,
			Kind:      extKindHostModelDelta,
			StepID:    mReq.ModelRequest.StepId,
			Delta:     &ModelStreamDelta{Seq: 1, Kind: "delta_text", Text: "partial "},
		})
		f.cancel(mReq.Scope, 2, protocol.AgentRuntimeCancelReasonUser)
		end := f.p.next("runtimeEnd").run
		if end.End.LogicalState != protocol.AgentRuntimeEndLogicalStateCancelled || end.End.LastMessageCursor != "1" {
			t.Fatalf("cancel mid-stream mismatch: %+v", end.End)
		}
		expectQuiescedSeq(t, f, mReq.Scope, 3, 3, end)
		f.p.finish(0)
	})
}
