package api_test

import "testing"

// An agent started with --slots N starts with concurrency N, so it actually
// runs N jobs at once without an extra trip to the UI.
func TestAgentSlotsBecomeConcurrency(t *testing.T) {
	h := newHarness(t, yml)
	var join struct{ Token string }
	h.do("POST", "/api/v1/join-tokens", h.admin, map[string]any{}, &join)
	for _, c := range []struct {
		name  string
		slots int
		want  int
	}{{"two", 2, 2}, {"none", 0, 1}, {"huge", 500, 64}} {
		if code := h.do("POST", "/agent/v1/register", "", map[string]any{"joinToken": join.Token, "name": c.name, "slots": c.slots}, nil); code/100 != 2 {
			t.Fatalf("register %s: %d", c.name, code)
		}
	}
	var list struct {
		Machines []struct {
			Name        string
			Concurrency int
		}
	}
	h.do("GET", "/api/v1/machines", h.admin, nil, &list)
	got := map[string]int{}
	for _, m := range list.Machines {
		got[m.Name] = m.Concurrency
	}
	if got["two"] != 2 || got["none"] != 1 || got["huge"] != 64 {
		t.Fatalf("concurrency = %v", got)
	}
}
