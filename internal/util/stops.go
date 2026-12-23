package util

import (
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// StopSignals are the signals that stop ajx. A hang-up that was ignored when
// ajx started (nohup) stays ignored: asking for it would switch it on again.
var StopSignals = func() []os.Signal {
	out := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		out = append(out, syscall.SIGHUP)
	}
	return out
}()

var firstStop atomic.Int32

// A shell that ignored SIGINT itself hands that on; ajx answers it all the
// same, but cannot end by it.
var intIgnored = signal.Ignored(syscall.SIGINT)

// NoteStop keeps the first signal that stopped ajx, for Exit.
func NoteStop(sig os.Signal) {
	if s, ok := sig.(syscall.Signal); ok {
		firstStop.CompareAndSwap(0, int32(s))
	}
}

// Exit ends ajx. After a Ctrl-C at a terminal (code 130) it ends by the signal
// itself: a shell goes on with its loop, or with what follows a ";", when a
// program only exits with 130. The shell sees 130 either way. Without a
// terminal, in CI say, it is always the plain code.
func Exit(code int) {
	if code == 130 && firstStop.Load() == int32(syscall.SIGINT) && os.Getpid() != 1 && !intIgnored && atTerminal() {
		signal.Reset(syscall.SIGINT)
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		time.Sleep(time.Second) // it comes to another thread
	}
	os.Exit(code)
}

// atTerminal: ajx runs in the foreground of a terminal, where Ctrl-C reaches it.
func atTerminal() bool {
	tty, err := os.OpenFile("/dev/tty", os.O_RDONLY|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer tty.Close()
	var group int32
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, tty.Fd(), syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&group)))
	return errno == 0 && int(group) == syscall.Getpgrp()
}
