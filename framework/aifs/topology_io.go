package aifs

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// TopologySchema identifies the JSON exchange format shared with 120c
// (src/models/polytope.py reads and writes the same documents).
const TopologySchema = "9cog-topology/1"

// TopologyDoc is the topology as exchanged with other tools: the geometry
// (positions, edges, cells) plus what an organization has mapped onto it
// (names, edge weights, the lifecycle phase).
type TopologyDoc struct {
	Schema   string   `json:"schema"`
	Phase    string   `json:"phase"`
	Vertices []Vertex `json:"vertices"`
	Edges    []Edge   `json:"edges"`
	Cells    []Cell   `json:"cells"`
}

// overlay is what has been mapped onto the geometry since it was built.
// Only this is persisted; the geometry itself is regenerated.
type overlay struct {
	VertexNames map[int]string `json:"vertex_names,omitempty"`
	CellNames   map[int]string `json:"cell_names,omitempty"`
	Weights     []Edge         `json:"weights,omitempty"`
}

// Export returns the whole topology as a document.
func (t *Topology) Export() *TopologyDoc {
	t.mu.RLock()
	defer t.mu.RUnlock()
	doc := &TopologyDoc{
		Schema:   TopologySchema,
		Phase:    t.phase.String(),
		Vertices: append([]Vertex{}, t.vertices...),
		Edges:    append([]Edge{}, t.edges...),
		Cells:    make([]Cell, len(t.cells)),
	}
	for i, c := range t.cells {
		c.Vertices = append([]int{}, c.Vertices...)
		doc.Cells[i] = c
	}
	return doc
}

// ExportJSON renders Export as JSON, one vertex, edge or cell per line so
// that the file stays greppable and diffs stay small.
func (t *Topology) ExportJSON() string {
	doc := t.Export()
	var b strings.Builder
	list := func(key string, n int, item func(i int) any, last bool) {
		fmt.Fprintf(&b, " %q: [\n", key)
		for i := 0; i < n; i++ {
			line, _ := json.Marshal(item(i))
			b.Write([]byte("  "))
			b.Write(line)
			if i < n-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString(" ]")
		if !last {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "{\n %q: %q,\n %q: %q,\n", "schema", doc.Schema, "phase", doc.Phase)
	list("vertices", len(doc.Vertices), func(i int) any { return doc.Vertices[i] }, false)
	list("edges", len(doc.Edges), func(i int) any { return doc.Edges[i] }, false)
	list("cells", len(doc.Cells), func(i int) any { return doc.Cells[i] }, true)
	b.WriteString("}\n")
	return b.String()
}

func validLabel(label string) error {
	if label == "" || len(label) > 128 || strings.ContainsAny(label, "\t\n\r") {
		return errors.New("a name must be 1-128 characters on one line, without tabs")
	}
	return nil
}

// SetVertexName labels a vertex (a person, service or idea).
func (t *Topology) SetVertexName(id int, name string) error {
	if err := validLabel(name); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if id < 0 || id >= len(t.vertices) {
		return fmt.Errorf("vertex %d does not exist", id)
	}
	t.vertices[id].Name = name
	t.overlay.VertexNames[id] = name
	return nil
}

// SetCellName labels a cell (a working group).
func (t *Topology) SetCellName(id int, name string) error {
	if err := validLabel(name); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if id < 0 || id >= len(t.cells) {
		return fmt.Errorf("cell %d does not exist", id)
	}
	t.cells[id].Name = name
	t.overlay.CellNames[id] = name
	return nil
}

// SetWeight sets the strength of the existing edge between two vertices.
// Influence is not recomputed; call ComputeInfluence when done.
func (t *Topology) SetWeight(from, to int, weight float64) error {
	if !(weight >= 0 && weight <= 1e6) { // also rejects NaN
		return errors.New("weight must be a number from 0 to 1e6")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, idx := range t.edgeIndex[from] {
		e := &t.edges[idx]
		if (e.From == from && e.To == to) || (e.From == to && e.To == from) {
			e.Weight = weight
			t.overlay.Weights = append(t.overlay.Weights, Edge{From: e.From, To: e.To, Weight: weight})
			return nil
		}
	}
	return fmt.Errorf("vertices %d and %d are not joined by an edge", from, to)
}

// Exec runs one topology command:
//
//	name vertex ID label...
//	name cell ID label...
//	weight FROM TO value
func (t *Topology) Exec(cmd string) error {
	f := strings.Fields(cmd)
	switch {
	case len(f) >= 4 && f[0] == "name" && (f[1] == "vertex" || f[1] == "cell"):
		id, err := strconv.Atoi(f[2])
		if err != nil {
			return fmt.Errorf("bad id %q", f[2])
		}
		label := strings.Join(f[3:], " ")
		if f[1] == "vertex" {
			return t.SetVertexName(id, label)
		}
		return t.SetCellName(id, label)
	case len(f) == 4 && f[0] == "weight":
		from, err1 := strconv.Atoi(f[1])
		to, err2 := strconv.Atoi(f[2])
		w, err3 := strconv.ParseFloat(f[3], 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return errors.New("usage: weight FROM TO value")
		}
		if err := t.SetWeight(from, to, w); err != nil {
			return err
		}
		t.ComputeInfluence()
		return nil
	}
	return errors.New("usage: name vertex|cell ID label | weight FROM TO value")
}

// Import maps a document's names, weights and phase onto this topology.
// The document must describe the same geometry: the same number of
// vertices and cells, and only edges that exist here. Nothing is changed
// unless the whole document is acceptable.
func (t *Topology) Import(data []byte) (string, error) {
	var doc TopologyDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("not a topology document: %w", err)
	}
	if doc.Schema != TopologySchema {
		return "", fmt.Errorf("schema %q, want %q", doc.Schema, TopologySchema)
	}
	phase, phaseOK := LifecyclePhase(0), doc.Phase == ""
	for p, name := range phaseNames {
		if name == doc.Phase {
			phase, phaseOK = p, true
		}
	}
	if !phaseOK {
		return "", fmt.Errorf("unknown phase %q", doc.Phase)
	}

	current := t.Export()
	if len(doc.Vertices) != len(current.Vertices) || len(doc.Cells) != len(current.Cells) {
		return "", fmt.Errorf("document has %d vertices and %d cells; this topology has %d and %d",
			len(doc.Vertices), len(doc.Cells), len(current.Vertices), len(current.Cells))
	}
	type key struct{ a, b int }
	norm := func(a, b int) key {
		if a > b {
			a, b = b, a
		}
		return key{a, b}
	}
	weights := make(map[key]float64, len(current.Edges))
	for _, e := range current.Edges {
		weights[norm(e.From, e.To)] = e.Weight
	}
	// Validate everything before touching anything.
	for i, v := range doc.Vertices {
		if v.ID != i {
			return "", fmt.Errorf("vertex at position %d has id %d", i, v.ID)
		}
		if err := validLabel(v.Name); err != nil {
			return "", fmt.Errorf("vertex %d: %w", i, err)
		}
	}
	for i, c := range doc.Cells {
		if c.ID != i {
			return "", fmt.Errorf("cell at position %d has id %d", i, c.ID)
		}
		if err := validLabel(c.Name); err != nil {
			return "", fmt.Errorf("cell %d: %w", i, err)
		}
	}
	for _, e := range doc.Edges {
		if _, ok := weights[norm(e.From, e.To)]; !ok {
			return "", fmt.Errorf("vertices %d and %d are not joined by an edge", e.From, e.To)
		}
		if !(e.Weight >= 0 && e.Weight <= 1e6) {
			return "", fmt.Errorf("edge %d-%d: weight must be a number from 0 to 1e6", e.From, e.To)
		}
	}

	names, cells, edges := 0, 0, 0
	for i, v := range doc.Vertices {
		if v.Name != current.Vertices[i].Name {
			_ = t.SetVertexName(i, v.Name)
			names++
		}
	}
	for i, c := range doc.Cells {
		if c.Name != current.Cells[i].Name {
			_ = t.SetCellName(i, c.Name)
			cells++
		}
	}
	for _, e := range doc.Edges {
		if e.Weight != weights[norm(e.From, e.To)] {
			_ = t.SetWeight(e.From, e.To, e.Weight)
			edges++
		}
	}
	if doc.Phase != "" {
		t.SetPhase(phase)
	}
	t.ComputeInfluence()
	return fmt.Sprintf("imported: %d vertex names, %d cell names, %d edge weights, phase %s\n",
		names, cells, edges, t.Phase()), nil
}

// exportOverlay returns what must be persisted.
func (t *Topology) exportOverlay() *overlay {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Keep only the latest weight per edge.
	latest := make(map[[2]int]float64)
	for _, e := range t.overlay.Weights {
		latest[[2]int{e.From, e.To}] = e.Weight
	}
	weights := make([]Edge, 0, len(latest))
	for k, w := range latest {
		weights = append(weights, Edge{From: k[0], To: k[1], Weight: w})
	}
	sort.Slice(weights, func(i, j int) bool {
		if weights[i].From != weights[j].From {
			return weights[i].From < weights[j].From
		}
		return weights[i].To < weights[j].To
	})
	t.overlay.Weights = weights
	out := &overlay{VertexNames: map[int]string{}, CellNames: map[int]string{}, Weights: append([]Edge{}, weights...)}
	for k, v := range t.overlay.VertexNames {
		out.VertexNames[k] = v
	}
	for k, v := range t.overlay.CellNames {
		out.CellNames[k] = v
	}
	return out
}

// restoreOverlay reapplies a persisted overlay. Entries that no longer fit
// the geometry are reported, not silently dropped.
func (t *Topology) restoreOverlay(o *overlay) error {
	if o == nil {
		return nil
	}
	for id, name := range o.VertexNames {
		if err := t.SetVertexName(id, name); err != nil {
			return err
		}
	}
	for id, name := range o.CellNames {
		if err := t.SetCellName(id, name); err != nil {
			return err
		}
	}
	for _, e := range o.Weights {
		if err := t.SetWeight(e.From, e.To, e.Weight); err != nil {
			return err
		}
	}
	t.ComputeInfluence()
	return nil
}
