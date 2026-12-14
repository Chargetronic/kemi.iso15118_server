// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package metrics

import "syscall"

// cpuSeconds: user + system CPU time of this process (100 ns units on Windows).
func cpuSeconds() float64 {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0
	}
	var c, e, k, u syscall.Filetime
	if syscall.GetProcessTimes(h, &c, &e, &k, &u) != nil {
		return 0
	}
	t := func(f syscall.Filetime) float64 {
		return float64(uint64(f.HighDateTime)<<32|uint64(f.LowDateTime)) / 1e7
	}
	return t(k) + t(u)
}
