// Package engine schedules one validated material-preparation graph with Eino.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	workflow "github.com/abworks-dev/aboard-host/pluginsdk/workflow"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflow/protocol"
	"github.com/abworks-dev/aboard-host/pluginsdk/workflow/worker"
	"github.com/cloudwego/eino/compose"
)

var errUnconfirmed = errors.New("unconfirmed Workflow node or route")

// Every executable binding carries a full Workflow value. Source and field
// prevent a skipped Eino binding's zero value from starting a Host operation.
type nodeOutput struct {
	Source protocol.WorkflowNodeId
	Field  string
	Value  protocol.WorkflowNodeValue
}

func graphKey(id protocol.WorkflowNodeId) string { return "workflow:" + string(id) }

type invocation struct {
	caller    context.Context
	port      worker.Port
	bytes     atomic.Int64
	completed atomic.Bool
}

// Invoke delegates every effect and bound node value to the Host port.
func Invoke(caller context.Context, def protocol.WorkflowDefinition, port worker.Port) error {
	if caller == nil || port == nil {
		return errUnconfirmed
	}
	if err := caller.Err(); err != nil {
		return err
	}
	if err := workflow.ValidateDefinition(def); err != nil {
		return err
	}
	// Use a fresh Eino context without inheriting checkpoint or callback state.
	deadline := time.Now().Add(time.Duration(protocol.WorkflowRunMilliseconds) * time.Millisecond)
	if parentDeadline, ok := caller.Deadline(); ok && parentDeadline.Before(deadline) {
		deadline = parentDeadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	stop := context.AfterFunc(caller, cancel)
	defer stop()

	run := &invocation{caller: caller, port: port}
	graph := run.graph(def)
	compiled, err := graph.Compile(ctx, compose.WithEagerExecutionDisabled())
	if err != nil {
		return err
	}
	if _, err := compiled.Invoke(ctx, struct{}{}); err != nil {
		return err
	}
	if err := run.active(ctx); err != nil {
		return err
	}
	if !run.completed.Load() {
		return errUnconfirmed
	}
	return nil
}

func (run *invocation) graph(def protocol.WorkflowDefinition) *compose.Workflow[struct{}, struct{}] {
	graph := compose.NewWorkflow[struct{}, struct{}]()
	nodes := make(map[protocol.WorkflowNodeId]*compose.WorkflowNode, len(def.Nodes))
	boundInputs := make(map[protocol.WorkflowNodeId]protocol.WorkflowValueBinding, len(def.Bindings))
	for _, binding := range def.Bindings {
		boundInputs[binding.ToNode] = binding
	}
	for _, node := range def.Nodes {
		var visited atomic.Bool
		visit := func(ctx context.Context, value protocol.WorkflowNodeValue) (nodeOutput, error) {
			if !visited.CompareAndSwap(false, true) {
				return nodeOutput{}, errUnconfirmed
			}
			return run.visit(ctx, node, value)
		}
		if node.Kind == protocol.WorkflowNodeKindReadMaterial {
			entry := compose.InvokableLambda(func(ctx context.Context, _ struct{}) (nodeOutput, error) {
				return visit(ctx, emptyMaterial())
			})
			nodes[node.NodeId] = graph.AddLambdaNode(graphKey(node.NodeId), entry).AddInput(compose.START)
			continue
		}
		binding := boundInputs[node.NodeId]
		lambda := compose.InvokableLambda(func(ctx context.Context, input nodeOutput) (nodeOutput, error) {
			if input.Source != binding.FromNode || input.Field != string(binding.ToField) {
				return nodeOutput{}, errUnconfirmed
			}
			return visit(ctx, input.Value)
		})
		// Bindings can come from a dominating ancestor. Only edges choose control.
		nodes[node.NodeId] = graph.AddLambdaNode(graphKey(node.NodeId), lambda).
			AddInputWithOptions(graphKey(binding.FromNode), nil, compose.WithNoDirectDependency())
	}
	routes := make(map[protocol.WorkflowNodeId][]protocol.WorkflowEdge)
	for _, edge := range def.Edges {
		if edge.Route != nil {
			routes[edge.From] = append(routes[edge.From], edge)
		} else {
			nodes[edge.To].AddDependency(graphKey(edge.From))
		}
	}
	for _, node := range def.Nodes {
		switch node.Kind {
		case protocol.WorkflowNodeKindCondition:
			run.branch(graph, node, routes[node.NodeId])
		case protocol.WorkflowNodeKindFinishMissing, protocol.WorkflowNodeKindFinishReady:
			graph.End().AddDependency(graphKey(node.NodeId))
		}
	}
	return graph
}

func (run *invocation) active(ctx context.Context) error {
	if err := run.caller.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

func (run *invocation) visit(ctx context.Context, node protocol.WorkflowNode, input protocol.WorkflowNodeValue) (nodeOutput, error) {
	if err := run.active(ctx); err != nil {
		return nodeOutput{}, err
	}
	if !accepts(node.Kind, input) {
		return nodeOutput{}, errUnconfirmed
	}
	input, _, err := checkedCopy(input)
	if err != nil {
		return nodeOutput{}, err
	}
	terminal := node.Kind == protocol.WorkflowNodeKindFinishReady || node.Kind == protocol.WorkflowNodeKindFinishMissing
	if terminal && !run.completed.CompareAndSwap(false, true) {
		return nodeOutput{}, errUnconfirmed
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(protocol.WorkflowNodeMilliseconds)*time.Millisecond)
	defer cancel()
	output, err := run.port.CallNode(callCtx, node, input)
	if err != nil {
		return nodeOutput{}, err
	}
	if err := run.active(callCtx); err != nil {
		return nodeOutput{}, err
	}
	output, size, err := checkedCopy(output)
	if err != nil {
		return nodeOutput{}, err
	}
	field, valid := outputField(node.Kind, input, output)
	if !valid || run.bytes.Add(int64(size)) > int64(protocol.WorkflowRunContentMaxBytes) {
		return nodeOutput{}, errUnconfirmed
	}
	if terminal {
		return nodeOutput{}, nil
	}
	return nodeOutput{Source: node.NodeId, Field: field, Value: output}, nil
}

func (run *invocation) branch(graph *compose.Workflow[struct{}, struct{}], node protocol.WorkflowNode, routes []protocol.WorkflowEdge) {
	targets := make(map[protocol.WorkflowRoute]string, len(routes))
	destinations := make(map[string]bool, len(routes))
	for _, edge := range routes {
		destination := graphKey(edge.To)
		targets[protocol.WorkflowRoute(*edge.Route)] = destination
		destinations[destination] = true
	}
	choose := func(ctx context.Context, output nodeOutput) (string, error) {
		if err := run.active(ctx); err != nil {
			return "", err
		}
		value := output.Value
		destination, ok := targets[value.Route]
		if !ok || output.Source != node.NodeId || output.Field != "checked" || !accepts(node.Kind, value) {
			return "", errUnconfirmed
		}
		value, _, err := checkedCopy(value)
		if err != nil {
			return "", err
		}
		routeCtx, cancel := context.WithTimeout(ctx, time.Duration(protocol.WorkflowNodeMilliseconds)*time.Millisecond)
		defer cancel()
		if err := run.port.ConfirmRoute(routeCtx, node, value, value.Route); err != nil {
			return "", err
		}
		if err := run.active(routeCtx); err != nil {
			return "", err
		}
		return destination, nil
	}
	graph.AddBranch(graphKey(node.NodeId), compose.NewGraphBranch(choose, destinations))
}

func emptyMaterial() protocol.WorkflowNodeValue {
	return protocol.WorkflowNodeValue{
		Material: protocol.WorkflowMaterialInput{Facts: protocol.WorkflowFactsField{Values: []string{}}},
		Missing:  []protocol.WorkflowMissingField{},
		Route:    protocol.WorkflowRouteUnchecked,
	}
}

func checkedCopy(value protocol.WorkflowNodeValue) (protocol.WorkflowNodeValue, int, error) {
	var result protocol.WorkflowNodeValue
	if err := workflow.ValidateNodeValue(value); err != nil {
		return result, 0, err
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) > protocol.WorkflowNodeOutputMaxBytes {
		return result, 0, errUnconfirmed
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return result, 0, err
	}
	return result, len(data), nil
}
