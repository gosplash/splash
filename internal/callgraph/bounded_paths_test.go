package callgraph

import (
	"slices"
	"testing"
)

func TestBoundedPathsAvoiding(t *testing.T) {
	graph := &Graph{nodes: map[string]*Node{
		"root":   {callees: map[string]bool{"a": true, "b": true}},
		"a":      {callees: map[string]bool{"first": true}},
		"b":      {callees: map[string]bool{"second": true}},
		"first":  {},
		"second": {},
	}}
	targets := map[string]struct{}{"first": {}, "second": {}}

	t.Run("partial evidence", func(t *testing.T) {
		remaining := 5
		tree, complete := graph.BoundedPathsAvoiding("root", "", targets, &remaining)
		if complete || remaining != 0 {
			t.Fatalf("search finished: %t, remaining work: %d", complete, remaining)
		}
		path, length := tree.PathExcerpt("first", 8)
		if length != 3 || !slices.Equal(path, []string{"root", "a", "first"}) {
			t.Fatalf("lost shortest path found before exhaustion: %v (%d)", path, length)
		}
		if _, length := tree.PathExcerpt("second", 8); length != 0 {
			t.Fatal("exhausted search expanded the second branch")
		}
	})

	t.Run("all requested targets reached", func(t *testing.T) {
		remaining := 5
		tree, complete := graph.BoundedPathsAvoiding("root", "", map[string]struct{}{"first": {}}, &remaining)
		if _, length := tree.PathExcerpt("first", 8); !complete || length != 3 {
			t.Fatalf("search continued after reaching its only target: complete %t, length %d", complete, length)
		}
	})

	t.Run("outgoing edges exceed budget", func(t *testing.T) {
		remaining := 2
		tree, complete := graph.BoundedPathsAvoiding("root", "", targets, &remaining)
		if complete || remaining != 0 || len(tree) != 1 {
			t.Fatalf("expanded a node with %d outgoing edges and insufficient budget: %+v", 2, tree)
		}
	})

	t.Run("blocked branch", func(t *testing.T) {
		remaining := 20
		tree, complete := graph.BoundedPathsAvoiding("root", "a", targets, &remaining)
		path, length := tree.PathExcerpt("second", 8)
		if !complete || length != 3 || !slices.Equal(path, []string{"root", "b", "second"}) {
			t.Fatalf("unexpected result with blocked branch: complete %t, path %v (%d)", complete, path, length)
		}
		if _, length := tree.PathExcerpt("first", 8); length != 0 {
			t.Fatal("returned a path through the blocked branch")
		}
	})
}
