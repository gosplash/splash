package callgraph

import "slices"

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
	order := g.reversePostorder(root)
	if len(order) == 0 {
		return nil
	}

	indices := make(map[string]int, len(order))
	parents := make([]int, len(order))
	for index, key := range order {
		indices[key] = index
		parents[index] = -1
	}
	parents[0] = 0
	predecessors := make([][]int, len(order))
	for index, key := range order {
		for edge := range g.nodes[key].callees {
			if target, reachable := indices[edge]; reachable && target != 0 {
				predecessors[target] = append(predecessors[target], index)
			}
		}
	}

	// Following a known parent always decreases the reverse-postorder index.
	// Start with the first known predecessor and intersect the others, then
	// revisit the graph until back edges stop changing the result.
	for changed := true; changed; {
		changed = false
		for node := 1; node < len(order); node++ {
			next := -1
			for _, caller := range predecessors[node] {
				if parents[caller] == -1 {
					continue
				}
				if next == -1 {
					next = caller
				} else {
					next = commonDominator(next, caller, parents)
				}
			}
			if next != parents[node] {
				parents[node] = next
				changed = true
			}
		}
	}

	result := make([]DominatedNode, len(order))
	for index, key := range order {
		result[index] = DominatedNode{Key: key, Parent: order[parents[index]]}
	}
	return result
}

func commonDominator(left, right int, parents []int) int {
	for left != right {
		if left > right {
			left = parents[left]
		} else {
			right = parents[right]
		}
	}
	return left
}

func (g *Graph) reversePostorder(root string) []string {
	node := g.nodes[root]
	if node == nil {
		return nil
	}
	type frame struct {
		key        string
		successors []string
	}
	stack := []frame{{key: root, successors: node.Callees()}}
	seen := map[string]bool{root: true}
	var order []string
	for len(stack) != 0 {
		top := &stack[len(stack)-1]
		if len(top.successors) == 0 {
			order = append(order, top.key)
			stack = stack[:len(stack)-1]
			continue
		}
		key := top.successors[0]
		top.successors = top.successors[1:]
		if next := g.nodes[key]; next != nil && !seen[key] {
			seen[key] = true
			stack = append(stack, frame{key: key, successors: next.Callees()})
		}
	}
	slices.Reverse(order)
	return order
}
