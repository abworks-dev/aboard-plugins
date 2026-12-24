package engine

import (
	"reflect"

	"github.com/abworks-dev/aboard-host/pluginsdk/workflow/protocol"
)

func accepts(kind protocol.WorkflowNodeKind, value protocol.WorkflowNodeValue) bool {
	ready := value.Route == protocol.WorkflowRouteReady && len(value.Missing) == 0
	missing := value.Route == protocol.WorkflowRouteNeedsMaterial && len(value.Missing) != 0 && value.Content == ""
	switch kind {
	case protocol.WorkflowNodeKindReadMaterial, protocol.WorkflowNodeKindRequiredCheck:
		return value.Route == protocol.WorkflowRouteUnchecked && len(value.Missing) == 0 && value.Content == ""
	case protocol.WorkflowNodeKindCondition:
		return (ready || missing) && value.Content == ""
	case protocol.WorkflowNodeKindTemplate:
		return ready && value.Content == ""
	case protocol.WorkflowNodeKindFinishMissing:
		return missing
	case protocol.WorkflowNodeKindFinishReady:
		return ready
	default:
		return false
	}
}

func outputField(kind protocol.WorkflowNodeKind, input, output protocol.WorkflowNodeValue) (string, bool) {
	switch kind {
	case protocol.WorkflowNodeKindReadMaterial:
		return "material", accepts(protocol.WorkflowNodeKindReadMaterial, output)
	case protocol.WorkflowNodeKindRequiredCheck:
		return "checked", accepts(protocol.WorkflowNodeKindCondition, output)
	case protocol.WorkflowNodeKindCondition:
		// The confirmed condition may forward the value but cannot alter it.
		return "checked", reflect.DeepEqual(input, output)
	case protocol.WorkflowNodeKindTemplate:
		return "prepared", accepts(protocol.WorkflowNodeKindFinishReady, output)
	case protocol.WorkflowNodeKindFinishMissing, protocol.WorkflowNodeKindFinishReady:
		return "", accepts(kind, output)
	default:
		return "", false
	}
}
