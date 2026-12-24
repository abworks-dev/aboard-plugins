package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/abworks-dev/aboard-host/pluginsdk/agent/protocol"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

var errModel = errors.New("Host model call unavailable")

type hostModel struct {
	start       protocol.AgentRuntimeStart
	request     chan<- protocol.AgentRuntimeModelRequest
	reply       <-chan protocol.AgentRuntimeModelResult
	confirmed   *protocol.AgentMessage
	cursor      uint64
	called      bool
	uncertain   bool
	messageText string
	input       []*schema.Message
}

func (m *hostModel) Generate(ctx context.Context, messages []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	if m.called || ctx.Err() != nil || !slices.EqualFunc(messages, m.input, func(a, b *schema.Message) bool {
		return a != nil && a.Role == b.Role && a.Content == b.Content && len(a.ToolCalls) == 0
	}) {
		return nil, errModel
	}
	m.called = true
	request := protocol.AgentRuntimeModelRequest{
		StepId: frameID(), StepIndex: 1, ExpectedMessageCursor: m.start.MessageCursor, Messages: m.start.Messages,
	}
	select {
	case m.request <- request:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case reply := <-m.reply:
		if reply.Outcome != protocol.AgentRuntimeModelResultOutcomeConfirmed {
			m.uncertain = reply.Outcome == protocol.AgentRuntimeModelResultOutcomeUnknown
			return nil, errModel
		}
		msg := reply.Message
		if msg == nil {
			return nil, errModel
		}
		cursor, err := protocol.RevisionUint64(protocol.Revision(msg.Cursor))
		if err != nil || cursor != m.cursor+1 {
			return nil, errModel
		}
		// The Host has confirmed this history message. Keep its cursor even when
		// the model attempts a capability this runtime does not support.
		m.confirmed = msg
		text, err := textOf(*msg)
		if err != nil {
			return nil, err
		}
		m.messageText = text
		return schema.AssistantMessage(text, nil), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (*hostModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errModel
}

func textOf(message protocol.AgentMessage) (string, error) {
	var text strings.Builder
	for _, part := range message.Parts {
		if part.Kind != protocol.AgentMessagePartKindText {
			return "", errModel
		}
		text.WriteString(*part.Text)
	}
	return text.String(), nil
}

func project(start protocol.AgentRuntimeStart, runID protocol.UUID, cursor uint64) ([]*schema.Message, error) {
	if len(start.Messages) == 0 || len(start.Definition.Tools) != 0 {
		return nil, errModel
	}
	last := start.Messages[len(start.Messages)-1]
	if last.RunId != runID || last.Role != protocol.AgentMessageRoleUser || protocol.Revision(last.Cursor) != start.MessageCursor {
		return nil, errModel
	}
	b, err := json.Marshal(start.Messages)
	if err != nil || len(b) > protocol.AgentContextMaxBytes {
		return nil, errModel
	}
	var previous uint64
	messages := make([]*schema.Message, 0, len(start.Messages))
	for _, item := range start.Messages {
		current, err := protocol.RevisionUint64(protocol.Revision(item.Cursor))
		if err != nil || current <= previous || current > cursor {
			return nil, errModel
		}
		previous = current
		text, err := textOf(item)
		if err != nil {
			return nil, err
		}
		switch item.Role {
		case protocol.AgentMessageRoleUser:
			messages = append(messages, schema.UserMessage(text))
		case protocol.AgentMessageRoleAssistant:
			messages = append(messages, schema.AssistantMessage(text, nil))
		default:
			return nil, errModel
		}
	}
	return messages, nil
}

func runTurn(ctx context.Context, runID protocol.UUID, start protocol.AgentRuntimeStart,
	requests chan<- protocol.AgentRuntimeModelRequest, replies <-chan protocol.AgentRuntimeModelResult) protocol.AgentRuntimeEnd {
	end := protocol.AgentRuntimeEnd{LogicalState: protocol.AgentRuntimeEndLogicalStateFailed, LastMessageCursor: start.MessageCursor}
	cursor, err := strconv.ParseUint(string(start.MessageCursor), 10, 63)
	if err != nil {
		return end
	}
	messages, err := project(start, runID, cursor)
	if err != nil {
		return end
	}
	input := append([]*schema.Message{schema.SystemMessage(string(start.Definition.Instructions))}, messages...)
	gateway := &hostModel{start: start, request: requests, reply: replies, cursor: cursor, input: input}
	worker, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name: "AboardTextAgent", Model: gateway, MaxIterations: 1,
		GenModelInput: func(_ context.Context, instruction string, input *adk.TypedAgentInput[*schema.Message]) ([]*schema.Message, error) {
			return append([]*schema.Message{schema.SystemMessage(instruction)}, input.Messages...), nil
		},
		Instruction: string(start.Definition.Instructions),
	})
	if err != nil {
		return end
	}
	events := adk.NewRunner(ctx, adk.RunnerConfig{Agent: worker}).Run(ctx, messages)
	var complete, failed bool
	for event, ok := events.Next(); ok; event, ok = events.Next() {
		if event.Err != nil {
			failed = true
			continue
		}
		if event.Output != nil && event.Output.MessageOutput != nil {
			msg := event.Output.MessageOutput.Message
			complete = msg != nil && msg.Role == schema.Assistant && msg.Content == gateway.messageText
		}
	}
	if gateway.confirmed != nil {
		end.LastMessageCursor = protocol.Revision(gateway.confirmed.Cursor)
	}
	switch {
	case errors.Is(context.Cause(ctx), context.DeadlineExceeded):
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateTimedOut
	case ctx.Err() != nil:
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateCancelled
	case gateway.uncertain:
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateUnknown
	case gateway.confirmed != nil && complete && !failed:
		end.LogicalState = protocol.AgentRuntimeEndLogicalStateSucceeded
	}
	return end
}
