package cli

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	modulePrefix = "github.com/bonztm/agent-context-manager/"
	maxPanicPCs  = 64
)

// panicError describes a panic by the type of its value and the code location. It
// never holds the value: that can quote captured text.
type panicError struct {
	kind     string
	location string
}

func (e panicError) Error() string { return "panic (" + e.kind + ") at " + e.location }

// guard runs work and turns a panic into a panicError. Deferred calls of work run
// first, so an open transaction is rolled back and the database is closed.
func guard(work func() error) (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			err = newPanicError(cause)
		}
	}()
	return work()
}

// newPanicError must be called by the deferred function that recovered.
func newPanicError(cause any) panicError {
	pcs := make([]uintptr, maxPanicPCs)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	return panicError{kind: fmt.Sprintf("%T", cause), location: panicLocation(frames)}
}

// panicLocation names the innermost function of acm below the panic, or else the
// innermost function outside the runtime.
func panicLocation(frames *runtime.Frames) string {
	location, panicking := "unknown", false
	for {
		frame, more := frames.Next()
		switch {
		case frame.Function == "runtime.gopanic":
			panicking = true
		case !panicking || strings.HasPrefix(frame.Function, "runtime."):
		case strings.HasPrefix(frame.Function, modulePrefix):
			return place(frame)
		case location == "unknown":
			location = place(frame)
		}
		if !more {
			return location
		}
	}
}

func place(frame runtime.Frame) string {
	function := strings.TrimPrefix(frame.Function, modulePrefix)
	return fmt.Sprintf("%s (%s:%d)", function, filepath.Base(frame.File), frame.Line)
}
