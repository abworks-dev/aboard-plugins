package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/agent/protocol"
)

type received struct {
	kind    string
	control *protocol.AgentRuntimeControlFrame
	run     *protocol.AgentRuntimeFrame
	ext     *AgentRuntimeExtFrame
	err     error
}

type peer struct {
	t       *testing.T
	cmd     *exec.Cmd
	in      io.WriteCloser
	out     chan received
	stderr  bytes.Buffer
	exited  chan struct{}
	waitErr error
	counter int
}

func startPeer(t *testing.T) *peer {
	t.Helper()
	workerPath := os.Getenv("ABOARD_EINO_WORKER")
	if workerPath == "" {
		t.Skip("set ABOARD_EINO_WORKER to the compiled worker")
	}
	cmd := exec.Command(workerPath)
	cmd.Env = []string{}
	p := &peer{t: t, cmd: cmd, out: make(chan received, 16), exited: make(chan struct{})}
	var err error
	p.in, err = cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = &p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			var n uint32
			if err := binary.Read(stdout, binary.BigEndian, &n); err != nil {
				p.out <- received{err: err}
				return
			}
			if n == 0 || n > protocol.AgentRuntimeFrameMaxBytes {
				p.out <- received{err: errWire}
				return
			}
			raw := make([]byte, int(n))
			if _, err := io.ReadFull(stdout, raw); err != nil {
				p.out <- received{err: err}
				return
			}
			var tag struct {
				Kind      string `json:"kind"`
				Extension string `json:"extension"`
			}
			if err := json.Unmarshal(raw, &tag); err != nil {
				p.out <- received{err: err}
				return
			}
			if tag.Extension == agentRuntimeExtVersion {
				var f AgentRuntimeExtFrame
				if err := json.Unmarshal(raw, &f); err != nil {
					p.out <- received{err: err}
					return
				}
				p.out <- received{kind: tag.Kind, ext: &f}
				continue
			}
			switch tag.Kind {
			case "runtimeStaged", "runtimePublished", "runtimeChecked", "runtimeCutoff", "runtimeDiscarded", "runtimeRejected":
				if err := protocol.ValidateJSON("AgentRuntimeControlFrame", raw); err != nil {
					p.out <- received{err: err}
					return
				}
				var f protocol.AgentRuntimeControlFrame
				if err := json.Unmarshal(raw, &f); err != nil {
					p.out <- received{err: err}
					return
				}
				p.out <- received{kind: tag.Kind, control: &f}
			case "runtimeModelRequest", "runtimeToolRequest", "runtimeEnd", "runtimeQuiesced", "runtimeExecutorRequest":
				if err := protocol.ValidateJSON("AgentRuntimeFrame", raw); err != nil {
					p.out <- received{err: err}
					return
				}
				var f protocol.AgentRuntimeFrame
				if err := json.Unmarshal(raw, &f); err != nil {
					p.out <- received{err: err}
					return
				}
				p.out <- received{kind: tag.Kind, run: &f}
			default:
				p.out <- received{err: fmt.Errorf("unexpected worker kind %q", tag.Kind)}
				return
			}
		}
	}()
	go func() {
		p.waitErr = cmd.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		_ = p.in.Close()
		select {
		case <-p.exited:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-p.exited
			t.Log("worker needed cleanup termination")
		}
		if t.Failed() && p.stderr.Len() > 0 {
			t.Logf("worker diagnostic: %s", strings.TrimSpace(p.stderr.String()))
		}
	})
	return p
}

func (p *peer) send(value any, schema string) {
	p.t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := protocol.ValidateJSON(schema, raw); err != nil {
		p.t.Fatalf("fixture is not valid %s: %v", schema, err)
	}
	if err := binary.Write(p.in, binary.BigEndian, uint32(len(raw))); err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.in.Write(raw); err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) sendControl(f protocol.AgentRuntimeControlFrame) {
	p.send(f, "AgentRuntimeControlFrame")
}
func (p *peer) sendRun(f protocol.AgentRuntimeFrame) { p.send(f, "AgentRuntimeFrame") }
func (p *peer) sendExt(f AgentRuntimeExtFrame) {
	p.t.Helper()
	raw, err := json.Marshal(f)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := binary.Write(p.in, binary.BigEndian, uint32(len(raw))); err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.in.Write(raw); err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) next(kind string) received {
	p.t.Helper()
	select {
	case r := <-p.out:
		if r.err != nil {
			p.t.Fatalf("reading %s: %v", kind, r.err)
		}
		if r.kind != kind {
			p.t.Fatalf("got %s, want %s", r.kind, kind)
		}
		return r
	case <-time.After(5 * time.Second):
		p.t.Fatalf("timed out waiting for %s", kind)
		return received{}
	}
}

func (p *peer) finish(want int) {
	p.t.Helper()
	_ = p.in.Close()
	select {
	case <-p.exited:
	case <-time.After(5 * time.Second):
		p.t.Fatal("worker did not exit after channel close")
	}
	got := -1
	if p.cmd.ProcessState != nil {
		got = p.cmd.ProcessState.ExitCode()
	}
	if got != want {
		p.t.Fatalf("worker exit = %d, want %d (wait error %v)", got, want, p.waitErr)
	}
}

func (p *peer) id() protocol.UUID {
	p.counter++
	return protocol.UUID(fmt.Sprintf("10000000-0000-4000-8000-%012x", p.counter))
}

type hostFixture struct {
	t            *testing.T
	p            *peer
	controlScope protocol.AgentRuntimeControlScope
	scope        protocol.AgentRuntimeScope
	generation   protocol.UUID
	handle       protocol.UUID
}

const syntheticDigest = protocol.Digest("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")

func newHost(t *testing.T) *hostFixture {
	p := startPeer(t)
	f := &hostFixture{t: t, p: p, generation: p.id()}
	f.controlScope = protocol.AgentRuntimeControlScope{
		InstallationId: p.id(), TenantId: p.id(), WorkspaceId: p.id(), OpenEpoch: p.id(), Runtime: runtimeSelection,
	}
	f.scope = protocol.AgentRuntimeScope{
		InstallationId: f.controlScope.InstallationId, TenantId: f.controlScope.TenantId,
		PrincipalId: p.id(), SessionGeneration: p.id(), HostInstanceId: syntheticDigest, GrantVersion: "1",
		WorkspaceId: f.controlScope.WorkspaceId, OpenEpoch: f.controlScope.OpenEpoch,
		AgentSessionId: p.id(), RunId: p.id(), Runtime: runtimeSelection, RuntimeGeneration: f.generation,
	}
	return f
}

func (f *hostFixture) stage() *protocol.AgentRuntimeControlFrame {
	f.t.Helper()
	f.p.sendControl(protocol.AgentRuntimeControlFrame{Version: 1, FrameId: f.p.id(), Scope: f.controlScope,
		Sequence: "1", Kind: protocol.AgentRuntimeControlFrameKindHostStage, Generation: f.generation})
	r := f.p.next("runtimeStaged")
	f.handle = *r.control.HandleId
	return r.control
}

func (f *hostFixture) publish() *protocol.AgentRuntimeControlFrame {
	f.t.Helper()
	f.p.sendControl(protocol.AgentRuntimeControlFrame{Version: 1, FrameId: f.p.id(), Scope: f.controlScope,
		Sequence: "2", Kind: protocol.AgentRuntimeControlFrameKindHostPublish, Generation: f.generation, HandleId: &f.handle})
	return f.p.next("runtimePublished").control
}

func (f *hostFixture) published() *hostFixture {
	f.t.Helper()
	r := f.stage()
	want := capabilities
	if r.Scope != f.controlScope || r.ReplyTo == nil || *r.ReplyTo == "" || r.HandleId == nil || r.Capabilities == nil ||
		r.Sequence != "1" || r.Generation != f.generation || *r.Capabilities != want {
		f.t.Fatal("stage acknowledgement does not bind the exact request and advertised capabilities")
	}
	if !r.Capabilities.WorkspaceBusinessTools || !r.Capabilities.StreamingDelivery || r.Capabilities.PhysicalEndObservation {
		f.t.Fatal("candidate advertised unexpected capabilities")
	}
	pub := f.publish()
	if pub.Scope != f.controlScope || pub.ReplyTo == nil || pub.HandleId == nil || *pub.HandleId != f.handle || pub.Capabilities != nil || pub.Sequence != "2" {
		f.t.Fatal("publish acknowledgement does not bind the staged handle")
	}
	f.p.sendControl(protocol.AgentRuntimeControlFrame{Version: 1, FrameId: f.p.id(), Scope: f.controlScope,
		Sequence: "3", Kind: protocol.AgentRuntimeControlFrameKindHostCheck, Generation: f.generation, HandleId: &f.handle})
	checked := f.p.next("runtimeChecked").control
	if checked.Scope != f.controlScope || checked.ReplyTo == nil || checked.HandleId == nil || *checked.HandleId != f.handle || checked.Sequence != "3" {
		f.t.Fatal("check acknowledgement does not bind the published handle")
	}
	return f
}

func userMessage(id protocol.UUID, runID protocol.UUID, cursor, text string) protocol.AgentMessage {
	return protocol.AgentMessage{MessageId: id, RunId: runID, Cursor: protocol.PositiveRevision(cursor),
		Role: protocol.AgentMessageRoleUser, Parts: []protocol.AgentMessagePart{{Kind: protocol.AgentMessagePartKindText, Text: &text}}}
}

func (f *hostFixture) startWithTools(runID protocol.UUID, cursor string, messages []protocol.AgentMessage, tools []protocol.AgentToolPermission, ms int64) protocol.AgentRuntimeFrame {
	scope := f.scope
	scope.RunId = runID
	if tools == nil {
		tools = []protocol.AgentToolPermission{}
	}
	return protocol.AgentRuntimeFrame{Version: 1, FrameId: f.p.id(), Scope: scope, Sequence: "1",
		Kind: protocol.AgentRuntimeFrameKindHostRunStart, Start: &protocol.AgentRuntimeStart{
			Agent: protocol.AgentDefinitionBinding{ResourceId: f.p.id(), Version: "1", ContentDigest: syntheticDigest},
			Definition: protocol.AgentDefinition{TypeVersion: protocol.AgentDefinitionTypeVersionAgentDefinitionV1,
				Instructions: "Synthetic instructions {preserve-literal-braces}. Use only Host replies.", Tools: tools},
			MessageCursor: protocol.Revision(cursor), Messages: messages, Model: "synthetic.author-model", RemainingMilliseconds: ms,
		}}
}

func (f *hostFixture) start(runID protocol.UUID, cursor string, messages []protocol.AgentMessage, ms int64) protocol.AgentRuntimeFrame {
	return f.startWithTools(runID, cursor, messages, []protocol.AgentToolPermission{}, ms)
}

func (f *hostFixture) modelResult(scope protocol.AgentRuntimeScope, seq int, result protocol.AgentRuntimeModelResult) {
	f.p.sendRun(protocol.AgentRuntimeFrame{Version: 1, FrameId: f.p.id(), Scope: scope,
		Sequence: protocol.PositiveRevision(strconv.Itoa(seq)), Kind: protocol.AgentRuntimeFrameKindHostModelResult, ModelResult: &result})
}

func (f *hostFixture) toolResult(scope protocol.AgentRuntimeScope, seq int, result protocol.AgentToolResult) {
	f.p.sendRun(protocol.AgentRuntimeFrame{Version: 1, FrameId: f.p.id(), Scope: scope,
		Sequence: protocol.PositiveRevision(strconv.Itoa(seq)), Kind: protocol.AgentRuntimeFrameKindHostToolResult, ToolResult: &result})
}

func (f *hostFixture) cancel(scope protocol.AgentRuntimeScope, seq int, reason protocol.AgentRuntimeCancelReason) {
	f.p.sendRun(protocol.AgentRuntimeFrame{Version: 1, FrameId: f.p.id(), Scope: scope,
		Sequence: protocol.PositiveRevision(strconv.Itoa(seq)), Kind: protocol.AgentRuntimeFrameKindHostCancel,
		Cancel: &protocol.AgentRuntimeCancel{ControlId: f.p.id(), Reason: reason}})
}

func (f *hostFixture) acknowledge(scope protocol.AgentRuntimeScope, seq int, endFrameID protocol.UUID) protocol.UUID {
	id := f.p.id()
	f.p.sendRun(protocol.AgentRuntimeFrame{Version: 1, FrameId: id, Scope: scope,
		Sequence: protocol.PositiveRevision(strconv.Itoa(seq)), Kind: protocol.AgentRuntimeFrameKindHostAck,
		Ack: &protocol.AgentRuntimeAck{FrameId: endFrameID, Outcome: protocol.AgentRuntimeAckOutcomeConfirmed}})
	return id
}

func confirmed(step protocol.UUID, runID protocol.UUID, messageID protocol.UUID, cursor, text string) protocol.AgentRuntimeModelResult {
	return protocol.AgentRuntimeModelResult{StepId: step, Outcome: protocol.AgentRuntimeModelResultOutcomeConfirmed,
		Message: &protocol.AgentMessage{MessageId: messageID, Cursor: protocol.PositiveRevision(cursor), RunId: runID,
			Role: protocol.AgentMessageRoleAssistant, Parts: []protocol.AgentMessagePart{{Kind: protocol.AgentMessagePartKindText, Text: &text}}},
		Usage: protocol.AgentUsage{State: protocol.AgentUsageStateReported, InputTokens: ptr(protocol.Revision("11")), OutputTokens: ptr(protocol.Revision("7"))},
	}
}

func confirmedWithParts(step protocol.UUID, runID protocol.UUID, messageID protocol.UUID, cursor string, parts ...protocol.AgentMessagePart) protocol.AgentRuntimeModelResult {
	return protocol.AgentRuntimeModelResult{StepId: step, Outcome: protocol.AgentRuntimeModelResultOutcomeConfirmed,
		Message: &protocol.AgentMessage{MessageId: messageID, Cursor: protocol.PositiveRevision(cursor), RunId: runID,
			Role: protocol.AgentMessageRoleAssistant, Parts: parts},
		Usage: protocol.AgentUsage{State: protocol.AgentUsageStateReported, InputTokens: ptr(protocol.Revision("21")), OutputTokens: ptr(protocol.Revision("9"))},
	}
}

func ptr[T any](value T) *T { return &value }

func sameMessagesIgnoringID(got, want []protocol.AgentMessage) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		g := got[i]
		g.MessageId = want[i].MessageId
		if !reflect.DeepEqual(g, want[i]) {
			return false
		}
	}
	return true
}

func expectQuiescedSeq(t *testing.T, f *hostFixture, scope protocol.AgentRuntimeScope, ackSeq int, wantProofSeq int, end *protocol.AgentRuntimeFrame) {
	t.Helper()
	ackID := f.acknowledge(scope, ackSeq, end.FrameId)
	proof := f.p.next("runtimeQuiesced").run
	if proof.Scope != scope || string(proof.Sequence) != strconv.Itoa(wantProofSeq) ||
		proof.Ack == nil || proof.Ack.FrameId != ackID || proof.Ack.Outcome != protocol.AgentRuntimeAckOutcomeConfirmed {
		t.Fatalf("quiescence proof mismatch: got seq=%s ack=%+v", proof.Sequence, proof.Ack)
	}
}

func TestProcessTwoTurnsAndHistory(t *testing.T) {
	f := newHost(t).published()
	run1, run2 := f.p.id(), f.p.id()
	f.scope.RunId = run1
	first := userMessage(f.p.id(), run1, "1", "synthetic first user turn")
	f.p.sendRun(f.start(run1, "1", []protocol.AgentMessage{first}, 5000))
	request := f.p.next("runtimeModelRequest").run
	if request.Sequence != "1" || request.Scope != f.scope || request.Scope.RunId != run1 ||
		request.ModelRequest == nil || request.ModelRequest.StepIndex != 1 || request.ModelRequest.ExpectedMessageCursor != "1" ||
		!reflect.DeepEqual(request.ModelRequest.Messages, []protocol.AgentMessage{first}) {
		t.Fatal("first controlled model request does not bind the original projection")
	}
	reply1 := confirmed(request.ModelRequest.StepId, run1, f.p.id(), "2", "synthetic first controlled reply")
	f.modelResult(request.Scope, 2, reply1)
	end1 := f.p.next("runtimeEnd").run
	if end1.Sequence != "2" || end1.Scope != request.Scope || end1.End == nil ||
		end1.End.LogicalState != protocol.AgentRuntimeEndLogicalStateSucceeded || end1.End.LastMessageCursor != "2" {
		t.Fatalf("first turn did not reach confirmed terminal state: %#v", end1.End)
	}
	expectQuiescedSeq(t, f, request.Scope, 3, 3, end1)

	third := userMessage(f.p.id(), run2, "3", "synthetic second user turn")
	history := []protocol.AgentMessage{first, *reply1.Message, third}
	f.p.sendRun(f.start(run2, "3", history, 5000))
	request2 := f.p.next("runtimeModelRequest").run
	secondScope := f.scope
	secondScope.RunId = run2
	if request2.Sequence != "1" || request2.Scope != secondScope ||
		request2.ModelRequest == nil || request2.ModelRequest.StepIndex != 1 || request2.ModelRequest.ExpectedMessageCursor != "3" ||
		!reflect.DeepEqual(request2.ModelRequest.Messages, history) || request2.ModelRequest.StepId == request.ModelRequest.StepId {
		t.Fatal("second controlled model request did not preserve Host history or independent run identity")
	}
	reply2 := confirmed(request2.ModelRequest.StepId, run2, f.p.id(), "4", "synthetic second controlled reply")
	f.modelResult(request2.Scope, 2, reply2)
	end2 := f.p.next("runtimeEnd").run
	if end2.Sequence != "2" || end2.Scope != request2.Scope || end2.End == nil ||
		end2.End.LogicalState != protocol.AgentRuntimeEndLogicalStateSucceeded || end2.End.LastMessageCursor != "4" {
		t.Fatalf("second turn did not reach confirmed terminal state: %#v", end2.End)
	}
	expectQuiescedSeq(t, f, request2.Scope, 3, 3, end2)
	for index, item := range []struct {
		kind  protocol.AgentRuntimeControlFrameKind
		reply string
	}{{protocol.AgentRuntimeControlFrameKindHostCutoff, "runtimeCutoff"},
		{protocol.AgentRuntimeControlFrameKindHostDiscard, "runtimeDiscarded"}} {
		seq := protocol.PositiveRevision(strconv.Itoa(index + 4))
		id := f.p.id()
		f.p.sendControl(protocol.AgentRuntimeControlFrame{Version: 1, FrameId: id, Scope: f.controlScope,
			Sequence: seq, Kind: item.kind, Generation: f.generation, HandleId: &f.handle})
		r := f.p.next(item.reply).control
		if *r.ReplyTo != id || *r.HandleId != f.handle || r.Scope != f.controlScope || r.Generation != f.generation || r.Sequence != seq {
			t.Fatal("control receipt did not preserve original association")
		}
	}
	f.p.finish(0)
}

func TestToolCallHappyPathAllFourToolsAndMultiStep(t *testing.T) {
	f := newHost(t).published()

	// Turn 1: two search_knowledge calls in one sequential tool batch -> final answer.
	run1 := f.p.id()
	user1 := userMessage(f.p.id(), run1, "1", "search warranty and refund policy")
	tools1 := []protocol.AgentToolPermission{
		{Name: protocol.AgentToolNameSearchKnowledge},
	}
	f.p.sendRun(f.startWithTools(run1, "1", []protocol.AgentMessage{user1}, tools1, 5000))

	mReq1 := f.p.next("runtimeModelRequest").run
	if mReq1.Sequence != "1" || mReq1.ModelRequest.StepIndex != 1 || mReq1.ModelRequest.ExpectedMessageCursor != "1" {
		t.Fatalf("unexpected model step 1: %+v", mReq1.ModelRequest)
	}
	warrantyCall := protocol.AgentToolCall{
		ToolCallId: f.p.id(), ProviderCallId: "prov-search-1", Name: protocol.AgentToolNameSearchKnowledge,
		Search: &protocol.AgentSearchArguments{Query: "warranty"},
	}
	searchCall := protocol.AgentToolCall{
		ToolCallId: f.p.id(), ProviderCallId: "prov-search-2", Name: protocol.AgentToolNameSearchKnowledge,
		Search: &protocol.AgentSearchArguments{Query: "refund"},
	}
	mRes1 := confirmedWithParts(mReq1.ModelRequest.StepId, run1, f.p.id(), "2",
		protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &warrantyCall},
		protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &searchCall},
	)
	f.modelResult(mReq1.Scope, 2, mRes1)

	tReq1 := f.p.next("runtimeToolRequest").run
	if tReq1.Sequence != "2" || tReq1.ToolRequest.StepId != mReq1.ModelRequest.StepId || !reflect.DeepEqual(tReq1.ToolRequest.Call, warrantyCall) {
		t.Fatalf("unexpected tool request 1: %+v", tReq1.ToolRequest)
	}
	tRes1 := protocol.AgentToolResult{
		ToolCallId: warrantyCall.ToolCallId, Name: warrantyCall.Name,
		Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("Warranty: 12 months"),
	}
	f.toolResult(mReq1.Scope, 3, tRes1)

	tReq2 := f.p.next("runtimeToolRequest").run
	if tReq2.Sequence != "3" || tReq2.ToolRequest.StepId != mReq1.ModelRequest.StepId || !reflect.DeepEqual(tReq2.ToolRequest.Call, searchCall) {
		t.Fatalf("unexpected tool request 2: %+v", tReq2.ToolRequest)
	}
	tRes2 := protocol.AgentToolResult{
		ToolCallId: searchCall.ToolCallId, Name: searchCall.Name,
		Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("Refund policy: 30 days"),
	}
	f.toolResult(mReq1.Scope, 4, tRes2)

	mReq2 := f.p.next("runtimeModelRequest").run
	expectedHist1 := []protocol.AgentMessage{
		user1,
		*mRes1.Message,
		{MessageId: f.p.id(), Cursor: "3", RunId: run1, Role: protocol.AgentMessageRoleTool, Parts: []protocol.AgentMessagePart{{Kind: protocol.AgentMessagePartKindToolResult, ToolResult: &tRes1}}},
		{MessageId: f.p.id(), Cursor: "4", RunId: run1, Role: protocol.AgentMessageRoleTool, Parts: []protocol.AgentMessagePart{{Kind: protocol.AgentMessagePartKindToolResult, ToolResult: &tRes2}}},
	}
	if mReq2.Sequence != "4" || mReq2.ModelRequest.StepIndex != 2 || mReq2.ModelRequest.ExpectedMessageCursor != "4" ||
		!sameMessagesIgnoringID(mReq2.ModelRequest.Messages, expectedHist1) {
		t.Fatalf("model step 2 history mismatch: step=%d cursor=%s", mReq2.ModelRequest.StepIndex, mReq2.ModelRequest.ExpectedMessageCursor)
	}
	mRes2 := confirmed(mReq2.ModelRequest.StepId, run1, f.p.id(), "5", "Total is 39.00; refunds allowed within 30 days.")
	f.modelResult(mReq2.Scope, 5, mRes2)

	end1 := f.p.next("runtimeEnd").run
	if end1.Sequence != "5" || end1.End.LogicalState != protocol.AgentRuntimeEndLogicalStateSucceeded || end1.End.LastMessageCursor != "5" {
		t.Fatalf("turn 1 unexpected end: %+v", end1.End)
	}
	expectQuiescedSeq(t, f, mReq1.Scope, 6, 6, end1)

	// Turn 2: replay Turn 1 tool history + exercise read_resource_version, query_business_state, propose_resource_change.
	run2 := f.p.id()
	user2 := userMessage(f.p.id(), run2, "6", "read resource, query state, and propose change")
	turn2History := append(append([]protocol.AgentMessage(nil), expectedHist1...), *mRes2.Message, user2)
	tools2 := []protocol.AgentToolPermission{
		{Name: protocol.AgentToolNameReadResourceVersion},
		{Name: protocol.AgentToolNameQueryBusinessState},
		{Name: protocol.AgentToolNameProposeResourceChange},
	}
	f.p.sendRun(f.startWithTools(run2, "6", turn2History, tools2, 5000))

	r2m1 := f.p.next("runtimeModelRequest").run
	if r2m1.ModelRequest.StepIndex != 1 || r2m1.ModelRequest.ExpectedMessageCursor != "6" || !sameMessagesIgnoringID(r2m1.ModelRequest.Messages, turn2History) {
		t.Fatalf("turn 2 model step 1 did not preserve prior tool history")
	}
	resID := f.p.id()
	readCall := protocol.AgentToolCall{
		ToolCallId: f.p.id(), ProviderCallId: "prov-read-1", Name: protocol.AgentToolNameReadResourceVersion,
		ReadResource: &protocol.AgentReadResourceArguments{ResourceId: resID, Version: "1"},
	}
	f.modelResult(r2m1.Scope, 2, confirmedWithParts(r2m1.ModelRequest.StepId, run2, f.p.id(), "7",
		protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &readCall}))

	r2t1 := f.p.next("runtimeToolRequest").run
	if !reflect.DeepEqual(r2t1.ToolRequest.Call, readCall) {
		t.Fatalf("unexpected read_resource_version call: %+v", r2t1.ToolRequest.Call)
	}
	f.toolResult(r2m1.Scope, 3, protocol.AgentToolResult{
		ToolCallId: readCall.ToolCallId, Name: readCall.Name,
		Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("Resource body v1"),
	})

	r2m2 := f.p.next("runtimeModelRequest").run
	if r2m2.ModelRequest.StepIndex != 2 || r2m2.ModelRequest.ExpectedMessageCursor != "8" {
		t.Fatalf("turn 2 step 2 unexpected cursor: %+v", r2m2.ModelRequest)
	}
	queryCall := protocol.AgentToolCall{
		ToolCallId: f.p.id(), ProviderCallId: "prov-query-1", Name: protocol.AgentToolNameQueryBusinessState,
		QueryState: &protocol.AgentQueryStateArguments{Target: protocol.AgentQueryStateArgumentsTargetRun, TargetId: run1},
	}
	proposeCall := protocol.AgentToolCall{
		ToolCallId: f.p.id(), ProviderCallId: "prov-propose-1", Name: protocol.AgentToolNameProposeResourceChange,
		ProposeChange: &protocol.AgentProposeChangeArguments{
			ResourceId: resID, BaseRevision: "1", BaseDigest: syntheticDigest,
			Title: "Updated policy", Body: "New body text",
		},
	}
	f.modelResult(r2m2.Scope, 4, confirmedWithParts(r2m2.ModelRequest.StepId, run2, f.p.id(), "9",
		protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &queryCall},
		protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &proposeCall}))

	r2t2 := f.p.next("runtimeToolRequest").run
	if !reflect.DeepEqual(r2t2.ToolRequest.Call, queryCall) {
		t.Fatalf("unexpected query_business_state call")
	}
	f.toolResult(r2m2.Scope, 5, protocol.AgentToolResult{
		ToolCallId: queryCall.ToolCallId, Name: queryCall.Name,
		Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("run succeeded"),
	})

	r2t3 := f.p.next("runtimeToolRequest").run
	if !reflect.DeepEqual(r2t3.ToolRequest.Call, proposeCall) {
		t.Fatalf("unexpected propose_resource_change call")
	}
	candID := f.p.id()
	f.toolResult(r2m2.Scope, 6, protocol.AgentToolResult{
		ToolCallId: proposeCall.ToolCallId, Name: proposeCall.Name,
		Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("candidate recorded"),
		CandidateId: &candID, CandidateDigest: ptr(syntheticDigest),
	})

	r2m3 := f.p.next("runtimeModelRequest").run
	if r2m3.ModelRequest.StepIndex != 3 || r2m3.ModelRequest.ExpectedMessageCursor != "11" {
		t.Fatalf("turn 2 step 3 unexpected cursor: %+v", r2m3.ModelRequest)
	}
	f.modelResult(r2m3.Scope, 7, confirmed(r2m3.ModelRequest.StepId, run2, f.p.id(), "12", "Proposal submitted."))
	end2 := f.p.next("runtimeEnd").run
	if end2.End.LogicalState != protocol.AgentRuntimeEndLogicalStateSucceeded || end2.End.LastMessageCursor != "12" {
		t.Fatalf("turn 2 unexpected end: %+v", end2.End)
	}
	expectQuiescedSeq(t, f, r2m1.Scope, 8, 8, end2)
	f.p.finish(0)
}

func TestToolCallUnauthorizedRejectedWithoutDispatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tools []protocol.AgentToolPermission
	}{
		{"no-tools-authorized", []protocol.AgentToolPermission{}},
		{"different-tool-authorized", []protocol.AgentToolPermission{{Name: protocol.AgentToolNameSearchKnowledge}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHost(t).published()
			run := f.p.id()
			f.p.sendRun(f.startWithTools(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "try unauthorized tool")}, tc.tools, 5000))
			mReq := f.p.next("runtimeModelRequest").run
			unauthCall := protocol.AgentToolCall{
				ToolCallId: f.p.id(), ProviderCallId: "prov-unauth", Name: protocol.AgentToolNameProposeResourceChange,
				ProposeChange: &protocol.AgentProposeChangeArguments{
					ResourceId: f.p.id(), BaseRevision: "1", BaseDigest: syntheticDigest, Title: "T", Body: "B",
				},
			}
			f.modelResult(mReq.Scope, 2, confirmedWithParts(mReq.ModelRequest.StepId, run, f.p.id(), "2",
				protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &unauthCall}))
			// Must emit runtimeEnd(failed) directly without sending runtimeToolRequest!
			end := f.p.next("runtimeEnd").run
			if end.Sequence != "2" || end.End.LogicalState != protocol.AgentRuntimeEndLogicalStateFailed || end.End.LastMessageCursor != "2" {
				t.Fatalf("unauthorized tool call did not fail cleanly with preserved cursor: %+v", end.End)
			}
			expectQuiescedSeq(t, f, mReq.Scope, 3, 3, end)
			f.p.finish(0)
		})
	}
}

func TestToolResultOutcomesAndMismatches(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome protocol.AgentToolResultOutcome
		want    protocol.AgentRuntimeEndLogicalState
	}{
		{"rejected", protocol.AgentToolResultOutcomeRejected, protocol.AgentRuntimeEndLogicalStateFailed},
		{"unknown", protocol.AgentToolResultOutcomeUnknown, protocol.AgentRuntimeEndLogicalStateUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHost(t).published()
			run := f.p.id()
			f.p.sendRun(f.startWithTools(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "search")},
				[]protocol.AgentToolPermission{{Name: protocol.AgentToolNameSearchKnowledge}}, 5000))
			mReq := f.p.next("runtimeModelRequest").run
			call := protocol.AgentToolCall{
				ToolCallId: f.p.id(), ProviderCallId: "prov-1", Name: protocol.AgentToolNameSearchKnowledge,
				Search: &protocol.AgentSearchArguments{Query: "policy"},
			}
			f.modelResult(mReq.Scope, 2, confirmedWithParts(mReq.ModelRequest.StepId, run, f.p.id(), "2",
				protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &call}))
			_ = f.p.next("runtimeToolRequest").run
			f.toolResult(mReq.Scope, 3, protocol.AgentToolResult{
				ToolCallId: call.ToolCallId, Name: call.Name, Outcome: tc.outcome,
				ReasonCode: ptr(protocol.ErrorCodeFORBIDDEN),
			})
			end := f.p.next("runtimeEnd").run
			if end.End.LogicalState != tc.want || end.End.LastMessageCursor != "2" {
				t.Fatalf("got %+v, want state=%s cursor=2", end.End, tc.want)
			}
			expectQuiescedSeq(t, f, mReq.Scope, 4, 4, end)
			f.p.finish(0)
		})
	}

	t.Run("mismatched-tool-call-id-fails-wire", func(t *testing.T) {
		f := newHost(t).published()
		run := f.p.id()
		f.p.sendRun(f.startWithTools(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "search")},
			[]protocol.AgentToolPermission{{Name: protocol.AgentToolNameSearchKnowledge}}, 5000))
		mReq := f.p.next("runtimeModelRequest").run
		call := protocol.AgentToolCall{
			ToolCallId: f.p.id(), ProviderCallId: "prov-mismatch", Name: protocol.AgentToolNameSearchKnowledge,
			Search: &protocol.AgentSearchArguments{Query: "policy"},
		}
		f.modelResult(mReq.Scope, 2, confirmedWithParts(mReq.ModelRequest.StepId, run, f.p.id(), "2",
			protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &call}))
		_ = f.p.next("runtimeToolRequest").run
		f.toolResult(mReq.Scope, 3, protocol.AgentToolResult{
			ToolCallId: f.p.id(), Name: call.Name, Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("ok"),
		})
		f.p.finish(1)
	})

	t.Run("unexpected-tool-result-without-pending-request", func(t *testing.T) {
		f := newHost(t).published()
		run := f.p.id()
		f.p.sendRun(f.startWithTools(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "search")},
			[]protocol.AgentToolPermission{{Name: protocol.AgentToolNameSearchKnowledge}}, 5000))
		mReq := f.p.next("runtimeModelRequest").run
		f.toolResult(mReq.Scope, 2, protocol.AgentToolResult{
			ToolCallId: f.p.id(), Name: protocol.AgentToolNameSearchKnowledge, Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("ok"),
		})
		f.p.finish(1)
	})
}

func TestCancelDuringToolWaitAndLateToolResult(t *testing.T) {
	for _, tc := range []struct {
		reason protocol.AgentRuntimeCancelReason
		state  protocol.AgentRuntimeEndLogicalState
		late   bool
	}{
		{protocol.AgentRuntimeCancelReasonUser, protocol.AgentRuntimeEndLogicalStateCancelled, false},
		{protocol.AgentRuntimeCancelReasonDeadline, protocol.AgentRuntimeEndLogicalStateTimedOut, false},
		{protocol.AgentRuntimeCancelReasonAuthorizationRevoked, protocol.AgentRuntimeEndLogicalStateCancelled, true},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			f := newHost(t).published()
			run := f.p.id()
			f.p.sendRun(f.startWithTools(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "search")},
				[]protocol.AgentToolPermission{{Name: protocol.AgentToolNameSearchKnowledge}}, 5000))
			mReq := f.p.next("runtimeModelRequest").run
			call := protocol.AgentToolCall{
				ToolCallId: f.p.id(), ProviderCallId: "prov-cancel", Name: protocol.AgentToolNameSearchKnowledge,
				Search: &protocol.AgentSearchArguments{Query: "policy"},
			}
			f.modelResult(mReq.Scope, 2, confirmedWithParts(mReq.ModelRequest.StepId, run, f.p.id(), "2",
				protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &call}))
			_ = f.p.next("runtimeToolRequest").run
			f.cancel(mReq.Scope, 3, tc.reason)
			end := f.p.next("runtimeEnd").run
			if end.Sequence != "3" || end.End.LogicalState != tc.state || end.End.LastMessageCursor != "2" {
				t.Fatalf("cancel during tool wait mismatch: %+v", end.End)
			}
			if tc.late {
				f.toolResult(mReq.Scope, 4, protocol.AgentToolResult{
					ToolCallId: call.ToolCallId, Name: call.Name, Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("4"),
				})
				f.p.finish(1)
				return
			}
			expectQuiescedSeq(t, f, mReq.Scope, 4, 4, end)
			f.p.finish(0)
		})
	}
}

func TestStepAndToolBudgetsEnforced(t *testing.T) {
	t.Run("model-step-limit-20", func(t *testing.T) {
		f := newHost(t).published()
		run := f.p.id()
		f.p.sendRun(f.startWithTools(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "loop")},
			[]protocol.AgentToolPermission{{Name: protocol.AgentToolNameSearchKnowledge}}, 10000))
		hostSeq := 2
		cursor := 1
		var scope protocol.AgentRuntimeScope
		for step := 1; step <= protocol.AgentModelStepLimit; step++ {
			mReq := f.p.next("runtimeModelRequest").run
			scope = mReq.Scope
			if int(mReq.ModelRequest.StepIndex) != step {
				t.Fatalf("step = %d, want %d", mReq.ModelRequest.StepIndex, step)
			}
			cursor++
			call := protocol.AgentToolCall{
				ToolCallId: f.p.id(), ProviderCallId: fmt.Sprintf("prov-step-%d", step), Name: protocol.AgentToolNameSearchKnowledge,
				Search: &protocol.AgentSearchArguments{Query: fmt.Sprintf("q-%d", step)},
			}
			f.modelResult(scope, hostSeq, confirmedWithParts(mReq.ModelRequest.StepId, run, f.p.id(), strconv.Itoa(cursor),
				protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &call}))
			hostSeq++
			_ = f.p.next("runtimeToolRequest").run
			cursor++
			f.toolResult(scope, hostSeq, protocol.AgentToolResult{
				ToolCallId: call.ToolCallId, Name: call.Name, Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("ok"),
			})
			hostSeq++
		}
		// Step 21 MUST NOT be dispatched; worker must fail closed with cursor=41.
		end := f.p.next("runtimeEnd").run
		if end.End.LogicalState != protocol.AgentRuntimeEndLogicalStateFailed || string(end.End.LastMessageCursor) != strconv.Itoa(cursor) {
			t.Fatalf("step limit did not fail closed at cursor %d: %+v", cursor, end.End)
		}
		expectQuiescedSeq(t, f, scope, hostSeq, 2*protocol.AgentModelStepLimit+2, end)
		f.p.finish(0)
	})

	t.Run("tool-call-limit-64", func(t *testing.T) {
		f := newHost(t).published()
		run := f.p.id()
		f.p.sendRun(f.startWithTools(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "many tools")},
			[]protocol.AgentToolPermission{{Name: protocol.AgentToolNameSearchKnowledge}}, 15000))
		hostSeq := 2
		runtimeSeq := 0
		cursor := 1
		var scope protocol.AgentRuntimeScope
		// 16 steps x 4 tool calls = 64 cumulative tool calls (exact AgentToolCallLimit).
		for step := 1; step <= 16; step++ {
			mReq := f.p.next("runtimeModelRequest").run
			runtimeSeq++
			scope = mReq.Scope
			cursor++
			var calls []protocol.AgentToolCall
			var parts []protocol.AgentMessagePart
			for j := 0; j < 4; j++ {
				call := protocol.AgentToolCall{
					ToolCallId: f.p.id(), ProviderCallId: fmt.Sprintf("prov-bulk-%d-%d", step, j), Name: protocol.AgentToolNameSearchKnowledge,
					Search: &protocol.AgentSearchArguments{Query: fmt.Sprintf("bulk-%d-%d", step, j)},
				}
				calls = append(calls, call)
				parts = append(parts, protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &call})
			}
			f.modelResult(scope, hostSeq, confirmedWithParts(mReq.ModelRequest.StepId, run, f.p.id(), strconv.Itoa(cursor), parts...))
			hostSeq++
			for _, call := range calls {
				_ = f.p.next("runtimeToolRequest").run
				runtimeSeq++
				cursor++
				f.toolResult(scope, hostSeq, protocol.AgentToolResult{
					ToolCallId: call.ToolCallId, Name: call.Name, Outcome: protocol.AgentToolResultOutcomeKnown, Text: ptr("ok"),
				})
				hostSeq++
			}
		}
		// Step 17 attempts tool call #65; worker must fail closed BEFORE dispatching it.
		mReq17 := f.p.next("runtimeModelRequest").run
		runtimeSeq++
		cursor++
		extraCall := protocol.AgentToolCall{
			ToolCallId: f.p.id(), ProviderCallId: "prov-bulk-65", Name: protocol.AgentToolNameSearchKnowledge,
			Search: &protocol.AgentSearchArguments{Query: "bulk-65"},
		}
		f.modelResult(scope, hostSeq, confirmedWithParts(mReq17.ModelRequest.StepId, run, f.p.id(), strconv.Itoa(cursor),
			protocol.AgentMessagePart{Kind: protocol.AgentMessagePartKindToolCall, ToolCall: &extraCall}))
		hostSeq++
		end := f.p.next("runtimeEnd").run
		runtimeSeq++
		if end.End.LogicalState != protocol.AgentRuntimeEndLogicalStateFailed || string(end.End.LastMessageCursor) != strconv.Itoa(cursor) {
			t.Fatalf("over-budget tool #65 did not fail closed before dispatch: %+v", end.End)
		}
		expectQuiescedSeq(t, f, scope, hostSeq, runtimeSeq+1, end)
		f.p.finish(0)
	})

	t.Run("duplicate-tool-permission-wire-rejected", func(t *testing.T) {
		f := newHost(t).published()
		run := f.p.id()
		frame := f.startWithTools(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "dup perms")},
			[]protocol.AgentToolPermission{{Name: protocol.AgentToolNameSearchKnowledge}}, 5000)
		raw, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		// Inject duplicate tool permission directly on the wire to verify worker strict decoding.
		tampered := bytes.Replace(raw, []byte(`[{"name":"search_knowledge"}]`), []byte(`[{"name":"search_knowledge"},{"name":"search_knowledge"}]`), 1)
		if bytes.Equal(tampered, raw) {
			t.Fatal("failed to construct tampered duplicate-tool frame")
		}
		if err := binary.Write(f.p.in, binary.BigEndian, uint32(len(tampered))); err != nil {
			t.Fatal(err)
		}
		if _, err := f.p.in.Write(tampered); err != nil {
			t.Fatal(err)
		}
		f.p.finish(1)
	})
}

func TestControlledModelFailures(t *testing.T) {
	for _, tc := range []struct {
		name        string
		outcome     protocol.AgentRuntimeModelResultOutcome
		cursor      string
		state       protocol.AgentRuntimeEndLogicalState
		finalCursor protocol.Revision
	}{
		{"rejected", protocol.AgentRuntimeModelResultOutcomeRejected, "", protocol.AgentRuntimeEndLogicalStateFailed, "1"},
		{"unknown", protocol.AgentRuntimeModelResultOutcomeUnknown, "", protocol.AgentRuntimeEndLogicalStateUnknown, "1"},
		{"invalid-confirmed-cursor", protocol.AgentRuntimeModelResultOutcomeConfirmed, "7", protocol.AgentRuntimeEndLogicalStateFailed, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHost(t).published()
			run := f.p.id()
			f.p.sendRun(f.start(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "synthetic error case")}, 5000))
			request := f.p.next("runtimeModelRequest").run
			var result protocol.AgentRuntimeModelResult
			if tc.outcome == protocol.AgentRuntimeModelResultOutcomeConfirmed {
				result = confirmed(request.ModelRequest.StepId, run, f.p.id(), tc.cursor, "synthetic unconfirmed cursor")
			} else {
				result = protocol.AgentRuntimeModelResult{StepId: request.ModelRequest.StepId, Outcome: tc.outcome,
					ReasonCode: ptr(protocol.ErrorCodeINVALIDINPUT), Usage: protocol.AgentUsage{State: protocol.AgentUsageStateUnknown}}
			}
			f.modelResult(request.Scope, 2, result)
			end := f.p.next("runtimeEnd").run
			if end.End == nil || end.End.LogicalState != tc.state || end.End.LastMessageCursor != tc.finalCursor {
				t.Fatalf("got %#v, want state=%s cursor=%s", end.End, tc.state, tc.finalCursor)
			}
			expectQuiescedSeq(t, f, request.Scope, 3, 3, end)
			f.p.finish(0)
		})
	}
}

func TestCancelDuringModelWaitAndLateReply(t *testing.T) {
	for _, tc := range []struct {
		reason protocol.AgentRuntimeCancelReason
		state  protocol.AgentRuntimeEndLogicalState
		late   bool
	}{
		{protocol.AgentRuntimeCancelReasonUser, protocol.AgentRuntimeEndLogicalStateCancelled, false},
		{protocol.AgentRuntimeCancelReasonDeadline, protocol.AgentRuntimeEndLogicalStateTimedOut, false},
		{protocol.AgentRuntimeCancelReasonAuthorizationRevoked, protocol.AgentRuntimeEndLogicalStateCancelled, true},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			f := newHost(t).published()
			run := f.p.id()
			f.p.sendRun(f.start(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "synthetic cancel case")}, 5000))
			request := f.p.next("runtimeModelRequest").run
			f.cancel(request.Scope, 2, tc.reason)
			end := f.p.next("runtimeEnd").run
			if end.Sequence != "2" || end.Scope != request.Scope || end.End == nil ||
				end.End.LogicalState != tc.state || end.End.LastMessageCursor != "1" {
				t.Fatalf("cancel did not yield original receipt: %#v", end.End)
			}
			if tc.late {
				f.modelResult(request.Scope, 3, confirmed(request.ModelRequest.StepId, run, f.p.id(), "2", "synthetic late reply"))
				f.p.finish(1)
				return
			}
			expectQuiescedSeq(t, f, request.Scope, 3, 3, end)
			f.p.finish(0)
		})
	}
}

func TestWrongIdentityAndReplayRejected(t *testing.T) {
	t.Run("unadvertised-runtime", func(t *testing.T) {
		f := newHost(t)
		f.controlScope.Runtime.RuntimeId = "pi"
		f.p.sendControl(protocol.AgentRuntimeControlFrame{Version: 1, FrameId: f.p.id(), Scope: f.controlScope,
			Sequence: "1", Kind: protocol.AgentRuntimeControlFrameKindHostStage, Generation: f.generation})
		reject := f.p.next("runtimeRejected").control
		if reject.ReplyTo == nil || reject.HandleId != nil || reject.Capabilities != nil || reject.Scope != f.controlScope {
			t.Fatal("rejection must not establish a handle or capabilities")
		}
		f.p.finish(0)
	})
	t.Run("wrong-version-1.0.0", func(t *testing.T) {
		f := newHost(t)
		f.controlScope.Runtime.RuntimeVersion = "1.0.0"
		f.p.sendControl(protocol.AgentRuntimeControlFrame{Version: 1, FrameId: f.p.id(), Scope: f.controlScope,
			Sequence: "1", Kind: protocol.AgentRuntimeControlFrameKindHostStage, Generation: f.generation})
		reject := f.p.next("runtimeRejected").control
		if reject.HandleId != nil || reject.Capabilities != nil {
			t.Fatal("1.1.0 worker must reject 1.0.0 selection")
		}
		f.p.finish(0)
	})
	t.Run("replayed-run-id", func(t *testing.T) {
		f := newHost(t).published()
		run := f.p.id()
		f.p.sendRun(f.start(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "synthetic replay")}, 5000))
		req := f.p.next("runtimeModelRequest").run
		f.modelResult(req.Scope, 2, confirmed(req.ModelRequest.StepId, run, f.p.id(), "2", "synthetic reply"))
		end := f.p.next("runtimeEnd").run
		expectQuiescedSeq(t, f, req.Scope, 3, 3, end)
		f.p.sendRun(f.start(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "synthetic replay")}, 5000))
		f.p.finish(1)
	})
	t.Run("old-runtime-generation", func(t *testing.T) {
		f := newHost(t).published()
		run := f.p.id()
		frame := f.start(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "synthetic stale generation")}, 5000)
		frame.Scope.RuntimeGeneration = f.p.id()
		f.p.sendRun(frame)
		f.p.finish(1)
	})
	t.Run("oversize-length-before-allocation", func(t *testing.T) {
		f := newHost(t)
		if err := binary.Write(f.p.in, binary.BigEndian, uint32(protocol.AgentRuntimeFrameMaxBytes+1)); err != nil {
			t.Fatal(err)
		}
		f.p.finish(1)
	})
}
