package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/agent/protocol"
)

var runtimeSelection = protocol.AgentRuntimeSelection{
	RuntimeId:       "eino-adk",
	RuntimeVersion:  "1.2.1",
	ContractVersion: protocol.AgentRuntimeSelectionContractVersionAboardAgentRuntime1,
}

var capabilities = protocol.AgentRuntimeCapabilities{
	MultiTurn:              true,
	HostModelGateway:       true,
	WorkspaceBusinessTools: true,
	ControlledCancellation: true,
	StreamingDelivery:      true,
	HostHistoryRecovery:    true,
}

const maxRememberedRuns = 4096

var errWire = errors.New("agent runtime channel rejected")

func frameID() protocol.UUID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return protocol.UUID(fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]))
}

type packet struct {
	control *protocol.AgentRuntimeControlFrame
	run     *protocol.AgentRuntimeFrame
	ext     *AgentRuntimeExtFrame
	err     error
}

func readPacket(reader io.Reader) packet {
	var n uint32
	if err := binary.Read(reader, binary.BigEndian, &n); err != nil {
		return packet{err: err}
	}
	if n == 0 || n > protocol.AgentRuntimeFrameMaxBytes {
		return packet{err: errWire}
	}
	raw := make([]byte, int(n))
	if _, err := io.ReadFull(reader, raw); err != nil {
		return packet{err: io.ErrUnexpectedEOF}
	}
	var tag struct {
		Kind      string `json:"kind"`
		Extension string `json:"extension"`
	}
	if err := json.Unmarshal(raw, &tag); err != nil {
		return packet{err: errWire}
	}
	if tag.Extension == agentRuntimeExtVersion {
		switch tag.Kind {
		case extKindHostDynamicTools, extKindHostModelDelta, extKindHostDynamicModelRes, extKindHostDynamicToolRes:
			var frame AgentRuntimeExtFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				return packet{err: errWire}
			}
			if frame.Version != 1 || frame.Extension != agentRuntimeExtVersion || frame.FrameID == "" {
				return packet{err: errWire}
			}
			return packet{ext: &frame}
		default:
			return packet{err: errWire}
		}
	}
	switch tag.Kind {
	case "hostStage", "hostPublish", "hostCheck", "hostCutoff", "hostDiscard":
		var frame protocol.AgentRuntimeControlFrame
		return packet{control: &frame, err: json.Unmarshal(raw, &frame)}
	case "hostRunStart", "hostCancel", "hostModelResult", "hostToolResult", "hostAck":
		var frame protocol.AgentRuntimeFrame
		return packet{run: &frame, err: json.Unmarshal(raw, &frame)}
	default:
		return packet{err: errWire}
	}
}

func writeFrame(writer io.Writer, value any) error {
	raw, err := json.Marshal(value) // exported DTO enforces the exact branch and byte limit
	if err != nil {
		return errWire
	}
	if len(raw) == 0 || len(raw) > protocol.AgentRuntimeFrameMaxBytes {
		return errWire
	}
	if err := binary.Write(writer, binary.BigEndian, uint32(len(raw))); err != nil {
		return err
	}
	_, err = writer.Write(raw)
	return err
}

type phase int

const (
	staged phase = iota
	published
	cutoff
)

type binding struct {
	scope      protocol.AgentRuntimeControlScope
	generation protocol.UUID
	handle     protocol.UUID
	phase      phase
}

func (b *binding) admits(scope protocol.AgentRuntimeScope) bool {
	return b != nil && b.phase == published && b.generation == scope.RuntimeGeneration &&
		b.scope == (protocol.AgentRuntimeControlScope{
			InstallationId: scope.InstallationId, TenantId: scope.TenantId, WorkspaceId: scope.WorkspaceId,
			OpenEpoch: scope.OpenEpoch, Runtime: scope.Runtime,
		})
}

type pendingRPC int

const (
	pendingNone pendingRPC = iota
	pendingModel
	pendingTool
	pendingDynTool
)

type modelStepReply struct {
	standard *protocol.AgentRuntimeModelResult
	dynamic  *AgentRuntimeExtFrame
}

type dynamicToolReq struct {
	StepID protocol.UUID
	Call   DynamicToolCall
}

type activeRun struct {
	scope              protocol.AgentRuntimeScope
	ctx                context.Context
	stop               context.CancelCauseFunc
	release            context.CancelFunc
	modelReq           chan protocol.AgentRuntimeModelRequest
	modelDelta         chan ModelStreamDelta
	modelRes           chan modelStepReply
	toolReq            chan protocol.AgentRuntimeToolRequest
	toolRes            chan protocol.AgentToolResult
	dynToolReq         chan dynamicToolReq
	dynToolRes         chan DynamicToolResult
	done               chan protocol.AgentRuntimeEnd
	nextHost           uint64
	nextRuntime        uint64
	pending            pendingRPC
	pendingStep        protocol.UUID
	pendingCallID      protocol.UUID
	pendingToolName    protocol.AgentToolName
	pendingDynToolName string
	end                protocol.UUID
	stopping           bool
}

func newRun(ctx context.Context, frame protocol.AgentRuntimeFrame, dynamicTools []DynamicToolDescriptor) *activeRun {
	timed, release := context.WithTimeout(ctx, time.Duration(frame.Start.RemainingMilliseconds)*time.Millisecond)
	runCtx, stop := context.WithCancelCause(timed)
	run := &activeRun{
		scope:       frame.Scope,
		ctx:         runCtx,
		stop:        stop,
		release:     release,
		nextHost:    2,
		nextRuntime: 1,
		modelReq:    make(chan protocol.AgentRuntimeModelRequest),
		modelDelta:  make(chan ModelStreamDelta, 64),
		modelRes:    make(chan modelStepReply, 1),
		toolReq:     make(chan protocol.AgentRuntimeToolRequest),
		toolRes:     make(chan protocol.AgentToolResult, 1),
		dynToolReq:  make(chan dynamicToolReq),
		dynToolRes:  make(chan DynamicToolResult, 1),
		done:        make(chan protocol.AgentRuntimeEnd, 1),
	}
	go func() {
		run.done <- runTurn(
			runCtx,
			frame.Scope.RunId,
			*frame.Start,
			dynamicTools,
			run.modelReq,
			run.modelDelta,
			run.modelRes,
			run.toolReq,
			run.toolRes,
			run.dynToolReq,
			run.dynToolRes,
		)
	}()
	return run
}

func (r *activeRun) outgoing(kind protocol.AgentRuntimeFrameKind) protocol.AgentRuntimeFrame {
	frame := protocol.AgentRuntimeFrame{
		Version: 1, FrameId: frameID(), Scope: r.scope, Kind: kind,
		Sequence: protocol.PositiveRevision(strconv.FormatUint(r.nextRuntime, 10)),
	}
	r.nextRuntime++
	return frame
}

type channel struct {
	output          io.Writer
	binding         *binding
	nextControl     uint64
	active          *activeRun
	seen            map[protocol.UUID]struct{}
	pendingDynTools map[protocol.UUID][]DynamicToolDescriptor
}

func (c *channel) control(request *protocol.AgentRuntimeControlFrame) error {
	if string(request.Sequence) != strconv.FormatUint(c.nextControl, 10) {
		return errWire
	}
	c.nextControl++
	reply := protocol.AgentRuntimeControlFrame{
		Version: 1, FrameId: frameID(), Scope: request.Scope, Sequence: request.Sequence,
		Generation: request.Generation, ReplyTo: &request.FrameId, Kind: protocol.AgentRuntimeControlFrameKindRuntimeRejected,
	}
	b := c.binding
	if request.Kind == protocol.AgentRuntimeControlFrameKindHostStage {
		if b == nil && c.active == nil && request.Scope.Runtime == runtimeSelection {
			c.binding = &binding{scope: request.Scope, generation: request.Generation, handle: frameID(), phase: staged}
			reply.Kind, reply.HandleId, reply.Capabilities = protocol.AgentRuntimeControlFrameKindRuntimeStaged, &c.binding.handle, &capabilities
		}
	} else if b != nil && request.Scope == b.scope && request.Generation == b.generation && request.HandleId != nil && *request.HandleId == b.handle {
		switch {
		case request.Kind == protocol.AgentRuntimeControlFrameKindHostPublish && b.phase == staged && request.ExpectedHandleId == nil:
			b.phase, reply.Kind = published, protocol.AgentRuntimeControlFrameKindRuntimePublished
		case request.Kind == protocol.AgentRuntimeControlFrameKindHostCheck && b.phase == published:
			reply.Kind = protocol.AgentRuntimeControlFrameKindRuntimeChecked
		case request.Kind == protocol.AgentRuntimeControlFrameKindHostCutoff && b.phase == published:
			b.phase, reply.Kind = cutoff, protocol.AgentRuntimeControlFrameKindRuntimeCutoff
			clear(c.pendingDynTools)
			if c.active != nil {
				c.active.stopping = true
				c.active.stop(context.Canceled)
			}
		case request.Kind == protocol.AgentRuntimeControlFrameKindHostDiscard && b.phase != published && c.active == nil:
			c.binding, reply.Kind = nil, protocol.AgentRuntimeControlFrameKindRuntimeDiscarded
			clear(c.pendingDynTools)
		}
		if reply.Kind != protocol.AgentRuntimeControlFrameKindRuntimeRejected {
			reply.HandleId = request.HandleId
		}
	}
	return writeFrame(c.output, reply)
}

func (c *channel) ext(frame *AgentRuntimeExtFrame) error {
	switch frame.Kind {
	case extKindHostDynamicTools:
		if c.active != nil || !c.binding.admits(frame.Scope) || frame.Scope.RunId == "" {
			return errWire
		}
		if _, replay := c.seen[frame.Scope.RunId]; replay {
			return errWire
		}
		if _, dup := c.pendingDynTools[frame.Scope.RunId]; dup || len(c.pendingDynTools) >= 16 {
			return errWire
		}
		validated, err := validateDynamicToolsList(frame.Tools)
		if err != nil {
			return errWire
		}
		c.pendingDynTools[frame.Scope.RunId] = validated
		return nil

	case extKindHostModelDelta:
		r := c.active
		if r == nil || frame.Scope != r.scope || r.stopping || r.pending != pendingModel ||
			frame.StepID != r.pendingStep || frame.Delta == nil || r.end != "" {
			return errWire
		}
		select {
		case r.modelDelta <- *frame.Delta:
		case <-r.ctx.Done():
		}
		return nil

	case extKindHostDynamicModelRes:
		r := c.active
		stepID := frame.StepID
		if frame.DynamicModelResult != nil && frame.DynamicModelResult.StepID != "" {
			if stepID != "" && frame.DynamicModelResult.StepID != stepID {
				return errWire
			}
			if stepID == "" {
				stepID = frame.DynamicModelResult.StepID
			}
		}
		if r == nil || frame.Scope != r.scope || r.stopping || r.pending != pendingModel ||
			stepID != r.pendingStep || r.end != "" {
			return errWire
		}
		r.pending = pendingNone
		r.pendingStep = ""
		copied := *frame
		copied.StepID = stepID
		r.modelRes <- modelStepReply{dynamic: &copied}
		return nil

	case extKindHostDynamicToolRes:
		r := c.active
		res := frame.Result
		if r == nil || frame.Scope != r.scope || r.stopping || r.pending != pendingDynTool ||
			res == nil || res.ToolCallID != r.pendingCallID || res.Name != r.pendingDynToolName || r.end != "" {
			return errWire
		}
		r.pending = pendingNone
		r.pendingCallID = ""
		r.pendingDynToolName = ""
		r.dynToolRes <- *res
		return nil

	default:
		return errWire
	}
}

func (c *channel) run(ctx context.Context, frame *protocol.AgentRuntimeFrame) error {
	if frame.Kind == protocol.AgentRuntimeFrameKindHostRunStart {
		_, replay := c.seen[frame.Scope.RunId]
		if c.active != nil || replay || len(c.seen) == maxRememberedRuns || frame.Sequence != "1" || frame.Start == nil || !c.binding.admits(frame.Scope) {
			return errWire
		}
		c.seen[frame.Scope.RunId] = struct{}{}
		dynTools := c.pendingDynTools[frame.Scope.RunId]
		delete(c.pendingDynTools, frame.Scope.RunId)
		c.active = newRun(ctx, *frame, dynTools)
		return nil
	}
	r := c.active
	if r == nil || frame.Scope != r.scope || string(frame.Sequence) != strconv.FormatUint(r.nextHost, 10) {
		return errWire
	}
	r.nextHost++
	switch frame.Kind {
	case protocol.AgentRuntimeFrameKindHostCancel:
		if frame.Cancel == nil {
			return errWire
		}
		r.stopping = true
		if frame.Cancel.Reason == protocol.AgentRuntimeCancelReasonDeadline {
			r.stop(context.DeadlineExceeded)
		} else {
			r.stop(context.Canceled)
		}
	case protocol.AgentRuntimeFrameKindHostModelResult:
		result := frame.ModelResult
		if r.stopping || r.pending != pendingModel || result == nil || result.StepId != r.pendingStep || r.end != "" ||
			(result.Message != nil && result.Message.RunId != r.scope.RunId) {
			return errWire
		}
		r.pending = pendingNone
		r.pendingStep = ""
		copied := *result
		r.modelRes <- modelStepReply{standard: &copied}
	case protocol.AgentRuntimeFrameKindHostToolResult:
		result := frame.ToolResult
		if r.stopping || r.pending != pendingTool || result == nil || result.ToolCallId != r.pendingCallID ||
			result.Name != r.pendingToolName || r.end != "" {
			return errWire
		}
		r.pending = pendingNone
		r.pendingCallID = ""
		r.pendingToolName = ""
		r.toolRes <- *result
	case protocol.AgentRuntimeFrameKindHostAck:
		if r.end == "" || frame.Ack == nil || frame.Ack.FrameId != r.end {
			return errWire
		}
		proof := r.outgoing(protocol.AgentRuntimeFrameKindRuntimeQuiesced)
		proof.Ack = &protocol.AgentRuntimeAck{FrameId: frame.FrameId, Outcome: frame.Ack.Outcome}
		r.release()
		c.active = nil
		return writeFrame(c.output, proof)
	default:
		return errWire
	}
	return nil
}

func serve(input io.Reader, output io.Writer) error {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	c := channel{
		output:          output,
		nextControl:     1,
		seen:            make(map[protocol.UUID]struct{}),
		pendingDynTools: make(map[protocol.UUID][]DynamicToolDescriptor),
	}
	defer func() {
		if r := c.active; r != nil {
			r.stop(context.Canceled)
			if r.done != nil {
				<-r.done // the original ADK turn must actually stop after transport failure
			}
			r.release()
		}
	}()
	packets := make(chan packet)
	go func() {
		for {
			frame := readPacket(input)
			select {
			case packets <- frame:
			case <-ctx.Done():
				return
			}
			if frame.err != nil {
				return
			}
		}
	}()
	for {
		var modelReqs <-chan protocol.AgentRuntimeModelRequest
		var toolReqs <-chan protocol.AgentRuntimeToolRequest
		var dynToolReqs <-chan dynamicToolReq
		var done <-chan protocol.AgentRuntimeEnd
		r := c.active
		if r != nil {
			modelReqs, toolReqs, dynToolReqs, done = r.modelReq, r.toolReq, r.dynToolReq, r.done
		}
		select {
		case incoming := <-packets:
			switch {
			case incoming.err == io.EOF && c.active == nil:
				return nil
			case incoming.err != nil:
				return errWire
			case incoming.control != nil:
				if err := c.control(incoming.control); err != nil {
					return err
				}
			case incoming.ext != nil:
				if err := c.ext(incoming.ext); err != nil {
					return err
				}
			case incoming.run != nil:
				if err := c.run(ctx, incoming.run); err != nil {
					return err
				}
			}
		case request := <-modelReqs:
			if r.stopping {
				continue
			}
			if r.pending != pendingNone || r.end != "" {
				return errWire
			}
			r.pending = pendingModel
			r.pendingStep = request.StepId
			frame := r.outgoing(protocol.AgentRuntimeFrameKindRuntimeModelRequest)
			frame.ModelRequest = &request
			if err := writeFrame(output, frame); err != nil {
				return err
			}
		case request := <-toolReqs:
			if r.stopping {
				continue
			}
			if r.pending != pendingNone || r.end != "" {
				return errWire
			}
			r.pending = pendingTool
			r.pendingCallID = request.Call.ToolCallId
			r.pendingToolName = request.Call.Name
			frame := r.outgoing(protocol.AgentRuntimeFrameKindRuntimeToolRequest)
			frame.ToolRequest = &request
			if err := writeFrame(output, frame); err != nil {
				return err
			}
		case request := <-dynToolReqs:
			if r.stopping {
				continue
			}
			if r.pending != pendingNone || r.end != "" {
				return errWire
			}
			r.pending = pendingDynTool
			r.pendingCallID = request.Call.ToolCallID
			r.pendingDynToolName = request.Call.Name
			callCopy := request.Call
			frame := AgentRuntimeExtFrame{
				Version:   1,
				Extension: agentRuntimeExtVersion,
				FrameID:   frameID(),
				Scope:     r.scope,
				Kind:      extKindRuntimeDynamicToolReq,
				StepID:    request.StepID,
				Call:      &callCopy,
			}
			if err := writeFrame(output, frame); err != nil {
				return err
			}
		case end := <-done:
			r.done = nil
			r.pending = pendingNone
			r.pendingStep = ""
			r.pendingCallID = ""
			r.pendingToolName = ""
			r.pendingDynToolName = ""
			frame := r.outgoing(protocol.AgentRuntimeFrameKindRuntimeEnd)
			r.end = frame.FrameId
			frame.End = &end
			if err := writeFrame(output, frame); err != nil {
				return err
			}
		}
	}
}

func main() {
	if len(os.Args) != 1 {
		os.Exit(2)
	}
	if err := serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, errWire)
		os.Exit(1)
	}
}
