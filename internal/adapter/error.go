package adapter

import (
	"errors"
	"fmt"
)

// AdapterError is Sorter's local mirror of Loom p115.AdapterError. The
// executor's error classification (string matching in classifyErrCode) and
// rollback semantics depend on Code/Uncertain surviving the trip over the
// link API JSON contract, so the shape and Error() format are kept identical
// to the p115 package this replaced.
type AdapterError struct {
	Code       string
	Uncertain  bool
	RemoteCode string
	Step       string
	Message    string // human-readable detail from the peer, kept for logs/journals
}

func (e *AdapterError) Error() string {
	if e.Step != "" && e.RemoteCode != "" {
		return fmt.Sprintf("%s (%s, remote=%s)", e.Code, e.Step, e.RemoteCode)
	}
	if e.RemoteCode != "" {
		return fmt.Sprintf("%s (remote=%s)", e.Code, e.RemoteCode)
	}
	if e.Step != "" {
		return fmt.Sprintf("%s (%s)", e.Code, e.Step)
	}
	return e.Code
}

// ErrCooldownActive mirrors Loom's gateway cooldown sentinel for callers that
// historically matched it with errors.Is.
var ErrCooldownActive = errors.New("p115 gateway in risk-control cooldown")

// IsFatalRiskError reports whether err indicates an active 115 risk-control
// circuit, auth challenge, rate limit, or budget exhaustion where callers
// MUST immediately break out of batch loops. Logic mirrors the former
// p115.IsFatalRiskError, plus the REMOTE_COOLDOWN code Loom's link API uses
// for snapped gateway cooldowns.
func IsFatalRiskError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrCooldownActive) {
		return true
	}
	var aErr *AdapterError
	if errors.As(err, &aErr) {
		switch aErr.Code {
		case "REMOTE_CIRCUIT_OPEN", "AUTH_OR_CHALLENGE_REQUIRED", "REMOTE_RATE_LIMIT", "REQUEST_BUDGET_EXCEEDED", "REMOTE_COOLDOWN":
			return true
		}
	}
	return false
}
