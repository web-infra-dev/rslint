package accessor

import "github.com/microsoft/TypeScript/tsc/shim/ast"

const staticIndexThreshold = 4

type grouperMapKey struct {
	key      StaticGroupKey
	isStatic bool
}

type grouperEntry[T any] struct {
	key      Key
	isStatic bool
	value    T
}

// Grouper groups accessor declarations by (Key, isStatic) while preserving
// first-seen insertion order. Small containers (< 4 groups) scan linearly to
// avoid map allocations; larger containers promote static and private keys to
// a map while keeping dynamic token-stream keys in a compact index list.
type Grouper[T any] struct {
	entries        []grouperEntry[T]
	staticIndex    map[grouperMapKey]int
	dynamicIndices []int
}

// Group returns a pointer to the payload for (key, isStatic), appending a new
// zero-initialized entry in insertion order when none exists yet.
// The returned pointer is valid only until the next Group call.
func (g *Grouper[T]) Group(sourceFile *ast.SourceFile, key Key, isStatic bool) *T {
	groupIndex := -1
	if sk, ok := key.StaticGroupKey(sourceFile); ok {
		mapKey := grouperMapKey{key: sk, isStatic: isStatic}
		if g.staticIndex != nil {
			if idx, found := g.staticIndex[mapKey]; found {
				groupIndex = idx
			}
		} else {
			for i := range g.entries {
				if g.entries[i].isStatic == isStatic && KeysEqual(sourceFile, g.entries[i].key, key) {
					groupIndex = i
					break
				}
			}
		}
		if groupIndex < 0 {
			groupIndex = len(g.entries)
			g.entries = append(g.entries, grouperEntry[T]{key: key, isStatic: isStatic})
			if g.staticIndex != nil {
				g.staticIndex[mapKey] = groupIndex
			} else if len(g.entries) >= staticIndexThreshold {
				g.staticIndex = make(map[grouperMapKey]int, len(g.entries)+staticIndexThreshold)
				for i := range g.entries {
					if prevKey, prevOK := g.entries[i].key.StaticGroupKey(sourceFile); prevOK {
						g.staticIndex[grouperMapKey{key: prevKey, isStatic: g.entries[i].isStatic}] = i
					}
				}
			}
		}
	} else {
		for _, idx := range g.dynamicIndices {
			if g.entries[idx].isStatic == isStatic && KeysEqual(sourceFile, g.entries[idx].key, key) {
				groupIndex = idx
				break
			}
		}
		if groupIndex < 0 {
			groupIndex = len(g.entries)
			g.entries = append(g.entries, grouperEntry[T]{key: key, isStatic: isStatic})
			g.dynamicIndices = append(g.dynamicIndices, groupIndex)
		}
	}
	return &g.entries[groupIndex].value
}

// Len returns the number of distinct accessor groups recorded so far.
func (g *Grouper[T]) Len() int {
	return len(g.entries)
}

// ForEach invokes fn for each group payload in first-seen insertion order.
func (g *Grouper[T]) ForEach(fn func(*T)) {
	for i := range g.entries {
		fn(&g.entries[i].value)
	}
}
