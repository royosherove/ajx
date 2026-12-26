//go:build !linux && !darwin

package util

import "net/netip"

func listeners(ip netip.Addr, _ int) ([]int, bool) { return nil, ip.IsValid() }
func ServerMarks(netip.Addr, int) []string         { return nil }
func markHolders(int, []string) []int              { return nil }
func processEnviron(int) string                    { return "" }
func processFolder(int) string                     { return "" }
func ProcessesIn(string) []int                     { return nil }
func markedProcesses(string) []int                 { return nil }
func signalMarked([]int, string, bool) bool        { return false }
