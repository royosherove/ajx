package util

import (
	"syscall"
	"time"
)

func changeTime(st *syscall.Stat_t) time.Time { return time.Unix(0, st.Ctimespec.Nano()) }
