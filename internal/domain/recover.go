package domain

import (
	"log"
	"runtime/debug"
)

// RecoverPanic logs a recovered panic value with its stack trace.
func RecoverPanic(label string, recovered any) {
	if recovered == nil {
		return
	}
	log.Printf("ERROR [PANIC] %s: %v\n%s", label, recovered, debug.Stack())
}

// RunSafe executes fn and recovers any panic, logging the stack trace.
func RunSafe(label string, fn func()) {
	defer func() {
		RecoverPanic(label, recover())
	}()
	fn()
}

// GoSafe runs fn in a new goroutine with panic recovery and stack logging.
func GoSafe(label string, fn func()) {
	go RunSafe(label, fn)
}
