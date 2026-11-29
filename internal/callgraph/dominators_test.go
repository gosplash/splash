package callgraph

import (
	"math/rand"
	"slices"
	"strconv"
	"testing"
)

func TestDominatorsAgreeWithDeletingOneNode(t *testing.T) {
	for _, test := range []struct {
		name   string
		count  int
		oneIn  int
		trials int
	}{
		{name: "small dense", count: 12, oneIn: 5, trials: 120},
		{name: "large sparse", count: 72, oneIn: 24, trials: 15},
	} {
		t.Run(test.name, func(t *testing.T) {
			rng := rand.New(rand.NewSource(20261128))
			for trial := 0; trial < test.trials; trial++ {
				graph := &Graph{nodes: make(map[string]*Node, test.count)}
				for i := 0; i < test.count; i++ {
					key := strconv.Itoa(i)
					node := &Node{Name: key, callees: make(map[string]bool)}
					for j := 0; j < test.count; j++ {
						if rng.Intn(test.oneIn) == 0 {
							node.callees[strconv.Itoa(j)] = true
						}
					}
					graph.nodes[key] = node
				}
				checkDominatorsByDeletion(t, graph, strconv.Itoa(trial%test.count), trial)
			}
		})
	}
}

func checkDominatorsByDeletion(t *testing.T, graph *Graph, root string, trial int) {
	t.Helper()
	order := graph.Dominators(root)
	parents := make(map[string]string, len(order))
	for _, node := range order {
		if _, earlier := parents[node.Parent]; node.Key != root && !earlier {
			t.Fatalf("trial %d: dominator appears after %q", trial, node.Key)
		}
		parents[node.Key] = node.Parent
	}

	all := graph.ShortestPaths([]string{root})
	if len(parents) != len(all) {
		t.Fatalf("trial %d: got %d reachable nodes, want %d", trial, len(parents), len(all))
	}
	for cut := range graph.nodes {
		without := graph.ShortestPathsAvoiding([]string{root}, map[string]bool{cut: true})
		for target := range all {
			_, reachable := without[target]
			if got := parentChainContains(parents, root, target, cut); got == reachable {
				t.Fatalf("trial %d: %q dominates %q = %t, reachable after removal = %t", trial, cut, target, got, reachable)
			}
		}
	}
}

func TestDominatorsPreserveReversePostorder(t *testing.T) {
	graph := &Graph{nodes: map[string]*Node{
		"root":    {callees: map[string]bool{"a": true, "x": true}},
		"a":       {callees: map[string]bool{"b": true, "w": true, "missing": true}},
		"b":       {callees: map[string]bool{"w": true}},
		"w":       {callees: map[string]bool{"b": true, "leaf": true}},
		"leaf":    {},
		"x":       {callees: map[string]bool{"root": true, "b": true}},
		"outside": {callees: map[string]bool{"b": true}},
	}}
	want := []DominatedNode{
		{Key: "root", Parent: "root"},
		{Key: "x", Parent: "root"},
		{Key: "a", Parent: "root"},
		{Key: "b", Parent: "root"},
		{Key: "w", Parent: "root"},
		{Key: "leaf", Parent: "w"},
	}
	if got := graph.Dominators("root"); !slices.Equal(got, want) {
		t.Errorf("Dominators(root) = %v, want %v", got, want)
	}
	if got := graph.Dominators("missing"); got != nil {
		t.Errorf("Dominators(missing) = %v, want nil", got)
	}
}

func TestDominatorsDeepChainWideJoin(t *testing.T) {
	const depth = 10000
	graph, chain := dominatorWideJoin(depth)
	var stats dominatorStats
	got := graph.dominators(chain[0], &stats)
	if len(got) != len(chain)+1 {
		t.Fatalf("got %d reachable nodes, want %d", len(got), len(chain)+1)
	}
	parent := chain[0]
	for index, key := range chain {
		if got[index] != (DominatedNode{Key: key, Parent: parent}) {
			t.Fatalf("dominator at %d = %+v, want %s dominated by %s", index, got[index], key, parent)
		}
		parent = key
	}
	if join := got[len(chain)]; join != (DominatedNode{Key: "sink", Parent: chain[0]}) {
		t.Fatalf("join = %+v, want sink dominated by %s", join, chain[0])
	}

	edges := depth + len(chain)
	if stats.edgeVisits < edges || stats.edgeVisits > 3*edges {
		t.Errorf("visited %d edges for %d graph edges", stats.edgeVisits, edges)
	}
	if stats.parentHops > 4*edges {
		t.Errorf("followed %d parent links, want at most %d for %d graph edges", stats.parentHops, 4*edges, edges)
	}
}

func BenchmarkDominatorsDeepChainWideJoin(b *testing.B) {
	for _, depth := range []int{100, 500, 1000, 2000, 5000, 10000} {
		b.Run(strconv.Itoa(depth), func(b *testing.B) {
			graph, chain := dominatorWideJoin(depth)
			b.ReportAllocs()
			for b.Loop() {
				graph.Dominators(chain[0])
			}
			var stats dominatorStats
			graph.dominators(chain[0], &stats)
			b.ReportMetric(float64(stats.edgeVisits), "edge-visits/op")
			b.ReportMetric(float64(stats.parentHops), "parent-hops/op")
		})
	}
}

// Every chain node calls the sink, so the sink has many predecessors with
// increasingly distant dominators. The chain edge sorts before the sink edge.
func dominatorWideJoin(depth int) (*Graph, []string) {
	chain := make([]string, depth+1)
	for index := range chain {
		chain[index] = "n" + strconv.Itoa(index)
	}
	graph := &Graph{nodes: make(map[string]*Node, len(chain)+1)}
	graph.nodes["sink"] = &Node{}
	for index, key := range chain {
		node := &Node{callees: map[string]bool{"sink": true}}
		if index+1 < len(chain) {
			node.callees[chain[index+1]] = true
		}
		graph.nodes[key] = node
	}
	return graph, chain
}

func parentChainContains(parents map[string]string, root, target, wanted string) bool {
	for {
		if target == wanted {
			return true
		}
		if target == root {
			return false
		}
		target = parents[target]
	}
}
