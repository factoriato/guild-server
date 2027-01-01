package auth

import (
	"testing"
	"time"
)

// The full matrix from TECH_SPEC §4.2 (console-billing.html). Each row is
// [development, production] for owner, admin, developer, viewer.
func TestPermissionMatrix(t *testing.T) {
	type cell = [2]bool
	all, none, devOnly := cell{true, true}, cell{false, false}, cell{true, false}
	want := map[Action][4]cell{
		ActRead:          {all, all, all, all},
		ActExportPlayers: {all, all, all, none},
		ActEditData:      {all, all, devOnly, none},
		ActEditDraft:     {all, all, all, none},
		ActPublish:       {all, all, devOnly, none},
		ActPlayerAdmin:   {all, all, devOnly, none},
		ActPublicKeys:    {all, all, devOnly, none},
		ActServerKeys:    {all, all, none, none},
		ActToggleModules: {all, all, devOnly, none},
		ActManageGame:    {all, all, none, none},
		ActManageMembers: {all, all, none, none},
		ActManageOrg:     {all, none, none, none},
	}
	if len(want) != len(AllActions) {
		t.Fatalf("matrix covers %d actions, AllActions has %d", len(want), len(AllActions))
	}
	roles := []Role{Owner, Admin, Developer, Viewer}
	for action, row := range want {
		for i, role := range roles {
			for j, env := range []EnvKind{Development, Production} {
				if got := Can(role, action, env); got != row[i][j] {
					t.Errorf("Can(%s, %s, %s) = %v, want %v", role, action, env, got, row[i][j])
				}
			}
		}
	}
}

func TestDeveloperCantPublishToProductionOrCreateServerKeys(t *testing.T) {
	if Can(Developer, ActPublish, Production) {
		t.Error("Developer must not publish to Production")
	}
	if Can(Developer, ActServerKeys, Development) || Can(Developer, ActServerKeys, Production) {
		t.Error("Developer must not create server keys")
	}
}

func TestViewerIsReadOnly(t *testing.T) {
	for _, a := range AllActions {
		if a == ActRead {
			continue
		}
		for _, env := range []EnvKind{Development, Production, NoEnv} {
			if Can(Viewer, a, env) {
				t.Errorf("Viewer can %s in %q", a, env)
			}
		}
	}
}

func TestUnknownDenied(t *testing.T) {
	if Can("superuser", ActRead, Production) || Can(Owner, "launch_missiles", Production) {
		t.Fatal("unknown roles and actions must be denied")
	}
}

func TestCanAssign(t *testing.T) {
	cases := []struct {
		actor, current, target Role
		want                   bool
	}{
		{Owner, Viewer, Admin, true},
		{Admin, Viewer, Developer, true},
		{Admin, Developer, Admin, true},
		{Admin, Owner, Viewer, false}, // can't demote the Owner
		{Owner, Admin, Owner, false},  // ownership moves only by transfer
		{Developer, Viewer, Developer, false},
		{Viewer, Viewer, Viewer, false},
		{Owner, Viewer, "root", false},
	}
	for _, c := range cases {
		if got := CanAssign(c.actor, c.current, c.target); got != c.want {
			t.Errorf("CanAssign(%s, %s → %s) = %v, want %v", c.actor, c.current, c.target, got, c.want)
		}
	}
}

func TestPasswordRoundTrip(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := VerifyPassword(h, "correct horse battery"); !ok {
		t.Fatal("password should verify")
	}
	if ok, _ := VerifyPassword(h, "wrong horse battery"); ok {
		t.Fatal("wrong password verified")
	}
	if _, err := HashPassword("short"); err != ErrWeakPassword {
		t.Fatalf("want ErrWeakPassword, got %v", err)
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Fatal("hashes must be salted")
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := NewLimiter(3, time.Minute)
	l.now = func() time.Time { return now }
	for i := range 3 {
		if !l.Allow("ip:1") {
			t.Fatalf("attempt %d should pass", i+1)
		}
	}
	if l.Allow("ip:1") {
		t.Fatal("4th attempt in a minute must be limited")
	}
	if !l.Allow("ip:2") {
		t.Fatal("other keys are independent")
	}
	now = now.Add(21 * time.Second) // one token refilled (3 per minute)
	if !l.Allow("ip:1") {
		t.Fatal("token should have refilled")
	}
}
