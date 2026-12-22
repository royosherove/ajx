//go:build !linux

package util

func becomeSubreaper() bool { return false }

func uncollected(int) bool { return false } // only used with a subreaper
