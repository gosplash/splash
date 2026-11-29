package callgraph

// DominatedNode describes the nearest strict dominator of a reachable node.
// The start node is its own parent.
type DominatedNode struct {
	Key    string
	Parent string
}

// Dominators returns reachable nodes in reverse postorder, with each immediate
// dominator before its children. A node dominates another when every path from
// the specified root to the latter visits the former.
func (g *Graph) Dominators(root string) []DominatedNode {
	return g.dominators(root, nil)
}

type dominatorStats struct {
	edgeVisits int // edges inspected by DFS and by the predecessor scan
	parentHops int // ancestor links traversed during path compression
}

type dominatorVertex struct {
	key              string
	parent           int
	firstPredecessor int
}

type dominatorPredecessor struct {
	from int
	next int
}

type dominatorState struct {
	semi       int
	label      int
	ancestor   int
	idom       int
	bucket     int
	bucketNext int
}

func (g *Graph) dominators(root string, stats *dominatorStats) []DominatedNode {
	if g.nodes[root] == nil {
		return nil
	}
	vertices, predecessors, postorder := g.dominatorDFS(root, stats)

	// The simple Lengauer–Tarjan algorithm uses O(E log V) time for its
	// link/eval operations. Vertex indices are 1-based DFS preorder numbers.
	// https://doi.org/10.1145/357062.357071
	state := make([]dominatorState, len(vertices))
	for vertex := 1; vertex < len(state); vertex++ {
		state[vertex].semi = vertex
		state[vertex].label = vertex
	}

	// Eval returns the label with the smallest semidominator along a linked
	// path, excluding its forest root. Walk up and compress on the way back
	// using a reusable scratch slice, so deep paths need no recursion.
	var path []int
	eval := func(vertex int) int {
		path = path[:0]
		for current := vertex; state[state[current].ancestor].ancestor != 0; current = state[current].ancestor {
			path = append(path, current)
		}
		if stats != nil {
			stats.parentHops += len(path)
		}
		for i := len(path) - 1; i >= 0; i-- {
			current := path[i]
			ancestor := state[current].ancestor
			if state[state[ancestor].label].semi < state[state[current].label].semi {
				state[current].label = state[ancestor].label
			}
			state[current].ancestor = state[ancestor].ancestor
		}
		return state[vertex].label
	}

	for vertex := len(state) - 1; vertex > 1; vertex-- {
		current := &state[vertex]
		parent := vertices[vertex].parent
		// The DFS parent is an unlinked predecessor at this point. Use
		// its number directly and evaluate only the other predecessors.
		current.semi = parent
		for edge := vertices[vertex].firstPredecessor; edge != 0; edge = predecessors[edge].next {
			if stats != nil {
				stats.edgeVisits++
			}
			label := eval(predecessors[edge].from)
			current.semi = min(current.semi, state[label].semi)
		}

		// Queue the vertex at its semidominator. Linking to the DFS parent
		// makes the candidates waiting at that parent ready for evaluation.
		current.bucketNext = state[current.semi].bucket
		state[current.semi].bucket = vertex
		current.ancestor = parent
		for candidate := state[parent].bucket; candidate != 0; candidate = state[candidate].bucketNext {
			label := eval(candidate)
			state[candidate].idom = parent
			if state[label].semi < state[candidate].semi {
				state[candidate].idom = label
			}
		}
		state[parent].bucket = 0
	}

	// Resolve tentative dominators in preorder so each referenced dominator
	// is already final.
	state[1].idom = 1
	for vertex := 2; vertex < len(state); vertex++ {
		current := &state[vertex]
		if current.idom != current.semi {
			current.idom = state[current.idom].idom
		}
	}

	result := make([]DominatedNode, len(postorder))
	for index, vertex := range postorder {
		result[len(postorder)-1-index] = DominatedNode{
			Key:    vertices[vertex].key,
			Parent: vertices[state[vertex].idom].key,
		}
	}
	return result
}

// dominatorDFS records reachable vertices and non-tree predecessors in one
// walk. Entries at index zero are sentinels for absent vertices or edges.
func (g *Graph) dominatorDFS(root string, stats *dominatorStats) ([]dominatorVertex, []dominatorPredecessor, []int) {
	type frame struct {
		vertex     int
		successors []string
	}
	stack := []frame{{vertex: 1, successors: g.nodes[root].Callees()}}
	indices := map[string]int{root: 1}
	vertices := []dominatorVertex{{}, {key: root}}
	predecessors := []dominatorPredecessor{{}}
	var postorder []int
	for len(stack) != 0 {
		top := &stack[len(stack)-1]
		caller := top.vertex
		if len(top.successors) == 0 {
			postorder = append(postorder, caller)
			stack = stack[:len(stack)-1]
			continue
		}
		if stats != nil {
			stats.edgeVisits++
		}
		key := top.successors[0]
		top.successors = top.successors[1:]
		callee := indices[key]
		if callee == 0 {
			node := g.nodes[key]
			if node == nil {
				continue
			}
			callee = len(vertices)
			indices[key] = callee
			vertices = append(vertices, dominatorVertex{key: key, parent: caller})
			stack = append(stack, frame{vertex: callee, successors: node.Callees()})
			continue
		}
		if callee != 1 {
			predecessor := len(predecessors)
			predecessors = append(predecessors, dominatorPredecessor{from: caller, next: vertices[callee].firstPredecessor})
			vertices[callee].firstPredecessor = predecessor
		}
	}
	return vertices, predecessors, postorder
}
