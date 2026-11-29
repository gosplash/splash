package callgraph

// BoundedPathsAvoiding searches for the requested targets from root, excluding
// one node. It stops when every target has a path or the reachable graph has
// been searched. The bool reports whether the search finished within budget.
// Paths discovered before the limit are still shortest paths.
func (g *Graph) BoundedPathsAvoiding(root, excluded string, targets map[string]struct{}, remaining *int) (PathTree, bool) {
	if len(targets) == 0 || root == excluded {
		return nil, true
	}
	tree := PathTree{root: {root: root, length: 1}}
	queue := []string{root}
	pending := len(targets)
	if _, requested := targets[root]; requested {
		pending--
	}
	for head := 0; head < len(queue) && pending > 0; head++ {
		current := queue[head]
		node := g.nodes[current]
		cost := 1
		if node != nil {
			cost += len(node.callees)
		}
		// Charge the node and its outgoing edges before allocating or sorting.
		if cost > *remaining {
			*remaining = 0
			return tree, false
		}
		*remaining -= cost
		if node == nil {
			continue
		}
		length := tree[current].length + 1
		for _, callee := range node.Callees() {
			if _, seen := tree[callee]; seen || callee == excluded {
				continue
			}
			tree[callee] = pathLink{parent: current, root: root, length: length}
			if _, requested := targets[callee]; requested {
				pending--
				if pending == 0 {
					return tree, true
				}
			}
			queue = append(queue, callee)
		}
	}
	return tree, true
}
