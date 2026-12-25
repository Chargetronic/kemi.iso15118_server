// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

//go:build !windows

package metrics

import "syscall"

// cpuSeconds: user + system CPU time of this process.
func cpuSeconds() float64 {
	var u syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &u) != nil {
		return 0
	}
	return float64(u.Utime.Sec+u.Stime.Sec) + float64(u.Utime.Usec+u.Stime.Usec)/1e6
}
