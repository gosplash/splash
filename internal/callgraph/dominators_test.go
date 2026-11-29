package callgraph

import (
	"math/rand"
	"strconv"
	"testing"
)

func TestDominatorsAgreeWithDeletingOneNode(t *testing.T) {
	const count = 12
	rng := rand.New(rand.NewSource(20261128))
	for trial := 0; trial < 120; trial++ {
		graph := &Graph{nodes: make(map[string]*Node, count)}
		for i := 0; i < count; i++ {
			name := strconv.Itoa(i)
			node := &Node{Name: name, callees: make(map[string]bool)}
			for j := 0; j < count; j++ {
				if rng.Intn(5) == 0 {
					node.callees[strconv.Itoa(j)] = true
				}
			}
			graph.nodes[name] = node
		}
		root := strconv.Itoa(trial % count)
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
