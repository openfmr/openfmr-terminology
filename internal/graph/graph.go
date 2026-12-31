// Package graph works out what is under what in a code system.
package graph

import (
	"errors"
	"slices"
)

// MaxPairs protects the memory and the disk. SNOMED CT has about ten million pairs.
var MaxPairs = 150_000_000

// ErrTooManyPairs says that a code system is too deep and too large at once.
var ErrTooManyPairs = errors.New("too many codes are under too many others")

// Edge says that Parent is one step wider than Child.
type Edge struct{ Child, Parent int32 }

// Closure has all pairs of one code and another that is wider, over any number of steps.
type Closure struct {
	group   []int32   // of each code; codes in a circle share one
	members [][]int32 // of each group
	above   [][]int32 // the groups above each group
	pairs   int
}

// New works out the closure for the codes 0 to n-1. Codes in a circle are each above the other.
// It calls tick now and then, and stops if that returns an error.
func New(n int, edges []Edge, tick func(done int) error) (*Closure, error) {
	// parents[start[c]:start[c+1]] are the parents of c.
	start := make([]int32, n+1)
	for _, e := range edges {
		start[e.Child+1]++
	}
	for i := range n {
		start[i+1] += start[i]
	}
	parents, next := make([]int32, len(edges)), slices.Clone(start)
	for _, e := range edges {
		parents[next[e.Child]] = e.Parent
		next[e.Child]++
	}

	c := &Closure{group: make([]int32, n)}
	for i := range c.group {
		c.group[i] = -1
	}
	// This is Tarjan's algorithm without recursion, because a code system can be very deep. It
	// finishes a group only after all groups above it, so their sets are ready when needed.
	copy(next, start)
	index, low := make([]int32, n), make([]int32, n) // index 0 means not visited
	var count int32
	var open, path []int32
	seen := []int32{} // seen[g] is the last group that got g into its set
	kept := 0         // what c.above holds
	for root := range int32(n) {
		if index[root] != 0 {
			continue
		}
		path = append(path, root)
		for len(path) > 0 {
			v := path[len(path)-1]
			if index[v] == 0 {
				count++
				index[v], low[v] = count, count
				open = append(open, v)
				if count%4096 == 0 && tick != nil {
					if err := tick(int(count)); err != nil {
						return nil, err
					}
				}
			}
			deeper := false
			for ; next[v] < start[v+1]; next[v]++ {
				p := parents[next[v]]
				if index[p] == 0 {
					path, deeper = append(path, p), true
					break
				}
				if c.group[p] < 0 {
					low[v] = min(low[v], low[p])
				}
			}
			if deeper {
				continue
			}
			path = path[:len(path)-1]
			if low[v] != index[v] {
				continue
			}
			g, at := int32(len(c.members)), len(open)-1
			for open[at] != v {
				at--
			}
			members := slices.Clone(open[at:])
			open = open[:at]
			for _, m := range members {
				c.group[m] = g
			}
			seen = append(seen, -1)
			seen[g] = g
			var above []int32
			size := len(members) - 1
			add := func(x int32) {
				if seen[x] != g {
					seen[x] = g
					above = append(above, x)
					size += len(c.members[x])
				}
			}
			for _, m := range members {
				for _, p := range parents[start[m]:start[m+1]] {
					pg := c.group[p]
					if seen[pg] == g {
						continue // it and all above it are in the set
					}
					add(pg)
					for _, x := range c.above[pg] {
						add(x)
					}
				}
			}
			c.members = append(c.members, members)
			c.above = append(c.above, slices.Clip(above))
			c.pairs += size * len(members)
			kept += len(above)
			if c.pairs > MaxPairs || kept > MaxPairs {
				return nil, ErrTooManyPairs
			}
		}
	}
	return c, nil
}

// Pairs is the number of pairs.
func (c *Closure) Pairs() int { return c.pairs }

// Circles returns the groups of codes that are each above the other.
func (c *Closure) Circles() [][]int32 {
	var all [][]int32
	for _, m := range c.members {
		if len(m) > 1 {
			all = append(all, m)
		}
	}
	return all
}

// Above calls fn with every code above one code, not with the code itself, until fn returns false.
func (c *Closure) Above(code int32, fn func(int32) bool) {
	g := c.group[code]
	for _, m := range c.members[g] {
		if m != code && !fn(m) {
			return
		}
	}
	for _, a := range c.above[g] {
		for _, m := range c.members[a] {
			if !fn(m) {
				return
			}
		}
	}
}
