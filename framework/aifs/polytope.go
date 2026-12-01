package aifs

import (
	"fmt"
	"math"
	"sort"
)

// The 120-cell (hecatonicosachoron): 600 vertices, 1200 edges and 120
// dodecahedral cells. 120c uses it as the substrate for organizational
// topology; this generates the same polytope natively so the framework does
// not depend on 120c's Python visualisation code at runtime.

var phi = (1 + math.Sqrt(5)) / 2

// signedPerms returns every distinct point obtained by permuting base (all
// permutations, or only even ones) and flipping the signs of its non-zero
// coordinates.
func signedPerms(base [4]float64, evenOnly bool) [][4]float64 {
	seen := make(map[[4]int64]bool)
	var out [][4]float64
	idx := [4]int{0, 1, 2, 3}
	var permute func(k int, even bool)
	permute = func(k int, even bool) {
		if k == 4 {
			if evenOnly && !even {
				return
			}
			for signs := 0; signs < 16; signs++ {
				var p [4]float64
				var key [4]int64
				for i := 0; i < 4; i++ {
					p[i] = base[idx[i]]
					if signs>>i&1 == 1 {
						p[i] = -p[i]
					}
					key[i] = int64(math.Round(p[i] * 1e9))
				}
				if !seen[key] {
					seen[key] = true
					out = append(out, p)
				}
			}
			return
		}
		for i := k; i < 4; i++ {
			idx[k], idx[i] = idx[i], idx[k]
			permute(k+1, even == (i == k))
			idx[k], idx[i] = idx[i], idx[k]
		}
	}
	permute(0, true)
	return out
}

func dot4(a, b [4]float64) float64 {
	return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] + a[3]*b[3]
}

// cell120Vertices returns the 600 vertices of the 120-cell on the unit
// 3-sphere.
func cell120Vertices() [][4]float64 {
	s5 := math.Sqrt(5)
	families := []struct {
		base [4]float64
		even bool
	}{
		{[4]float64{0, 0, 2, 2}, false},
		{[4]float64{1, 1, 1, s5}, false},
		{[4]float64{1 / (phi * phi), phi, phi, phi}, false},
		{[4]float64{1 / phi, 1 / phi, 1 / phi, phi * phi}, false},
		{[4]float64{0, 1 / (phi * phi), 1, phi * phi}, true},
		{[4]float64{0, 1 / phi, phi, s5}, true},
		{[4]float64{1 / phi, 1, phi, 2}, true},
	}
	var verts [][4]float64
	r := math.Sqrt(8)
	for _, f := range families {
		for _, p := range signedPerms(f.base, f.even) {
			verts = append(verts, [4]float64{p[0] / r, p[1] / r, p[2] / r, p[3] / r})
		}
	}
	return verts
}

// cell600Vertices returns the 120 vertices of the dual 600-cell on the unit
// 3-sphere; each is the centre direction of one dodecahedral cell. The
// coordinate order of the last family fixes the chirality that is dual to
// cell120Vertices; the mirror image would not line up with the cells.
func cell600Vertices() [][4]float64 {
	var verts [][4]float64
	verts = append(verts, signedPerms([4]float64{1, 0, 0, 0}, false)...)
	verts = append(verts, signedPerms([4]float64{0.5, 0.5, 0.5, 0.5}, false)...)
	verts = append(verts, signedPerms([4]float64{0.5, phi / 2, 1 / (2 * phi), 0}, true)...)
	return verts
}

// Seed120Cell adds the 120-cell to the topology: 600 vertices, the 1200
// edges joining nearest neighbours, and the 120 cells of 20 vertices each.
func (t *Topology) Seed120Cell() {
	verts := cell120Vertices()
	base := make([]int, len(verts))
	for i, p := range verts {
		base[i] = t.AddVertex(fmt.Sprintf("v%03d", i), p)
	}

	// Adjacent vertices are the closest pairs, i.e. the largest dot product
	// short of 1.
	edgeDot := -1.0
	for j := 1; j < len(verts); j++ {
		if d := dot4(verts[0], verts[j]); d > edgeDot {
			edgeDot = d
		}
	}
	for i := range verts {
		for j := i + 1; j < len(verts); j++ {
			if dot4(verts[i], verts[j]) > edgeDot-1e-9 {
				t.AddEdge(base[i], base[j], 1.0)
			}
		}
	}

	// A cell's vertices are the 20 nearest its centre.
	for c, centre := range cell600Vertices() {
		order := make([]int, len(verts))
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(a, b int) bool {
			return dot4(centre, verts[order[a]]) > dot4(centre, verts[order[b]])
		})
		members := make([]int, 20)
		for i := range members {
			members[i] = base[order[i]]
		}
		sort.Ints(members)
		t.AddCell(fmt.Sprintf("cell%03d", c), members)
	}
	t.ComputeInfluence()
}
