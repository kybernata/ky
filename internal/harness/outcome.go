package harness

// ToolOutcome is structured evidence for one dispatched call, stored after its
// result message. Records predating it have no trustworthy outcome and must be
// presented as unknown rather than inferred from result text.
type ToolOutcome struct {
	CallID  string `json:"tool_call_id"`
	Outcome string `json:"outcome"`
}
