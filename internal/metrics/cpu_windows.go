// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

//go:build windows

package metrics

import "syscall"

// cpuSeconds is the CPU time of the process (user + system), 0 on error.
func cpuSeconds() float64 {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0
	}
	var c, e, k, u syscall.Filetime
	if syscall.GetProcessTimes(h, &c, &e, &k, &u) != nil {
		return 0
	}
	// FILETIME counts 100 ns intervals
	ticks := func(f syscall.Filetime) int64 { return int64(f.HighDateTime)<<32 | int64(f.LowDateTime) }
	return float64(ticks(k)+ticks(u)) / 1e7
}
