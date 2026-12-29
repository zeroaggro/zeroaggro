package engine

import "github.com/zeroaggro/zeroaggro/pkg/reconciler"

// SetScopeHooksForTest installs scope-lock hooks: onWait runs when a caller
// finds a scope locked, right before it blocks; onReconcile runs inside
// every reconcile round, under the scope lock. Either may be nil. Call it
// before the engine is used concurrently.
func (e *Engine) SetScopeHooksForTest(onWait, onReconcile func(reconciler.Scope)) {
	e.hooks.onWait, e.hooks.onReconcile = onWait, onReconcile
}

// SetVersionReadHookForTest installs a hook the fleet check calls right
// after it read a version source's open issues, before Evaluate and the
// reconcile (nil removes it). Call it before the engine is used
// concurrently.
func (e *Engine) SetVersionReadHookForTest(onRead func(reconciler.Scope)) {
	e.hooks.onVersionRead = onRead
}

// TakeWakeForTest reports whether a delivery wake-up is pending and
// consumes it. Use it only while the delivery loop is not running.
func (e *Engine) TakeWakeForTest() bool {
	select {
	case <-e.wake:
		return true
	default:
		return false
	}
}

// DisableCollectorLoopsForTest makes Start skip the collector loops (the
// startup steps still run), so a test drives every pass with CollectNow.
// Call it before Start.
func (e *Engine) DisableCollectorLoopsForTest() { e.noCollectorLoops = true }

// TakeFleetWakeForTest reports whether a fleet-loop wake-up is pending and
// consumes it. Use it only while the fleet loop is not running.
func (e *Engine) TakeFleetWakeForTest() bool {
	select {
	case <-e.fleetWake:
		return true
	default:
		return false
	}
}
