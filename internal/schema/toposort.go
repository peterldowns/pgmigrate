package schema

import (
	"cmp"
	"slices"
)

type Sortable[K cmp.Ordered] interface {
	SortKey() K
	DependsOn() []K
}

// Sort returns a deterministic dependency order without mutating the input or
// any dependency slices. Missing edges and back edges in cycles are ignored.
func Sort[K cmp.Ordered, T Sortable[K]](nodes []T) []T {
	return ordered(nodes, T.SortKey, func(_ K, node T) []K { return node.DependsOn() })
}

// A key may identify a whole group (for instance, overloaded functions).
// Visit every member, keeping the catalog order within the group.
func ordered[K cmp.Ordered, T any](nodes []T, key func(T) K, dependencies func(K, T) []K) []T {
	groups := make(map[K][]T, len(nodes))
	keys := make([]K, 0, len(nodes))
	for i, node := range nodes {
		k := key(node)
		if group, ok := groups[k]; ok {
			groups[k] = append(group, node)
		} else {
			keys = append(keys, k)
			// Borrow the first member without letting append write into nodes.
			groups[k] = nodes[i : i+1 : i+1]
		}
	}
	slices.Sort(keys)
	result := make([]T, 0, len(nodes))
	var visit func(K)
	visit = func(k K) {
		group := groups[k]
		// Remove on entry so a cycle never re-enters this group.
		delete(groups, k)
		for _, node := range group {
			for _, dep := range dependencies(k, node) {
				visit(dep)
			}
		}
		result = append(result, group...)
	}
	for _, k := range keys {
		visit(k)
	}
	return result
}
