// SPDX-License-Identifier: Apache-2.0
// Copyright Contributors to the project. See NOTICE.

package main

// One Kemi process serves the home: it is always the leader and owns every
// device. Imatra's coordinator (several engine instances, leader lease and
// device ownership in Valkey) is not needed; the calls stay, so the code
// taken from Imatra reads the same.

import (
	"os"
)

type coordinator struct{ id string }

func newCoordinator(_ *engine) *coordinator {
	host, _ := os.Hostname()
	return &coordinator{id: host}
}

func (c *coordinator) isLeader() bool   { return true }
func (c *coordinator) owns(string) bool { return true }
func (c *coordinator) leave()           {}
