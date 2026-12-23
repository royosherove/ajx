//go:build !linux && !darwin

package util

import "net/netip"

func listeners(ip netip.Addr, _ int) ([]int, bool) { return nil, ip.IsValid() }
func ServerMarks(int) []string                     { return nil }
func processEnviron(int) string                    { return "" }
func processFolder(int) string                     { return "" }
func markedProcesses(string) []int                 { return nil }
func signalMarked([]int, string, bool) bool        { return false }
