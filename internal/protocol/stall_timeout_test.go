// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package protocol

import (
	"testing"
	"time"
)

func TestSetBodyStallTimeout(t *testing.T) {
	old := BodyStallTimeout()
	t.Cleanup(func() { SetBodyStallTimeout(old) })

	SetBodyStallTimeout(150 * time.Millisecond)
	if got := BodyStallTimeout(); got != 150*time.Millisecond {
		t.Fatalf("BodyStallTimeout = %v, want 150ms", got)
	}
	SetBodyStallTimeout(0)
	if got := BodyStallTimeout(); got != defaultBodyStallTimeout {
		t.Fatalf("BodyStallTimeout after reset = %v, want %v", got, defaultBodyStallTimeout)
	}
	SetBodyStallTimeout(-5 * time.Second)
	if got := BodyStallTimeout(); got != defaultBodyStallTimeout {
		t.Fatalf("BodyStallTimeout after negative = %v, want %v", got, defaultBodyStallTimeout)
	}
}
