package opencode

// Kernel event names. OpenCode 1.x emits message.part.* plus session.next.*;
// 2.x keeps both and adds the permission.v2 family. The adapter accepts all of
// them and normalizes to the small set below.
const (
	EventTextDelta    = "text.delta"
	EventText         = "text"
	EventToolCalled   = "tool.called"
	EventToolSuccess  = "tool.success"
	EventToolFailed   = "tool.failed"
	EventPermission   = "permission.asked"
	EventIdle         = "session.idle"
	EventStatus       = "session.status"
	EventRunError     = "session.error"
	EventInterrupted  = "session.interrupted"
	EventQuestion     = "question.asked"
	EventStepFailed   = "step.failed"
	EventPrompted     = "session.prompted"
	EventMessageDone  = "message.done"
	EventUsage        = "session.usage"
	EventStepUsage    = "step.usage"
	EventSessionReady = "session.ready"

	// Compaction is an asynchronous kernel execution of its own. The service
	// uses these to keep prompts out while the history is being summarized
	// and to report the result back to the chat.
	EventCompactionStarted = "compaction.started"
	EventCompactionEnded   = "compaction.ended"
	EventCompactionFailed  = "compaction.failed"
)
