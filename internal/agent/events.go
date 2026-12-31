package agent

// Normalized event kinds shared by every kernel adapter and the service.
//
// Adapters translate their transport payloads (OpenCode's SSE events, Claude
// Code's stream-json lines) into these values so the service never depends on
// a concrete adapter's event vocabulary.
const (
	EventTextDelta   = "text.delta"
	EventText        = "text"
	EventToolCalled  = "tool.called"
	EventToolSuccess = "tool.success"
	EventToolFailed  = "tool.failed"
	EventPermission  = "permission.asked"
	EventIdle        = "session.idle"
	EventStatus      = "session.status"
	EventRunError    = "session.error"
	EventInterrupted = "session.interrupted"
	EventQuestion    = "question.asked"
	EventStepFailed  = "step.failed"
	EventPrompted    = "session.prompted"
	// EventSteerDelivered reports that the kernel delivered a steered message
	// into the active execution. Normal prompts may also produce it; the
	// service only consumes it when a steer is awaiting acknowledgement.
	EventSteerDelivered = "session.steer.delivered"
	EventMessageDone    = "message.done"
	EventUsage          = "session.usage"
	EventStepUsage      = "step.usage"
	EventSessionReady   = "session.ready"

	// Compaction is an asynchronous kernel execution of its own. The service
	// uses these to keep prompts out while the history is being summarized
	// and to report the result back to the chat.
	EventCompactionStarted = "compaction.started"
	EventCompactionEnded   = "compaction.ended"
	EventCompactionFailed  = "compaction.failed"
)
