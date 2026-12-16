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
// When goos.Idle and goos.Wake are both set, idleWait or idlePark run: one M
// waits with its P for timers and signals, and every other idle M gives back
// its P and parks, as on other GOOS values (see idlePark). Otherwise the M
// keeps its P and waits in goos.Idle, if set.
//
//go:yeswritebarrierrec
func beforeIdle(now, pollUntil int64) (gp *g, otherReady bool) {
	if gp = sigReady(); gp != nil {
		return gp, false
	}

	if goos.Idle != nil && goos.Wake != nil {
		return idleWait(now, pollUntil)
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

// idleWaiter is the procid + 1 of the M that waits in idleWait with its P,
// or 0. It changes only under sched.lock.
var idleWaiter atomic.Uint64

// idleBreak is 1 while a wake of the waiter (netpollBreak) is pending.
var idleBreak atomic.Uint32

// idleWait runs when goos.Idle and goos.Wake are both set. On GOOS=tamago,
// each M has its own hardware thread (or process thread), and there are no
// more Ms than Ps, so newm can start no M beyond them. Every M without a P
// must therefore be in the list of idle Ms (sched.midle), where startm finds
// it.
//
// If another M already waits, this M gives back its P and parks (idlePark).
// Otherwise it becomes the waiter: it keeps its P and waits in goos.Idle
// until the earliest timer of all Ps, a signal (sigReady) or a wake. While it
// waits, it is the network poller of wakeNetPoller (sched.lastpoll is 0 and
// sched.pollUntil is its deadline), so that a new earlier timer wakes it
// through netpollBreak.
//
// The stop of the world wakes the waiter with stopWake, as it holds a P.
//
// goos.Wake(id) must keep a wake that comes before the M with this id calls
// goos.Idle, so that this goos.Idle returns at once. Otherwise a
// netpollBreak between the unlock and goos.Idle below is lost, and the
// waiter sleeps past a new earlier timer.
//
// When the waiter leaves goos.Idle, it becomes a spinning M, as an M that
// leaves netpoll in findRunnable does (wasSpinning). If it then finds work,
// schedule ends the spinning with wakep, which starts a parked M with an
// idle P. That M takes over the wait for the timers of the idle Ps, so that
// these timers keep a waiter while this M runs work.
//
// Limit: wakep and startm reach only parked Ms, whose Ps are idle. The
// waiter keeps its P, so a goroutine that a busy P makes runnable while no
// P is idle waits for that P or for the next wake of the waiter, as it
// does when every M keeps its P.
//
//go:yeswritebarrierrec
func idleWait(now, pollUntil int64) (*g, bool) {
	mp := getg().m
	pp := mp.p.ptr()

	// As in findRunnable: end spinning first, then check the queues and
	// the idle GC work again, so that work that was submitted while this M
	// was spinning is not lost. wakep and gcController.enlistWorker start
	// no M while an M spins.
	if mp.spinning {
		mp.spinning = false

		if sched.nmspinning.Add(-1) < 0 {
			throw("beforeIdle: negative nmspinning")
		}

		for _, p2 := range allp {
			if !runqempty(p2) {
				mp.becomeSpinning()
				return nil, true
			}
		}

		// As checkIdleGCNoP, for the P of this M. findRunnable runs
		// the worker. An empty pool of workers means that gcMarkDone
		// runs, which needs no idle worker.
		if atomic.Load(&gcBlackenEnabled) != 0 && gcController.needIdleMarkWorker() &&
			gcShouldScheduleWorker(pp) && !gcBgMarkWorkerPool.empty() {
			mp.becomeSpinning()
			return nil, true
		}
	}

	lock(&sched.lock)

	if sched.gcwaiting.Load() || pp.runSafePointFn != 0 || !sched.runq.empty() || !runqempty(pp) {
		unlock(&sched.lock)
		return nil, true
	}

	if sched.needspinning.Load() == 1 {
		// as in findRunnable, see pidlegetSpinning
		mp.becomeSpinning()
		unlock(&sched.lock)
		return nil, true
	}

	if idleWaiter.Load() != 0 {
		idlePark(mp, pp, now)
		return nil, true
	}

	until := checkTimersNoP(allp, timerpMask, pollUntil)

	idleWaiter.Store(mp.procid + 1)
	idleBreak.Store(0)
	sched.pollUntil.Store(until)
	sched.lastpoll.Store(0)
	unlock(&sched.lock)

	goos.Idle(until)

	lock(&sched.lock)
	idleWaiter.Store(0)
	sched.pollUntil.Store(0)
	sched.lastpoll.Store(nanotime())
	unlock(&sched.lock)

	if now > 0 {
		sched.idleTime.Add(nanotime() - now)
	}

	if gp := sigReady(); gp != nil {
		// This M leaves to run gp: a parked M takes over the wait.
		wakep()
		return gp, false
	}

	// See the comment of idleWait: work found ends the spinning with
	// wakep, no work found ends it in the next idleWait.
	mp.becomeSpinning()

	return nil, true
}

// idlePark gives back the P of mp and parks mp, as stopm after findRunnable
// does, with one difference: the P goes to the idle list and mp to
// sched.midle under one hold of sched.lock, which the caller holds. So no
// startm can take the P while mp is not yet in sched.midle, and startm never
// needs a new M for it. It returns when startm hands mp a P.
//
//go:yeswritebarrierrec
func idlePark(mp *m, pp *p, now int64) {
	when := pp.timers.wakeTime()

	if releasep() != pp {
		throw("beforeIdle: wrong p")
	}

	pidleput(pp, now)
	mput(mp)
	unlock(&sched.lock)

	// The waiter waits for the timers of all Ps: wake it if this P has an
	// earlier timer (see idleWait).
	if when != 0 {
		wakeNetPoller(when)
	}

	mPark()
	acquirep(mp.nextp.ptr())
	mp.nextp = 0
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
