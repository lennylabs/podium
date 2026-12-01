package scim

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// Spec: §6.3.1 — a PATCH that adds or replaces members runs while the store
// holds the directory, so it must take time linear in its size. Before the
// fix each added id was checked with a scan of the member list, and adding
// 50,000 members to a group of 50,000 took about 9.5s under the lock; with a
// set it takes about 60ms, or 0.7s under -race. The 4s bound passes a slow
// -race run of the linear code and fails the quadratic one.
func TestApplyMembersOp_LargeAddIsLinear(t *testing.T) {
	t.Parallel()
	const n = 50000
	existing := make([]string, n)
	values := make([]scimGroupMember, 0, n+n/10)
	for i := range n {
		existing[i] = fmt.Sprintf("u-old-%d", i)
		values = append(values, scimGroupMember{Value: fmt.Sprintf("u-new-%d", i)})
	}
	for i := range n / 10 {
		values = append(values, scimGroupMember{Value: fmt.Sprintf("u-new-%d", i)}) // repeats
	}
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	g, err := applyMembersOp(Group{MemberIDs: existing}, patchOperation{Op: "add", Value: raw})
	took := time.Since(start)
	t.Logf("add of %d members to %d took %v", n, n, took)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if len(g.MemberIDs) != 2*n {
		t.Fatalf("members = %d, want %d", len(g.MemberIDs), 2*n)
	}
	if took > 4*time.Second {
		t.Fatalf("adding %d members to a group of %d took %v, want a linear-time add", n, n, took)
	}
	start = time.Now()
	g, err = applyMembersOp(g, patchOperation{Op: "replace", Value: raw})
	if err != nil || len(g.MemberIDs) != n {
		t.Fatalf("replace: %d members, %v; want %d", len(g.MemberIDs), err, n)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("replacing with %d members took %v, want a linear-time replace", n, took)
	}
}
