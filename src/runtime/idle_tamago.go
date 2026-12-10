// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tamago

package runtime

import (
	"internal/runtime/atomic"
	"runtime/goos"
)

// beforeIdle gets called by the scheduler if no goroutine is awake.
//
//go:yeswritebarrierrec
func beforeIdle(now, pollUntil int64) (gp *g, otherReady bool) {
	if gp = sigReady(); gp != nil {
		return gp, false
	}

	if goos.Idle != nil {
		goos.Idle(pollUntil)
	}

	if now > 0 {
		sched.idleTime.Add(nanotime() - now)
	}

	// always return otherReady to ensure that no M is ever dropped
	return nil, true
}

func checkTimeouts() {}

// stopWake wakes each M that runs no goroutine on its P while a stop of the
// world or a safe point request waits for the Ps. Such an M can wait in
// goos.Idle from beforeIdle while it holds its P, because beforeIdle never
// lets an M drop its P, and preemptone cannot reach an M without a
// goroutine. Without the wake, the stop of the world waits until goos.Idle
// returns by itself. stopTheWorldWithSema and forEachP wait in notetsleep
// of 100 µs, so semasleep calls stopWake about every 100 µs while they
// wait. A wake of an M that does not wait ends its next goos.Idle at once.
//
//go:nosplit
func stopWake() {
	if goos.Idle == nil || goos.Wake == nil {
		return
	}

	if !sched.gcwaiting.Load() && atomic.Loadint32(&sched.safePointWait) == 0 {
		return
	}

	me := getg().m

	for _, pp := range allp {
		if mp := pp.m.ptr(); mp != nil && mp != me && mp.curg == nil {
			goos.Wake(mp.procid)
		}
	}
}
