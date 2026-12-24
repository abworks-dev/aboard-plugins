package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"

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

type turnState struct {
	ctx               context.Context
	runID             protocol.UUID
	instruction       string
	modelReq          chan<- protocol.AgentRuntimeModelRequest
	modelRes          <-chan protocol.AgentRuntimeModelResult
	toolReq           chan<- protocol.AgentRuntimeToolRequest
	toolRes           <-chan protocol.AgentToolResult
	allowedTools      map[protocol.AgentToolName]bool
	history           []protocol.AgentMessage
	cursor            uint64
	confirmedCursor   protocol.Revision
	nextStep          int64
	pendingStepID     protocol.UUID
	pendingCalls      []protocol.AgentToolCall
	nextTool          int
	totalTools        int
	seenCallIDs       map[protocol.UUID]bool
	seenProviderIDs   map[string]bool
	hasConfirmedModel bool
	lastAssistantText string
	failed            bool
	uncertain         bool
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

func (m *hostModel) Generate(_ context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	s := m.state
	if s == nil || s.failed || s.ctx.Err() != nil {
		return nil, errModel
	}
	options := model.GetCommonOptions(&model.Options{Tools: m.tools}, opts...)
	if !sameTools(options.Tools, m.tools) {
		s.failed = true
		return nil, errModel
	}
	options.Tools = nil
	if !reflect.DeepEqual(*options, model.Options{}) {
		s.failed = true
		return nil, errModel
	}
	if s.nextTool != len(s.pendingCalls) {
		s.failed = true
		return nil, errModel
	}
	if s.nextStep > protocol.AgentModelStepLimit {
		s.failed = true
		return nil, errBudgetExceeded
	}
	projected, err := projectMessages(s.history)
	if err != nil {
		s.failed = true
		return nil, errModel
	}
	want := append([]*schema.Message{schema.SystemMessage(s.instruction)}, projected...)
	if !sameMessages(messages, want) {
		s.failed = true
		return nil, errModel
	}
	rawMessages, err := json.Marshal(s.history)
	if err != nil || len(rawMessages) > protocol.AgentContextMaxBytes {
		s.failed = true
		return nil, errBudgetExceeded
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
	case <-s.ctx.Done():
		s.failed = true
		return nil, s.ctx.Err()
	}
	select {
	case reply := <-s.modelRes:
		if reply.Outcome != protocol.AgentRuntimeModelResultOutcomeConfirmed {
			s.uncertain = reply.Outcome == protocol.AgentRuntimeModelResultOutcomeUnknown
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

		var calls []protocol.AgentToolCall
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
				calls = append(calls, call)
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
	case <-s.ctx.Done():
		s.failed = true
		return nil, s.ctx.Err()
	}
}

func (*hostModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errModel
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
	call := s.pendingCalls[s.nextTool]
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
		s.history = append(s.history, protocol.AgentMessage{
			MessageId: frameID(),
			Cursor:    cursorRev,
			RunId:     s.runID,
			Role:      protocol.AgentMessageRoleTool,
			Parts: []protocol.AgentMessagePart{{
				Kind:       protocol.AgentMessagePartKindToolResult,
				ToolResult: &toolCopy,
			}},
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
	case protocol.AgentToolNameCalculate:
		return "AgentCalculateArguments"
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
	case protocol.AgentToolNameCalculate:
		props["expression"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 512}
		props["places"] = map[string]any{"type": "integer", "minimum": 0, "maximum": 40}
		required = []string{"expression", "places"}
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
	case protocol.AgentToolNameCalculate:
		if call.Calculate != nil {
			return call.Calculate.MarshalJSON()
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

func sameMessages(got, want []*schema.Message) bool {
	if len(got) != len(want) {
		return false
	}
	for i, message := range got {
		if message == nil {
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
		if !reflect.DeepEqual(&copied, want[i]) {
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
	modelReq chan<- protocol.AgentRuntimeModelRequest,
	modelRes <-chan protocol.AgentRuntimeModelResult,
	toolReq chan<- protocol.AgentRuntimeToolRequest,
	toolRes <-chan protocol.AgentToolResult,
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

	state := &turnState{
		ctx:             ctx,
		runID:           runID,
		instruction:     string(start.Definition.Instructions),
		modelReq:        modelReq,
		modelRes:        modelRes,
		toolReq:         toolReq,
		toolRes:         toolRes,
		allowedTools:    allowed,
		history:         append([]protocol.AgentMessage(nil), start.Messages...),
		cursor:          cursor,
		confirmedCursor: start.MessageCursor,
		nextStep:        1,
		seenCallIDs:     seenCalls,
		seenProviderIDs: seenProviders,
	}

	gateway := &hostModel{state: state}
	tools := make([]tool.BaseTool, 0, len(start.Definition.Tools))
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
	events := adk.NewRunner(algorithmCtx, adk.RunnerConfig{Agent: worker, EnableStreaming: false}).Run(algorithmCtx, messages)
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
			msg := event.Output.MessageOutput.Message
			if msg != nil && msg.Role == schema.Assistant {
				complete = len(msg.ToolCalls) == 0 && msg.Content == state.lastAssistantText
			}
		}
	}

	end.LastMessageCursor = state.confirmedCursor
	lastMsg := state.history[len(state.history)-1]
	switch {
	case errors.Is(context.Cause(ctx), context.DeadlineExceeded):
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateTimedOut
	case ctx.Err() != nil:
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateCancelled
	case state.uncertain:
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateUnknown
	case state.hasConfirmedModel && complete && !eventFailed && !state.failed &&
		len(state.pendingCalls) == 0 && lastMsg.Role == protocol.AgentMessageRoleAssistant:
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateSucceeded
	}
	return end
}
