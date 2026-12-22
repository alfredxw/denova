package engine

import (
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
)

type compactionHealthState struct {
	// OperationID scopes the consecutive-failure count to one Agent run.
	// Legacy durable records lack it and fall back to the candidate fingerprint.
	OperationID         string `json:"operation_id,omitempty"`
	Fingerprint         string `json:"fingerprint"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	FailureCode         string `json:"failure_code,omitempty"`
}

func (health compactionHealthState) matchesAttempt(operationID, fingerprint string) bool {
	if health.OperationID == "" {
		return health.Fingerprint == fingerprint
	}
	return health.OperationID == operationID
}

func normalizedAutomaticCompactionFailureLimit(policy agentexecution.ExecutionPolicy) int {
	if policy.MaxAutomaticCompactionFailures > 0 {
		return policy.MaxAutomaticCompactionFailures
	}
	return agenthistory.DefaultMaxAutomaticCompactionFailures
}
