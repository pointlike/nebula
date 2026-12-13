package access

import (
	"slices"
	"strings"
	"testing"
)

func TestBindingGrants(t *testing.T) {
	f := newPolicyFixture(t)
	const alice, ci = "user:alice", "service:ci"
	const secret, resource = "secret:deploy", "resource:deploy"
	for _, name := range []string{alice, ci, Runner, Automation, "unknown"} {
		if f.Can(name, "use", secret) || f.Can(name, "use", resource) {
			t.Fatalf("implicit permission for %s", name)
		}
	}
	f.edit("team", Member{Team: "team:ops"})
	f.edit("add", Member{"team:ops", alice})
	f.edit("add", Member{"team:ops", ci})
	f.edit("add", Member{"team:ops", "user:bob"}) // disabled
	inherited := Grant{"team:ops", "use", secret}
	f.edit("grant", inherited)
	f.edit("grant", Grant{ci, "use", resource})
	f.edit("grant", Grant{Automation, "use", resource})
	_, grants := f.Effective(ci)
	if !slices.Contains(grants, inherited) || !f.Can(ci, "use", resource) || !f.Can(ci, "use", secret) ||
		!f.Can(alice, "use", secret) || f.Can(alice, "use", resource) || f.Can("user:bob", "use", secret) ||
		f.Can(Automation, "use", secret) || !f.Can(Automation, "use", resource) {
		t.Fatal("binding grants must follow membership, account status and exact kind")
	}
	for _, name := range []string{ci, alice, Automation} {
		if f.Agent(name, "use", "deploy", "deploy") || f.Agent(name, "view", "deploy", "deploy") ||
			f.Can(name, "view", "deploy") || f.Can(name, "view", secret) || f.Can(name, "use", "secret:Deploy") {
			t.Fatalf("binding grant expanded permissions for %s", name)
		}
	}
	snapshot := f.BindingUses(ci)
	delete(snapshot, secret)
	if !f.Can(ci, "use", secret) {
		t.Fatal("admission snapshot mutated the policy")
	}
	f.edit("grant", Grant{ci, "use", "agent:deploy"})
	f.edit("grant", Grant{ci, "use", "pool:deploy"})
	f.edit("revoke", inherited)
	if f.Can(ci, "use", secret) || f.Can(alice, "use", secret) || !f.Can(ci, "use", resource) {
		t.Fatal("agent or pool use restored a revoked logical grant")
	}
	f.edit("grant", Grant{"team:ops", "admin", "*"})
	for _, name := range []string{Admin, alice} {
		if !f.Can(name, "use", secret) || !f.Can(name, "use", resource) || f.BindingUses(name) != nil ||
			f.Can(name, "use", "secret:*") || f.Can(name, "use", "other:deploy") {
			t.Fatalf("incorrect administrator binding permissions for %s", name)
		}
	}
}

func TestInvalidBindingGrants(t *testing.T) {
	f := newPolicyFixture(t)
	for _, g := range []Grant{
		{"user:alice", "use", "secret:"}, {"user:alice", "use", "resource:*"},
		{"user:alice", "use", "secret:" + strings.Repeat("x", 65)},
		{"user:alice", "use", "resource:a/b"}, {"user:alice", "use", "secret:x:y"},
		{"user:alice", "view", "secret:x"}, {"service:ci", "manage", "resource:x"},
		{Runner, "use", "secret:x"}, {Automation, "admin", "resource:x"},
	} {
		if err := f.validateGrant(g); err == nil {
			t.Errorf("accepted %+v", g)
		}
	}
}
