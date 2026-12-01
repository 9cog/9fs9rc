package aifs

import (
	"math"
	"testing"
)

func TestSeed120Cell(t *testing.T) {
	top := NewTopology()
	top.Seed120Cell()
	if got := len(top.vertices); got != 600 {
		t.Fatalf("vertices = %d, want 600", got)
	}
	if got := len(top.edges); got != 1200 {
		t.Fatalf("edges = %d, want 1200", got)
	}
	if got := len(top.cells); got != 120 {
		t.Fatalf("cells = %d, want 120", got)
	}
	for _, v := range top.vertices {
		if n := dot4(v.Position, v.Position); math.Abs(n-1) > 1e-9 {
			t.Fatalf("vertex %d not on unit sphere: |v|^2 = %v", v.ID, n)
		}
		if deg := len(top.edgeIndex[v.ID]); deg != 4 {
			t.Fatalf("vertex %d has degree %d, want 4", v.ID, deg)
		}
	}
	// Every vertex of the 120-cell lies on exactly 4 dodecahedra, and each
	// dodecahedron has 30 edges.
	inCells := make(map[int]int)
	for _, c := range top.cells {
		if len(c.Vertices) != 20 {
			t.Fatalf("cell %d has %d vertices, want 20", c.ID, len(c.Vertices))
		}
		member := make(map[int]bool)
		for _, v := range c.Vertices {
			inCells[v]++
			member[v] = true
		}
		edges := 0
		for _, e := range top.edges {
			if member[e.From] && member[e.To] {
				edges++
			}
		}
		if edges != 30 {
			t.Fatalf("cell %d has %d edges, want 30", c.ID, edges)
		}
	}
	for v, n := range inCells {
		if n != 4 {
			t.Fatalf("vertex %d is in %d cells, want 4", v, n)
		}
	}
}
