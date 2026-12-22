package balancer

import (
	"strings"
	"testing"

	"github.com/VyankateshRohokale/loadweir/internal/pool"
)

// pickIDs makes n picks and joins the server IDs, for example "abcab".
func pickIDs(p pool.Picker, s []*pool.Server, n int) string {
	var b strings.Builder
	for range n {
		b.WriteString(p.Pick(s, nil).ID)
	}
	return b.String()
}

func TestNew(t *testing.T) {
	for _, name := range []string{NameRoundRobin, NameLeastConnections, NameWeightedRoundRobin} {
		if p, err := New(name); err != nil || p == nil {
			t.Errorf("New(%q) = %v, %v", name, p, err)
		}
	}
	if _, err := New("magic"); err == nil {
		t.Error("an unknown name was accepted")
	}
}

func TestEveryAlgorithmSkipsTriedServers(t *testing.T) {
	for _, name := range []string{NameRoundRobin, NameLeastConnections, NameWeightedRoundRobin} {
		p, err := New(name)
		if err != nil {
			t.Fatal(err)
		}
		s := servers("a", "b", "c")
		for range 10 {
			if got := p.Pick(s, s[:2]); got != s[2] {
				t.Errorf("%s picked %v, want c", name, got)
			}
		}
		if got := p.Pick(s, s); got != nil {
			t.Errorf("%s picked %s although all were tried", name, got.ID)
		}
		if got := p.Pick(nil, nil); got != nil {
			t.Errorf("%s picked %s from an empty list", name, got.ID)
		}
	}
}

// A retry must move the rotation on. It once sent the next request straight
// back to the server that had just failed.
func TestRoundRobinKeepsItsPlaceAfterARetry(t *testing.T) {
	rr, s := &RoundRobin{}, servers("a", "b", "c")
	pickIDs(rr, s, 2) // a, then b, which fails
	if got := rr.Pick(s, s[1:2]).ID; got != "c" {
		t.Errorf("retry went to %s, want c", got)
	}
	if got := pickIDs(rr, s, 3); got != "abc" {
		t.Errorf("next requests went to %s, want abc", got)
	}
}

func TestLeastConnectionsPicksLeastBusy(t *testing.T) {
	p := healthyPool(&LeastConnections{}, servers("a", "b", "c"))
	releases := map[string]func(){}
	for range 3 { // all idle, so ties must spread over all three
		s, release, _ := p.Acquire()
		releases[s.ID] = release
	}
	if len(releases) != 3 {
		t.Fatalf("three requests went to %d servers, want 3", len(releases))
	}

	releases["b"]()
	if s, _, _ := p.Acquire(); s.ID != "b" {
		t.Errorf("picked %s, want b, the only idle server", s.ID)
	}
}

func TestLeastConnectionsRotatesTies(t *testing.T) {
	if got := pickIDs(&LeastConnections{}, servers("a", "b", "c"), 6); got != "abcabc" {
		t.Errorf("got %s, want abcabc", got)
	}
}

func TestLeastConnectionsSurvivesShrinkingList(t *testing.T) {
	lc, s := &LeastConnections{}, servers("a", "b", "c")
	pickIDs(lc, s, 3)
	if got := pickIDs(lc, s[:1], 1); got != "a" {
		t.Errorf("got %s, want a", got)
	}
}

func TestWeightedRoundRobinIsSmooth(t *testing.T) {
	s := servers("a", "b", "c")
	s[0].Weight = 5
	if got := pickIDs(&WeightedRoundRobin{}, s, 14); got != "aabacaaaabacaa" {
		t.Errorf("got %s, want aabacaa twice", got)
	}
}

func TestWeightedRoundRobinWithEqualWeightsIsRoundRobin(t *testing.T) {
	if got := pickIDs(&WeightedRoundRobin{}, servers("a", "b", "c"), 6); got != "abcabc" {
		t.Errorf("got %s, want abcabc", got)
	}
}

func TestWeightedRoundRobinForgetsRemovedServers(t *testing.T) {
	w, s := &WeightedRoundRobin{}, servers("a", "b", "c")
	pickIDs(w, s, 4)
	// b was still owed a turn when c left, so it gets one extra, once.
	if got := strings.Count(pickIDs(w, s[:2], 100), "a"); got != 49 {
		t.Errorf("a got %d of 100 picks, want 49", got)
	}
	if got := strings.Count(pickIDs(w, s[:2], 100), "a"); got != 50 {
		t.Errorf("a got %d of the next 100 picks, want 50", got)
	}
	if len(w.credit) != 2 {
		t.Errorf("still tracking %d servers, want 2", len(w.credit))
	}
}
