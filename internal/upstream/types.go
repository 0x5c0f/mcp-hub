// Package upstream manages upstream MCP server instances, process reuse,
// lifecycles, circuit breaking, tool discovery and request dispatch.
package upstream

import (
	"errors"
)

const (
	StateUninitialized = "Uninitialized"
	StateInitializing  = "Initializing"
	StateReady         = "Ready"
	StateDegraded      = "Degraded"
	StateFailed        = "Failed"
	StateStopping      = "Stopping"
	StateStopped       = "Stopped"
)

var (
	// ErrUnavailable means the upstream cannot serve the request now.
	ErrUnavailable = errors.New("upstream unavailable")
	// ErrCircuitOpen means the circuit breaker is open.
	ErrCircuitOpen = errors.New("upstream circuit open")
	// ErrProcessLimit means max_processes reached and no idle instance could be evicted.
	ErrProcessLimit = errors.New("process limit exceeded")
	// ErrStopped means the instance is stopping/stopped.
	ErrStopped = errors.New("upstream stopped")
	// ErrProtocol wraps protocol level failures.
	ErrProtocol = errors.New("upstream protocol error")
)

type breakerState int

const (
	breakerClosed breakerState = iota
	breakerOpen
	breakerHalfOpen
)

func (s breakerState) String() string {
	switch s {
	case breakerOpen:
		return "open"
	case breakerHalfOpen:
		return "half_open"
	default:
		return "closed"
	}
}
