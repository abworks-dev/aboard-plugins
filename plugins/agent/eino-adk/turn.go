package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/abworks-dev/aboard-host/pluginsdk/agent/protocol"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"
)

var (
	errModel            = errors.New("Host model call unavailable")
	errTool             = errors.New("Host tool call unavailable")
	errToolUnauthorized = errors.New("model requested unauthorized or unknown tool")
	errBudgetExceeded   = errors.New("agent step or tool budget exceeded")
)

type pendingToolEntry struct {
	builtin *protocol.AgentToolCall
	dynamic *DynamicToolCall
}

type dynamicToolSpec struct {
	desc        DynamicToolDescriptor
	schemaBytes []byte
}

type turnState struct {
	ctx                 context.Context
	runID               protocol.UUID
	instruction         string
	modelReq            chan<- protocol.AgentRuntimeModelRequest
	modelDelta          <-chan ModelStreamDelta
	modelRes            <-chan modelStepReply
	toolReq             chan<- protocol.AgentRuntimeToolRequest
	toolRes             <-chan protocol.AgentToolResult
	dynToolReq          chan<- dynamicToolReq
	dynToolRes          <-chan DynamicToolResult
	allowedTools        map[protocol.AgentToolName]bool
	allowedDynamicTools map[string]dynamicToolSpec
	history             []protocol.AgentMessage
	einoHistory         []*schema.Message
	cursor              uint64
	confirmedCursor     protocol.Revision
	nextStep            int64
	pendingStepID       protocol.UUID
	pendingCalls        []pendingToolEntry
	nextTool            int
	totalTools          int
	seenCallIDs         map[protocol.UUID]bool
	seenProviderIDs     map[string]bool
	hasConfirmedModel   bool
	lastAssistantText   string
	failed              bool
	uncertain           bool
	wg                  sync.WaitGroup
}

type hostModel struct {
	state *turnState
	tools []*schema.ToolInfo
}

var _ model.ToolCallingChatModel = (*hostModel)(nil)

func sameTools(got, want []*schema.ToolInfo) bool {
	return (len(got) == 0 && len(want) == 0) || reflect.DeepEqual(got, want)
}

func (m *hostModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	if !sameTools(tools, m.tools) {
		return nil, errModel
	}
	derived := *m
	derived.tools = append([]*schema.ToolInfo(nil), tools...)
	return &derived, nil
}

func (m *hostModel) dispatchModelStep(messages []*schema.Message, opts ...model.Option) (protocol.UUID, error) {
	s := m.state
	if s == nil || s.failed || s.ctx.Err() != nil {
		return "", errModel
	}
	options := model.GetCommonOptions(&model.Options{Tools: m.tools}, opts...)
	if !sameTools(options.Tools, m.tools) {
		s.failed = true
		return "", errModel
	}
	options.Tools = nil
	if !reflect.DeepEqual(*options, model.Options{}) {
		s.failed = true
		return "", errModel
	}
	if s.nextTool != len(s.pendingCalls) {
		s.failed = true
		return "", errModel
	}
	if s.nextStep > protocol.AgentModelStepLimit {
		s.failed = true
		return "", errBudgetExceeded
	}
	want := append([]*schema.Message{schema.SystemMessage(s.instruction)}, s.einoHistory...)
	if !sameMessages(messages, want) {
		s.failed = true
		return "", errModel
	}
	rawMessages, err := json.Marshal(s.history)
	if err != nil || len(rawMessages) > protocol.AgentContextMaxBytes {
		s.failed = true
		return "", errBudgetExceeded
	}

	stepID := frameID()
	request := protocol.AgentRuntimeModelRequest{
		StepId:                stepID,
		StepIndex:             s.nextStep,
		ExpectedMessageCursor: protocol.Revision(strconv.FormatUint(s.cursor, 10)),
		Messages:              append([]protocol.AgentMessage(nil), s.history...),
	}
	select {
	case s.modelReq <- request:
		return stepID, nil
	case <-s.ctx.Done():
		s.failed = true
		return "", s.ctx.Err()
	}
}

func (m *hostModel) applyStandardModelResult(stepID protocol.UUID, reply *protocol.AgentRuntimeModelResult) (*schema.Message, error) {
	s := m.state
	if reply == nil || reply.Outcome != protocol.AgentRuntimeModelResultOutcomeConfirmed {
		if reply != nil {
			s.uncertain = reply.Outcome == protocol.AgentRuntimeModelResultOutcomeUnknown
		}
		s.failed = true
		return nil, errModel
	}
	msg := reply.Message
	if msg == nil || msg.Role != protocol.AgentMessageRoleAssistant || msg.RunId != s.runID {
		s.failed = true
		return nil, errModel
	}
	if _, err := msg.MarshalJSON(); err != nil {
		s.failed = true
		return nil, errModel
	}
	cursor, err := protocol.RevisionUint64(protocol.Revision(msg.Cursor))
	if err != nil || cursor != s.cursor+1 {
		s.failed = true
		return nil, errModel
	}
	// The Host has confirmed this history message. Preserve its cursor even
	// if the assistant payload attempts an unauthorized or over-budget tool.
	s.cursor = cursor
	s.confirmedCursor = protocol.Revision(msg.Cursor)

	var calls []pendingToolEntry
	var text strings.Builder
	for _, part := range msg.Parts {
		switch part.Kind {
		case protocol.AgentMessagePartKindText:
			if part.Text == nil {
				s.failed = true
				return nil, errModel
			}
			text.WriteString(*part.Text)
		case protocol.AgentMessagePartKindToolCall:
			if part.ToolCall == nil {
				s.failed = true
				return nil, errModel
			}
			call := *part.ToolCall
			if !s.allowedTools[call.Name] {
				s.failed = true
				return nil, errToolUnauthorized
			}
			if s.seenCallIDs[call.ToolCallId] || s.seenProviderIDs[call.ProviderCallId] {
				s.failed = true
				return nil, errModel
			}
			if _, err := toolCallArguments(call); err != nil {
				s.failed = true
				return nil, errModel
			}
			s.seenCallIDs[call.ToolCallId] = true
			s.seenProviderIDs[call.ProviderCallId] = true
			callCopy := call
			calls = append(calls, pendingToolEntry{builtin: &callCopy})
		default:
			s.failed = true
			return nil, errModel
		}
	}
	if s.totalTools+len(calls) > protocol.AgentToolCallLimit {
		s.failed = true
		return nil, errBudgetExceeded
	}
	out, err := projectMessages([]protocol.AgentMessage{*msg})
	if err != nil {
		s.failed = true
		return nil, errModel
	}
	s.history = append(s.history, *msg)
	s.pendingStepID = stepID
	s.pendingCalls = calls
	s.nextTool = 0
	s.nextStep++
	s.hasConfirmedModel = true
	s.lastAssistantText = text.String()
	return out[0], nil
}

func (m *hostModel) applyDynamicModelResult(stepID protocol.UUID, frame *AgentRuntimeExtFrame) (*schema.Message, error) {
	s := m.state
	res, ok := frame.resolveDynamicModelResult()
	if !ok || (res.StepID != "" && res.StepID != stepID) {
		s.failed = true
		return nil, errModel
	}
	if res.Outcome != "confirmed" {
		s.uncertain = res.Outcome == "unknown"
		s.failed = true
		return nil, errModel
	}
	cursor, err := protocol.RevisionUint64(res.MessageCursor)
	if err != nil || cursor != s.cursor+1 {
		s.failed = true
		return nil, errModel
	}
	s.cursor = cursor
	s.confirmedCursor = res.MessageCursor

	var calls []pendingToolEntry
	toolCalls := make([]schema.ToolCall, 0, len(res.DynamicToolCalls))
	for _, rawCall := range res.DynamicToolCalls {
		spec, ok := s.allowedDynamicTools[rawCall.Name]
		if !ok {
			s.failed = true
			return nil, errToolUnauthorized
		}
		if rawCall.ToolCallID == "" || rawCall.ProviderCallID == "" ||
			s.seenCallIDs[rawCall.ToolCallID] || s.seenProviderIDs[rawCall.ProviderCallID] {
			s.failed = true
			return nil, errModel
		}
		argsObj, err := parseDynamicArgumentsObject(rawCall.Arguments)
		if err != nil || validateDynamicArgumentsAgainstSchema(spec.schemaBytes, argsObj) != nil {
			s.failed = true
			return nil, errModel
		}
		canonicalArgs, err := json.Marshal(argsObj)
		if err != nil {
			s.failed = true
			return nil, errModel
		}
		s.seenCallIDs[rawCall.ToolCallID] = true
		s.seenProviderIDs[rawCall.ProviderCallID] = true
		callCopy := DynamicToolCall{
			ToolCallID:     rawCall.ToolCallID,
			ProviderCallID: rawCall.ProviderCallID,
			Name:           rawCall.Name,
			Arguments:      canonicalArgs,
		}
		calls = append(calls, pendingToolEntry{dynamic: &callCopy})
		toolCalls = append(toolCalls, schema.ToolCall{
			ID:       string(callCopy.ToolCallID),
			Type:     "function",
			Function: schema.FunctionCall{Name: callCopy.Name, Arguments: string(canonicalArgs)},
		})
	}
	if s.totalTools+len(calls) > protocol.AgentToolCallLimit {
		s.failed = true
		return nil, errBudgetExceeded
	}
	out := &schema.Message{
		Role:      schema.Assistant,
		Content:   res.Text,
		ToolCalls: toolCalls,
	}
	s.pendingStepID = stepID
	s.pendingCalls = calls
	s.nextTool = 0
	s.nextStep++
	s.hasConfirmedModel = true
	s.lastAssistantText = res.Text
	return out, nil
}

func (m *hostModel) applyModelReply(stepID protocol.UUID, reply modelStepReply) (*schema.Message, error) {
	if reply.dynamic != nil {
		return m.applyDynamicModelResult(stepID, reply.dynamic)
	}
	return m.applyStandardModelResult(stepID, reply.standard)
}

func (m *hostModel) Generate(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	sr, err := m.Stream(ctx, messages, opts...)
	if err != nil {
		return nil, err
	}
	defer sr.Close()
	return schema.ConcatMessageStream(sr)
}

type streamedToolCallAcc struct {
	id   string
	name string
	args strings.Builder
}

// Stream dispatches a model step to Host and streams incremental hostModelDelta
// chunks (text, reasoning, and tool-call deltas) live via schema.StreamReader
// until Host sends the authoritative confirming hostModelResult or
// hostDynamicModelResult frame.
func (m *hostModel) Stream(_ context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	stepID, err := m.dispatchModelStep(messages, opts...)
	if err != nil {
		return nil, err
	}
	s := m.state
	sr, sw := schema.Pipe[*schema.Message](16)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer sw.Close()

		var (
			streamedText     strings.Builder
			streamedThinking strings.Builder
			streamedCalls    = make(map[int]*streamedToolCallAcc)
			sentAnyChunk     bool
			lastSeq          int64
		)

		emitDelta := func(d ModelStreamDelta) bool {
			if d.Seq > 0 && d.Seq <= lastSeq {
				return false
			}
			if d.Seq > 0 {
				lastSeq = d.Seq
			}
			switch d.Kind {
			case "delta_text":
				if d.Text != "" {
					streamedText.WriteString(d.Text)
					sentAnyChunk = true
					return sw.Send(&schema.Message{
						Role:    schema.Assistant,
						Content: d.Text,
					}, nil)
				}
			case "delta_thinking":
				if d.Text != "" {
					streamedThinking.WriteString(d.Text)
					sentAnyChunk = true
					return sw.Send(&schema.Message{
						Role:             schema.Assistant,
						ReasoningContent: d.Text,
					}, nil)
				}
			case "tool_call_delta":
				idx := d.ToolCallIndex
				if idx < 0 {
					return false
				}
				acc, exists := streamedCalls[idx]
				callType := ""
				if !exists {
					acc = &streamedToolCallAcc{}
					streamedCalls[idx] = acc
					callType = "function"
				}
				if d.ToolCallID != "" {
					acc.id = d.ToolCallID
				}
				if d.ToolName != "" {
					acc.name = d.ToolName
				}
				if d.ArgumentsDelta != "" {
					acc.args.WriteString(d.ArgumentsDelta)
				}
				idxCopy := idx
				sentAnyChunk = true
				return sw.Send(&schema.Message{
					Role: schema.Assistant,
					ToolCalls: []schema.ToolCall{{
						Index: &idxCopy,
						ID:    d.ToolCallID,
						Type:  callType,
						Function: schema.FunctionCall{
							Name:      d.ToolName,
							Arguments: d.ArgumentsDelta,
						},
					}},
				}, nil)
			case "done":
				// Delta stream completed; wait for authoritative Host confirmation frame.
			}
			return false
		}

		for {
			select {
			case d := <-s.modelDelta:
				if emitDelta(d) {
					return
				}
			case reply := <-s.modelRes:
				// Drain any buffered deltas queued before the confirming result arrived.
			drainLoop:
				for {
					select {
					case d := <-s.modelDelta:
						if emitDelta(d) {
							return
						}
					default:
						break drainLoop
					}
				}

				finalMsg, applyErr := m.applyModelReply(stepID, reply)
				if applyErr != nil {
					sw.Send(nil, applyErr)
					return
				}

				// Reconcile streamed deltas against the authoritative Host confirmation
				// so Eino's ConcatMessageStream never duplicates already-streamed text
				// or tool calls, while remaining 100% compatible with non-streaming Hosts.
				var tailContent string
				streamedStr := streamedText.String()
				switch {
				case streamedStr == "":
					tailContent = finalMsg.Content
				case streamedStr == finalMsg.Content:
					tailContent = ""
				case strings.HasPrefix(finalMsg.Content, streamedStr):
					tailContent = finalMsg.Content[len(streamedStr):]
				default:
					// Streamed text diverged from Host-confirmed text; fail closed.
					s.failed = true
					sw.Send(nil, errModel)
					return
				}

				var tailToolCalls []schema.ToolCall
				if len(finalMsg.ToolCalls) > 0 {
					if len(streamedCalls) == 0 {
						tailToolCalls = finalMsg.ToolCalls
					} else if !streamedCallsMatch(streamedCalls, finalMsg.ToolCalls) {
						// Streamed tool_call_deltas did not match confirmed tool calls.
						s.failed = true
						sw.Send(nil, errModel)
						return
					}
				}

				if tailContent != "" || len(tailToolCalls) > 0 || !sentAnyChunk {
					if sw.Send(&schema.Message{
						Role:      schema.Assistant,
						Content:   tailContent,
						ToolCalls: tailToolCalls,
					}, nil) {
						return
					}
				}

				historyCopy := *finalMsg
				if streamedThinking.Len() > 0 {
					historyCopy.ReasoningContent = streamedThinking.String()
				}
				s.einoHistory = append(s.einoHistory, &historyCopy)
				return

			case <-s.ctx.Done():
				s.failed = true
				sw.Send(nil, s.ctx.Err())
				return
			}
		}
	}()
	return sr, nil
}

func streamedCallsMatch(streamed map[int]*streamedToolCallAcc, want []schema.ToolCall) bool {
	if len(streamed) != len(want) {
		return false
	}
	for i, w := range want {
		acc, ok := streamed[i]
		if !ok || acc.id != w.ID || acc.name != w.Function.Name {
			return false
		}
		gotVal, gerr := protocol.ParseJSON([]byte(acc.args.String()))
		wantVal, werr := protocol.ParseJSON([]byte(w.Function.Arguments))
		if gerr != nil || werr != nil || !reflect.DeepEqual(gotVal, wantVal) {
			return false
		}
	}
	return true
}

type hostTool struct {
	state *turnState
	name  protocol.AgentToolName
	info  *schema.ToolInfo
}

var _ tool.InvokableTool = (*hostTool)(nil)

func (t *hostTool) Info(context.Context) (*schema.ToolInfo, error) { return t.info, nil }

func (t *hostTool) InvokableRun(ctx context.Context, arguments string, _ ...tool.Option) (string, error) {
	s := t.state
	// First-error latch: a sequential Eino ToolsNode continues invoking later
	// tools in the same batch after a tool error, so reject immediately once
	// failed or canceled.
	if s == nil || ctx == nil || s.failed || s.ctx.Err() != nil {
		return "", errTool
	}
	if !s.allowedTools[t.name] || s.nextTool >= len(s.pendingCalls) || s.totalTools >= protocol.AgentToolCallLimit {
		s.failed = true
		return "", errTool
	}
	entry := s.pendingCalls[s.nextTool]
	if entry.builtin == nil {
		s.failed = true
		return "", errTool
	}
	call := *entry.builtin
	if call.Name != t.name || compose.GetToolCallID(ctx) != string(call.ToolCallId) {
		s.failed = true
		return "", errTool
	}
	wantRaw, err := toolCallArguments(call)
	if err != nil {
		s.failed = true
		return "", errTool
	}
	argSchema := toolArgumentSchema(t.name)
	if argSchema == "" || protocol.ValidateJSON(argSchema, []byte(arguments)) != nil {
		s.failed = true
		return "", errTool
	}
	wantVal, werr := protocol.ParseJSON(wantRaw)
	gotVal, gerr := protocol.ParseJSON([]byte(arguments))
	if werr != nil || gerr != nil || !reflect.DeepEqual(gotVal, wantVal) {
		s.failed = true
		return "", errTool
	}
	// Burn this tool slot before transport IO; never replay on error.
	s.nextTool++
	s.totalTools++

	req := protocol.AgentRuntimeToolRequest{StepId: s.pendingStepID, Call: call}
	select {
	case s.toolReq <- req:
	case <-s.ctx.Done():
		s.failed = true
		return "", s.ctx.Err()
	}
	select {
	case reply := <-s.toolRes:
		if reply.ToolCallId != call.ToolCallId || reply.Name != call.Name {
			s.failed = true
			return "", errTool
		}
		delivered, err := reply.MarshalJSON()
		if err != nil {
			s.failed = true
			return "", errTool
		}
		if reply.Outcome != protocol.AgentToolResultOutcomeKnown {
			s.uncertain = reply.Outcome == protocol.AgentToolResultOutcomeUnknown
			s.failed = true
			return "", errTool
		}
		s.cursor++
		cursorRev := protocol.PositiveRevision(strconv.FormatUint(s.cursor, 10))
		s.confirmedCursor = protocol.Revision(cursorRev)
		toolCopy := reply
		toolMsg := protocol.AgentMessage{
			MessageId: frameID(),
			Cursor:    cursorRev,
			RunId:     s.runID,
			Role:      protocol.AgentMessageRoleTool,
			Parts: []protocol.AgentMessagePart{{
				Kind:       protocol.AgentMessagePartKindToolResult,
				ToolResult: &toolCopy,
			}},
		}
		s.history = append(s.history, toolMsg)
		s.einoHistory = append(s.einoHistory, &schema.Message{
			Role:       schema.Tool,
			Content:    string(delivered),
			ToolCallID: string(reply.ToolCallId),
			ToolName:   string(reply.Name),
		})
		return string(delivered), nil
	case <-s.ctx.Done():
		s.failed = true
		return "", s.ctx.Err()
	}
}

type hostDynamicTool struct {
	state       *turnState
	name        string
	schemaBytes []byte
	info        *schema.ToolInfo
}

var _ tool.InvokableTool = (*hostDynamicTool)(nil)

func (t *hostDynamicTool) Info(context.Context) (*schema.ToolInfo, error) { return t.info, nil }

func (t *hostDynamicTool) InvokableRun(ctx context.Context, arguments string, _ ...tool.Option) (string, error) {
	s := t.state
	if s == nil || ctx == nil || s.failed || s.ctx.Err() != nil {
		return "", errTool
	}
	if _, ok := s.allowedDynamicTools[t.name]; !ok || s.nextTool >= len(s.pendingCalls) || s.totalTools >= protocol.AgentToolCallLimit {
		s.failed = true
		return "", errTool
	}
	entry := s.pendingCalls[s.nextTool]
	if entry.dynamic == nil {
		s.failed = true
		return "", errTool
	}
	call := *entry.dynamic
	if call.Name != t.name || compose.GetToolCallID(ctx) != string(call.ToolCallID) {
		s.failed = true
		return "", errTool
	}
	gotObj, err := parseDynamicArgumentsObject([]byte(arguments))
	if err != nil || validateDynamicArgumentsAgainstSchema(t.schemaBytes, gotObj) != nil {
		s.failed = true
		return "", errTool
	}
	wantObj, err := parseDynamicArgumentsObject(call.Arguments)
	if err != nil || !reflect.DeepEqual(gotObj, wantObj) {
		s.failed = true
		return "", errTool
	}

	s.nextTool++
	s.totalTools++

	req := dynamicToolReq{StepID: s.pendingStepID, Call: call}
	select {
	case s.dynToolReq <- req:
	case <-s.ctx.Done():
		s.failed = true
		return "", s.ctx.Err()
	}
	select {
	case reply := <-s.dynToolRes:
		if reply.ToolCallID != call.ToolCallID || reply.Name != call.Name {
			s.failed = true
			return "", errTool
		}
		delivered, err := json.Marshal(reply)
		if err != nil {
			s.failed = true
			return "", errTool
		}
		if reply.Outcome != "known" {
			s.uncertain = reply.Outcome == "unknown"
			s.failed = true
			return "", errTool
		}
		s.cursor++
		s.confirmedCursor = protocol.Revision(strconv.FormatUint(s.cursor, 10))
		s.einoHistory = append(s.einoHistory, &schema.Message{
			Role:       schema.Tool,
			Content:    string(delivered),
			ToolCallID: string(reply.ToolCallID),
			ToolName:   reply.Name,
		})
		return string(delivered), nil
	case <-s.ctx.Done():
		s.failed = true
		return "", s.ctx.Err()
	}
}

func toolArgumentSchema(name protocol.AgentToolName) string {
	switch name {
	case protocol.AgentToolNameReadResourceVersion:
		return "AgentReadResourceArguments"
	case protocol.AgentToolNameQueryBusinessState:
		return "AgentQueryStateArguments"
	case protocol.AgentToolNameSearchKnowledge:
		return "AgentSearchArguments"
	case protocol.AgentToolNameProposeResourceChange:
		return "AgentProposeChangeArguments"
	default:
		return ""
	}
}

func toolParameters(name protocol.AgentToolName) (any, error) {
	uuid := map[string]any{"type": "string", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"}
	revision := map[string]any{"type": "string", "pattern": "^[1-9][0-9]{0,18}$"}
	props := map[string]any{}
	var required []string
	out := map[string]any{"type": "object", "additionalProperties": false, "properties": props}
	switch name {
	case protocol.AgentToolNameReadResourceVersion:
		props["resourceId"], props["version"] = uuid, revision
		required = []string{"resourceId", "version"}
	case protocol.AgentToolNameSearchKnowledge:
		props["query"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 160}
		required = []string{"query"}
	case protocol.AgentToolNameQueryBusinessState:
		props["target"] = map[string]any{"type": "string", "enum": []string{"agent", "session", "run"}}
		props["targetId"], props["version"] = uuid, revision
		required = []string{"target", "targetId"}
	case protocol.AgentToolNameProposeResourceChange:
		props["resourceId"], props["baseRevision"] = uuid, revision
		props["baseDigest"] = map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$"}
		props["title"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 256}
		props["body"] = map[string]any{"type": "string"}
		required = []string{"resourceId", "baseRevision", "baseDigest", "title", "body"}
	default:
		return nil, errTool
	}
	out["required"] = required
	return out, nil
}

func toolCallArguments(call protocol.AgentToolCall) ([]byte, error) {
	if _, err := call.MarshalJSON(); err != nil {
		return nil, errTool
	}
	switch call.Name {
	case protocol.AgentToolNameReadResourceVersion:
		if call.ReadResource != nil {
			return call.ReadResource.MarshalJSON()
		}
	case protocol.AgentToolNameSearchKnowledge:
		if call.Search != nil {
			return call.Search.MarshalJSON()
		}
	case protocol.AgentToolNameQueryBusinessState:
		if call.QueryState != nil {
			return call.QueryState.MarshalJSON()
		}
	case protocol.AgentToolNameProposeResourceChange:
		if call.ProposeChange != nil {
			return call.ProposeChange.MarshalJSON()
		}
	}
	return nil, errTool
}

func projectMessages(messages []protocol.AgentMessage) ([]*schema.Message, error) {
	out := make([]*schema.Message, 0, len(messages))
	for _, original := range messages {
		if _, err := original.MarshalJSON(); err != nil {
			return nil, errModel
		}
		m := &schema.Message{Role: schema.RoleType(original.Role)}
		var text strings.Builder
		for _, part := range original.Parts {
			switch part.Kind {
			case protocol.AgentMessagePartKindText:
				if part.Text == nil || (m.Role != schema.User && m.Role != schema.Assistant) {
					return nil, errModel
				}
				text.WriteString(*part.Text)
			case protocol.AgentMessagePartKindToolCall:
				if part.ToolCall == nil || m.Role != schema.Assistant {
					return nil, errModel
				}
				call := *part.ToolCall
				args, err := toolCallArguments(call)
				if err != nil {
					return nil, errModel
				}
				m.ToolCalls = append(m.ToolCalls, schema.ToolCall{
					ID:       string(call.ToolCallId),
					Type:     "function",
					Function: schema.FunctionCall{Name: string(call.Name), Arguments: string(args)},
				})
			case protocol.AgentMessagePartKindToolResult:
				if part.ToolResult == nil || m.Role != schema.Tool || len(original.Parts) != 1 {
					return nil, errModel
				}
				result, err := part.ToolResult.MarshalJSON()
				if err != nil {
					return nil, errModel
				}
				text.Write(result)
				m.ToolCallID = string(part.ToolResult.ToolCallId)
				m.ToolName = string(part.ToolResult.Name)
			default:
				return nil, errModel
			}
		}
		m.Content = text.String()
		out = append(out, m)
	}
	return out, nil
}

func normalizeToolCallsForCompare(calls []schema.ToolCall) []schema.ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]schema.ToolCall, len(calls))
	for i, c := range calls {
		c.Index = nil
		out[i] = c
	}
	return out
}

func sameMessages(got, want []*schema.Message) bool {
	if len(got) != len(want) {
		return false
	}
	for i, message := range got {
		if message == nil || want[i] == nil {
			return false
		}
		copied := *message
		// Ignore only Eino ADK's documented internal COW message-ID key.
		for name, value := range copied.Extra {
			id, ok := value.(string)
			if name != "_eino_msg_id" || !ok || id == "" {
				return false
			}
		}
		copied.Extra = nil
		copied.ToolCalls = normalizeToolCallsForCompare(copied.ToolCalls)
		wantCopy := *want[i]
		wantCopy.Extra = nil
		wantCopy.ToolCalls = normalizeToolCallsForCompare(wantCopy.ToolCalls)
		if !reflect.DeepEqual(&copied, &wantCopy) {
			return false
		}
	}
	return true
}

func validateStart(start protocol.AgentRuntimeStart, runID protocol.UUID, cursor uint64) ([]*schema.Message, map[protocol.AgentToolName]bool, map[protocol.UUID]bool, map[string]bool, error) {
	if len(start.Messages) == 0 {
		return nil, nil, nil, nil, errModel
	}
	last := start.Messages[len(start.Messages)-1]
	if last.RunId != runID || last.Role != protocol.AgentMessageRoleUser || protocol.Revision(last.Cursor) != start.MessageCursor {
		return nil, nil, nil, nil, errModel
	}
	raw, err := json.Marshal(start.Messages)
	if err != nil || len(raw) > protocol.AgentContextMaxBytes {
		return nil, nil, nil, nil, errModel
	}
	allowed := make(map[protocol.AgentToolName]bool, len(start.Definition.Tools))
	for _, perm := range start.Definition.Tools {
		if toolArgumentSchema(perm.Name) == "" || allowed[perm.Name] {
			return nil, nil, nil, nil, errTool
		}
		allowed[perm.Name] = true
	}

	var previous uint64
	seenCalls := make(map[protocol.UUID]bool)
	seenProviders := make(map[string]bool)
	pending := make(map[protocol.UUID]protocol.AgentToolName)
	for _, item := range start.Messages {
		current, err := protocol.RevisionUint64(protocol.Revision(item.Cursor))
		if err != nil || current <= previous || current > cursor {
			return nil, nil, nil, nil, errModel
		}
		previous = current
		if item.Role != protocol.AgentMessageRoleTool && len(pending) != 0 {
			return nil, nil, nil, nil, errModel
		}
		switch item.Role {
		case protocol.AgentMessageRoleUser:
			for _, p := range item.Parts {
				if p.Kind != protocol.AgentMessagePartKindText || p.Text == nil {
					return nil, nil, nil, nil, errModel
				}
			}
		case protocol.AgentMessageRoleAssistant:
			for _, p := range item.Parts {
				if p.Kind == protocol.AgentMessagePartKindToolCall {
					if p.ToolCall == nil || seenCalls[p.ToolCall.ToolCallId] || seenProviders[p.ToolCall.ProviderCallId] {
						return nil, nil, nil, nil, errModel
					}
					seenCalls[p.ToolCall.ToolCallId] = true
					seenProviders[p.ToolCall.ProviderCallId] = true
					pending[p.ToolCall.ToolCallId] = p.ToolCall.Name
				}
			}
		case protocol.AgentMessageRoleTool:
			if len(item.Parts) != 1 || item.Parts[0].Kind != protocol.AgentMessagePartKindToolResult || item.Parts[0].ToolResult == nil {
				return nil, nil, nil, nil, errModel
			}
			res := item.Parts[0].ToolResult
			name, ok := pending[res.ToolCallId]
			if !ok || name != res.Name || res.Outcome != protocol.AgentToolResultOutcomeKnown {
				return nil, nil, nil, nil, errModel
			}
			delete(pending, res.ToolCallId)
		default:
			return nil, nil, nil, nil, errModel
		}
	}
	if len(pending) != 0 {
		return nil, nil, nil, nil, errModel
	}
	projected, err := projectMessages(start.Messages)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return projected, allowed, seenCalls, seenProviders, nil
}

func runTurn(
	ctx context.Context,
	runID protocol.UUID,
	start protocol.AgentRuntimeStart,
	dynamicTools []DynamicToolDescriptor,
	modelReq chan<- protocol.AgentRuntimeModelRequest,
	modelDelta <-chan ModelStreamDelta,
	modelRes <-chan modelStepReply,
	toolReq chan<- protocol.AgentRuntimeToolRequest,
	toolRes <-chan protocol.AgentToolResult,
	dynToolReq chan<- dynamicToolReq,
	dynToolRes <-chan DynamicToolResult,
) protocol.AgentRuntimeEnd {
	end := protocol.AgentRuntimeEnd{
		LogicalState:      protocol.AgentRuntimeEndLogicalStateFailed,
		LastMessageCursor: start.MessageCursor,
	}
	cursor, err := strconv.ParseUint(string(start.MessageCursor), 10, 63)
	if err != nil {
		return end
	}
	messages, allowed, seenCalls, seenProviders, err := validateStart(start, runID, cursor)
	if err != nil {
		return end
	}

	allowedDyn := make(map[string]dynamicToolSpec, len(dynamicTools))
	state := &turnState{
		ctx:                 ctx,
		runID:               runID,
		instruction:         string(start.Definition.Instructions),
		modelReq:            modelReq,
		modelDelta:          modelDelta,
		modelRes:            modelRes,
		toolReq:             toolReq,
		toolRes:             toolRes,
		dynToolReq:          dynToolReq,
		dynToolRes:          dynToolRes,
		allowedTools:        allowed,
		allowedDynamicTools: allowedDyn,
		history:             append([]protocol.AgentMessage(nil), start.Messages...),
		einoHistory:         append([]*schema.Message(nil), messages...),
		cursor:              cursor,
		confirmedCursor:     start.MessageCursor,
		nextStep:            1,
		seenCallIDs:         seenCalls,
		seenProviderIDs:     seenProviders,
	}

	gateway := &hostModel{state: state}
	tools := make([]tool.BaseTool, 0, len(start.Definition.Tools)+len(dynamicTools))
	for _, perm := range start.Definition.Tools {
		params, err := toolParameters(perm.Name)
		if err != nil {
			return end
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return end
		}
		var paramSchema jsonschema.Schema
		if err := json.Unmarshal(raw, &paramSchema); err != nil {
			return end
		}
		info := &schema.ToolInfo{
			Name:        string(perm.Name),
			ParamsOneOf: schema.NewParamsOneOfByJSONSchema(&paramSchema),
		}
		gateway.tools = append(gateway.tools, info)
		tools = append(tools, &hostTool{state: state, name: perm.Name, info: info})
	}
	for _, dyn := range dynamicTools {
		info, normSchema, err := buildDynamicToolInfo(dyn)
		if err != nil {
			return end
		}
		if _, dup := allowedDyn[dyn.Name]; dup {
			return end
		}
		allowedDyn[dyn.Name] = dynamicToolSpec{desc: dyn, schemaBytes: normSchema}
		gateway.tools = append(gateway.tools, info)
		tools = append(tools, &hostDynamicTool{
			state:       state,
			name:        dyn.Name,
			schemaBytes: normSchema,
			info:        info,
		})
	}

	// Keep the ADK algorithm context uncanceled so Runner.Run always drains the
	// original iterator to EOF, while every Host model/tool bridge honors ctx.
	algorithmCtx := context.WithoutCancel(context.Background())
	worker, err := adk.NewChatModelAgent(algorithmCtx, &adk.ChatModelAgentConfig{
		Name:        "AboardEinoToolAgent",
		Model:       gateway,
		Instruction: state.instruction,
		GenModelInput: func(_ context.Context, instruction string, input *adk.TypedAgentInput[*schema.Message]) ([]*schema.Message, error) {
			return append([]*schema.Message{schema.SystemMessage(instruction)}, input.Messages...), nil
		},
		ToolsConfig: adk.ToolsConfig{
			ToolsNodeConfig: compose.ToolsNodeConfig{
				Tools:               tools,
				ExecuteSequentially: true,
			},
		},
		// Let hostModel enforce AgentModelStepLimit cleanly before step #21.
		MaxIterations: protocol.AgentModelStepLimit + 1,
	})
	if err != nil {
		return end
	}
	events := adk.NewRunner(algorithmCtx, adk.RunnerConfig{Agent: worker, EnableStreaming: true}).Run(algorithmCtx, messages)
	var complete, eventFailed bool
	for event, ok := events.Next(); ok; event, ok = events.Next() {
		if event == nil {
			continue
		}
		if event.Err != nil {
			eventFailed = true
			continue
		}
		if event.Output != nil && event.Output.MessageOutput != nil {
			msg, msgErr := event.Output.MessageOutput.GetMessage()
			if msgErr != nil {
				eventFailed = true
				continue
			}
			if msg != nil && msg.Role == schema.Assistant {
				complete = len(msg.ToolCalls) == 0 && msg.Content == state.lastAssistantText
			}
		}
	}
	state.wg.Wait()

	end.LastMessageCursor = state.confirmedCursor
	lastIsAssistant := len(state.einoHistory) > 0 && state.einoHistory[len(state.einoHistory)-1].Role == schema.Assistant
	switch {
	case errors.Is(context.Cause(ctx), context.DeadlineExceeded):
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateTimedOut
	case ctx.Err() != nil:
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateCancelled
	case state.uncertain:
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateUnknown
	case state.hasConfirmedModel && complete && !eventFailed && !state.failed &&
		len(state.pendingCalls) == 0 && lastIsAssistant:
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateSucceeded
	}
	return end
}
