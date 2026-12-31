package upstream

import (
	"testing"
	"time"
)

func TestBreakerStateTransitions(t *testing.T) {
	i := &Instance{mgr: &Manager{}, state: StateReady, stoppedCh: make(chan struct{})}
	i.spec = &instanceSpec{Label: "u", Transport: "stdio"}
	i.cooldown = 30 * time.Second
	// open after 5 failures
	for n := 0; n < 5; n++ {
		i.recordInfraFailureLocked()
	}
	if i.breaker != breakerOpen {
		t.Fatalf("expected open after 5 failures, got %v", i.breaker)
	}
	if err := i.beforeRequest(); err != ErrCircuitOpen {
		t.Fatalf("expected circuit open, got %v", err)
	}
	// force cooldown expiry -> half-open probe allowed once
	i.openUntil = time.Now().Add(-time.Second)
	if err := i.beforeRequest(); err != nil {
		t.Fatalf("half-open probe should be allowed: %v", err)
	}
	if i.breaker != breakerHalfOpen {
		t.Fatalf("breaker should be half-open")
	}
	if err := i.beforeRequest(); err != ErrCircuitOpen {
		t.Fatalf("second concurrent half-open probe must be rejected, got %v", err)
	}
	// failure in half-open reopens with doubled cooldown
	oldCooldown := i.cooldown
	i.recordInfraFailureLocked()
	if i.breaker != breakerOpen || i.cooldown <= oldCooldown {
		t.Fatalf("expected reopen with bigger cooldown: state=%v cd=%v old=%v", i.breaker, i.cooldown, oldCooldown)
	}
	// success closes
	i.openUntil = time.Now().Add(-time.Second)
	_ = i.beforeRequest()
	i.recordSuccessLocked()
	if i.breaker != breakerClosed {
		t.Fatalf("expected closed after success, got %v", i.breaker)
	}
	if err := i.beforeRequest(); err != nil {
		t.Fatalf("closed breaker should allow: %v", err)
	}
}

func TestHalfOpenProbeReleaseOnCancel(t *testing.T) {
	i := &Instance{mgr: &Manager{}, state: StateReady, stoppedCh: make(chan struct{})}
	i.spec = &instanceSpec{Label: "u", Transport: "stdio"}
	i.cooldown = 30 * time.Second
	for n := 0; n < 5; n++ {
		i.recordInfraFailureLocked()
	}
	i.openUntil = time.Now().Add(-time.Second)
	if err := i.beforeRequest(); err != nil {
		t.Fatalf("probe should be allowed: %v", err)
	}
	// A concurrent caller is rejected while the probe is in flight.
	if err := i.beforeRequest(); err != ErrCircuitOpen {
		t.Fatalf("expected concurrent probe rejected, got %v", err)
	}
	// Cancellation/timeout releases probe ownership so the next caller can retry.
	i.releaseProbe()
	if err := i.beforeRequest(); err != nil {
		t.Fatalf("probe should be reusable after release: %v", err)
	}
}

func TestReleaseSlotTokenDoesNotReleaseNewSession(t *testing.T) {
	m := &Manager{maxProcesses: 10}
	i := &Instance{mgr: m, state: StateReady, stoppedCh: make(chan struct{})}
	i.spec = &instanceSpec{Label: "u", Transport: "stdio"}
	i.hasProcSlot = true
	i.procSlotSeq = 2
	i.procSlot = 2
	// Simulate new session slot while old async cleanup still holds token 1.
	i.releaseSlotToken(1)
	if m.procCount != 0 || !i.hasProcSlot || i.procSlot != 2 {
		t.Fatalf("old token released new slot: count=%d has=%v token=%d", m.procCount, i.hasProcSlot, i.procSlot)
	}
	i.releaseSlotToken(2)
	if m.procCount != 0 || i.hasProcSlot {
		t.Fatalf("current token should release: count=%d has=%v", m.procCount, i.hasProcSlot)
	}
}
