// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tamago

package runtime

import "runtime/goos"

// GOOS=tamago has no file descriptors to poll, so netpoll never blocks, as on
// js/wasm. The waiter of idleWait (idle_tamago.go) stands in for the network
// poller: netpollBreak wakes it, so that it waits for a new earlier timer.

func netpollinit() {
}

func netpollIsPollDescriptor(fd uintptr) bool {
	return false
}

func netpollopen(fd uintptr, pd *pollDesc) int32 {
	return 0
}

func netpollclose(fd uintptr) int32 {
	return 0
}

func netpollarm(pd *pollDesc, mode int) {
}

// netpollBreak wakes the M that waits in idleWait. A wake that is already
// pending makes no second one.
func netpollBreak() {
	if goos.Wake == nil || !idleBreak.CompareAndSwap(0, 1) {
		return
	}

	if id := idleWaiter.Load(); id != 0 {
		goos.Wake(id - 1)
	}
}

func netpoll(delay int64) (gList, int32) {
	return gList{}, 0
}
