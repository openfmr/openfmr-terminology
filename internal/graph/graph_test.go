package graph

import (
	"errors"
	"math/rand/v2"
	"testing"
)

// slow walks up from one code, which is simple enough to trust.
func slow(n int, edges []Edge, from int32) map[int32]bool {
	up := map[int32][]int32{}
	for _, e := range edges {
		up[e.Child] = append(up[e.Child], e.Parent)
	}
	found, todo := map[int32]bool{}, []int32{from}
	for len(todo) > 0 {
		c := todo[0]
		todo = todo[1:]
		for _, p := range up[c] {
			if !found[p] {
				found[p] = true
				todo = append(todo, p)
			}
		}
	}
	delete(found, from)
	return found
}

func TestClosureMatchesSlowCalculation(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	circles := 0
	for round := range 3000 {
		n := 1 + r.IntN(30)
		var edges []Edge
		for range r.IntN(2 * n) {
			a, b := int32(r.IntN(n)), int32(r.IntN(n))
			if round%2 == 0 && a < b { // no circles in half of them
				a, b = b, a
			}
			edges = append(edges, Edge{a, b})
		}
		c, err := New(n, edges, nil)
		if err != nil {
			t.Fatal(err)
		}
		circles += len(c.Circles())
		pairs := 0
		for code := range int32(n) {
			want, got := slow(n, edges, code), map[int32]bool{}
			c.Above(code, func(a int32) bool {
				if got[a] {
					t.Fatalf("%v: %d is above %d twice", edges, a, code)
				}
				got[a] = true
				return true
			})
			pairs += len(got)
			if len(got) != len(want) {
				t.Fatalf("%v: above %d are %v, not %v", edges, code, want, got)
			}
			for a := range want {
				if !got[a] {
					t.Fatalf("%v: %d is above %d", edges, a, code)
				}
			}
		}
		if pairs != c.Pairs() {
			t.Fatalf("%d pairs, but it says %d", pairs, c.Pairs())
		}
	}
	if circles == 0 {
		t.Fatal("no circle was tested")
	}
}

func TestLimits(t *testing.T) {
	old := MaxPairs
	defer func() { MaxPairs = old }()
	MaxPairs = 1000
	var chain []Edge
	for i := range int32(100) {
		chain = append(chain, Edge{i, i + 1})
	}
	if _, err := New(101, chain, nil); !errors.Is(err, ErrTooManyPairs) {
		t.Fatal(err)
	}
	MaxPairs = old
	// Deep, but no recursion.
	chain = nil
	for i := range int32(10000) {
		chain = append(chain, Edge{i, i + 1})
	}
	if c, err := New(10001, chain, nil); err != nil || c.Pairs() != 10001*10000/2 {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	if _, err := New(10001, chain, func(int) error { return stop }); err != stop {
		t.Fatal(err)
	}
}
