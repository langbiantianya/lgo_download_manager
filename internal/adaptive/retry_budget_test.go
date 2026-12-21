// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// Copyright (c) 2026 langbiantianya

package adaptive

import "testing"

func TestRetryBudgetWithBase(t *testing.T) {
	if got := RetryBudgetWithBase(20<<20, 0, 3); got != 3 {
		t.Fatalf("base 3 small file budget = %d, want 3", got)
	}
	if got := RetryBudgetWithBase(10<<30, 0, 3); got != 7 {
		t.Fatalf("base 3 large file budget = %d, want 7 (base+max extra 4)", got)
	}
	if got := RetryBudgetWithBase(20<<20, 1, 3); got != 1 {
		t.Fatalf("base 3 high fail rate budget = %d, want 1", got)
	}
	if got := RetryBudgetWithBase(20<<20, 0, 0); got != RetryBaseBudget {
		t.Fatalf("zero base budget = %d, want %d", got, RetryBaseBudget)
	}
	p := NewRetryPolicyWithBase(nil, "https://x.example/a.bin", 20<<20, 4, nil)
	if got := p.Budget(20 << 20); got != 4 {
		t.Fatalf("policy budget = %d, want 4", got)
	}
}
