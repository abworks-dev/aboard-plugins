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
	"sync"
	"testing"
	"time"

	"github.com/abworks-dev/aboard-host/pluginsdk/agent/protocol"
)

type received struct {
	kind    string
	control *protocol.AgentRuntimeControlFrame
	run     *protocol.AgentRuntimeFrame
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
	once    sync.Once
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
	p := &peer{t: t, cmd: cmd, out: make(chan received, 8), exited: make(chan struct{})}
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
			var tag struct{ Kind string }
			if err := json.Unmarshal(raw, &tag); err != nil {
				p.out <- received{err: err}
				return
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
			case "runtimeModelRequest", "runtimeEnd", "runtimeQuiesced", "runtimeToolRequest", "runtimeExecutorRequest":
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
	if r.Capabilities.WorkspaceBusinessTools || r.Capabilities.StreamingDelivery || r.Capabilities.PhysicalEndObservation {
		f.t.Fatal("candidate advertises an unimplemented capability")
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

func assistantMessage(id protocol.UUID, runID protocol.UUID, cursor, text string) protocol.AgentMessage {
	return protocol.AgentMessage{MessageId: id, RunId: runID, Cursor: protocol.PositiveRevision(cursor),
		Role: protocol.AgentMessageRoleAssistant, Parts: []protocol.AgentMessagePart{{Kind: protocol.AgentMessagePartKindText, Text: &text}}}
}

func (f *hostFixture) start(runID protocol.UUID, cursor string, messages []protocol.AgentMessage, ms int64) protocol.AgentRuntimeFrame {
	scope := f.scope
	scope.RunId = runID
	return protocol.AgentRuntimeFrame{Version: 1, FrameId: f.p.id(), Scope: scope, Sequence: "1",
		Kind: protocol.AgentRuntimeFrameKindHostRunStart, Start: &protocol.AgentRuntimeStart{
			Agent: protocol.AgentDefinitionBinding{ResourceId: f.p.id(), Version: "1", ContentDigest: syntheticDigest},
			Definition: protocol.AgentDefinition{TypeVersion: protocol.AgentDefinitionTypeVersionAgentDefinitionV1,
				Instructions: "Synthetic instructions only. Use only the Host reply; no tools.", Tools: []protocol.AgentToolPermission{}},
			MessageCursor: protocol.Revision(cursor), Messages: messages, Model: "synthetic.author-model", RemainingMilliseconds: ms,
		}}
}

func (f *hostFixture) modelResult(scope protocol.AgentRuntimeScope, seq int, result protocol.AgentRuntimeModelResult) {
	f.p.sendRun(protocol.AgentRuntimeFrame{Version: 1, FrameId: f.p.id(), Scope: scope,
		Sequence: protocol.PositiveRevision(strconv.Itoa(seq)), Kind: protocol.AgentRuntimeFrameKindHostModelResult, ModelResult: &result})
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

func ptr[T any](value T) *T { return &value }

func expectQuiesced(t *testing.T, f *hostFixture, scope protocol.AgentRuntimeScope, ackSeq int, end *protocol.AgentRuntimeFrame) {
	t.Helper()
	ackID := f.acknowledge(scope, ackSeq, end.FrameId)
	proof := f.p.next("runtimeQuiesced").run
	if proof.Scope != scope || proof.Sequence != "3" ||
		proof.Ack == nil || proof.Ack.FrameId != ackID || proof.Ack.Outcome != protocol.AgentRuntimeAckOutcomeConfirmed {
		t.Fatal("quiescence proof does not bind the acknowledged runtimeEnd")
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
	expectQuiesced(t, f, request.Scope, 3, end1)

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
	expectQuiesced(t, f, request2.Scope, 3, end2)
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
			expectQuiesced(t, f, request.Scope, 3, end)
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
				f.p.finish(1) // no quiescence or accepted late assistant result
				return
			}
			expectQuiesced(t, f, request.Scope, 3, end)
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
	t.Run("replayed-run-id", func(t *testing.T) {
		f := newHost(t).published()
		run := f.p.id()
		f.p.sendRun(f.start(run, "1", []protocol.AgentMessage{userMessage(f.p.id(), run, "1", "synthetic replay")}, 5000))
		req := f.p.next("runtimeModelRequest").run
		f.modelResult(req.Scope, 2, confirmed(req.ModelRequest.StepId, run, f.p.id(), "2", "synthetic reply"))
		end := f.p.next("runtimeEnd").run
		expectQuiesced(t, f, req.Scope, 3, end)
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
