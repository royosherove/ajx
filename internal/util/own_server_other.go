//go:build !linux && !darwin

package util

func anyPort() (int, int)       { return 49152, 65535 }
func tcpListeners() []aListener { return nil }
