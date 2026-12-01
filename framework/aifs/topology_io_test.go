package aifs

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rminnich/go9p"
)

func seeded() *Topology {
	t := NewTopology()
	t.Seed120Cell()
	return t
}

func TestTopologyExec(t *testing.T) {
	top := seeded()
	e := top.edges[0]
	for _, bad := range []string{
		"", "name vertex 5", "name vertex 600 x", "name vertex -1 x", "name cell 120 x", "name edge 1 x",
		"name vertex x alice", "weight 0 0 1", "weight 1 2", "weight a b c", "weight 0 1 -1", "weight 0 1 NaN",
		"weight 0 1 1e9",
	} {
		if err := top.Exec(bad); err == nil {
			t.Errorf("Exec(%q) succeeded", bad)
		}
	}
	// 0 and its antipode are certainly not neighbours.
	far := -1
	for _, v := range top.vertices {
		if dot4(v.Position, top.vertices[0].Position) < -0.99 {
			far = v.ID
		}
	}
	if err := top.SetWeight(0, far, 1); err == nil {
		t.Error("set a weight between vertices with no edge")
	}

	if err := top.Exec("name vertex 5 Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	if err := top.Exec("name cell 3 infra team"); err != nil {
		t.Fatal(err)
	}
	if top.vertices[5].Name != "Ada Lovelace" || top.cells[3].Name != "infra team" {
		t.Errorf("names = %q, %q", top.vertices[5].Name, top.cells[3].Name)
	}
	// Either direction names the same edge, and influence follows weight:
	// the strengthened vertices now stand out from the rest.
	if err := top.Exec("weight " + itoa(e.To) + " " + itoa(e.From) + " 5"); err != nil {
		t.Fatal(err)
	}
	if top.edges[0].Weight != 5 {
		t.Errorf("weight = %v", top.edges[0].Weight)
	}
	if top.vertices[e.From].Influence != 1 || top.vertices[e.To].Influence != 1 {
		t.Errorf("endpoints of the strong edge are not the most influential")
	}
	other := (e.From + 1) % 600
	for other == e.To {
		other++
	}
	if got, want := top.vertices[other].Influence, 0.5; got != want {
		t.Errorf("ordinary vertex influence = %v, want %v", got, want)
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestTopologyExportImportRoundTrip(t *testing.T) {
	src := seeded()
	e := src.edges[7]
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(src.Exec("name vertex 42 alice"))
	must(src.Exec("name cell 9 platform"))
	must(src.Exec("weight " + itoa(e.From) + " " + itoa(e.To) + " 0.25"))
	src.SetPhase(PhaseGrowth)

	text := src.ExportJSON()
	var doc TopologyDoc
	must(json.Unmarshal([]byte(text), &doc))
	if doc.Schema != TopologySchema || len(doc.Vertices) != 600 || len(doc.Edges) != 1200 || len(doc.Cells) != 120 {
		t.Fatalf("export: schema %q, %d/%d/%d", doc.Schema, len(doc.Vertices), len(doc.Edges), len(doc.Cells))
	}

	dst := seeded()
	result, err := dst.Import([]byte(text))
	must(err)
	if result != "imported: 1 vertex names, 1 cell names, 1 edge weights, phase growth\n" {
		t.Errorf("result = %q", result)
	}
	if dst.ExportJSON() != text {
		t.Error("importing an export does not reproduce it")
	}
	// Importing the same document again changes nothing.
	if result, _ := dst.Import([]byte(text)); !strings.HasPrefix(result, "imported: 0 vertex names, 0 cell names, 0 edge weights") {
		t.Errorf("second import = %q", result)
	}
}

func TestTopologyImportRejectsWholeDocument(t *testing.T) {
	base := seeded().Export()
	mutate := func(f func(d *TopologyDoc)) []byte {
		d := *base
		d.Vertices = append([]Vertex{}, base.Vertices...)
		d.Edges = append([]Edge{}, base.Edges...)
		d.Cells = append([]Cell{}, base.Cells...)
		d.Vertices[0].Name = "changed-first" // a valid change that must not be applied
		f(&d)
		out, _ := json.Marshal(d)
		return out
	}
	cases := map[string][]byte{
		"not json":       []byte("{"),
		"wrong schema":   mutate(func(d *TopologyDoc) { d.Schema = "other/1" }),
		"bad phase":      mutate(func(d *TopologyDoc) { d.Phase = "nirvana" }),
		"fewer vertices": mutate(func(d *TopologyDoc) { d.Vertices = d.Vertices[:599] }),
		"shuffled ids":   mutate(func(d *TopologyDoc) { d.Vertices[3].ID = 4 }),
		"empty name":     mutate(func(d *TopologyDoc) { d.Vertices[599].Name = "" }),
		"unknown edge":   mutate(func(d *TopologyDoc) { d.Edges[1199] = Edge{From: 0, To: 0, Weight: 1} }),
		"bad weight":     mutate(func(d *TopologyDoc) { d.Edges[1199].Weight = -2 }),
		"bad cell name":  mutate(func(d *TopologyDoc) { d.Cells[119].Name = "a\tb" }),
	}
	for name, data := range cases {
		top := seeded()
		before := top.ExportJSON()
		if _, err := top.Import(data); err == nil {
			t.Errorf("%s: import succeeded", name)
		}
		if top.ExportJSON() != before {
			t.Errorf("%s: a rejected import changed the topology", name)
		}
	}
}

func TestTopologyOverNinePAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	srv := newStatefulServer(t, path)
	c := mount9P(t, serve9P(t, srv), "alice")

	// The export is far larger than one 9P message and must arrive whole.
	var doc TopologyDoc
	if err := json.Unmarshal([]byte(read9P(t, c, "topology/json")), &doc); err != nil {
		t.Fatalf("topology/json is not valid JSON over 9P: %v", err)
	}
	if len(doc.Vertices) != 600 {
		t.Fatalf("vertices = %d", len(doc.Vertices))
	}

	if err := write9P(t, c, "topology/ctl", "name vertex 0 root\nname cell 1 core\n"); err != nil {
		t.Fatal(err)
	}
	if err := write9P(t, c, "topology/ctl", "name vertex 9999 nobody"); err == nil {
		t.Error("naming a missing vertex succeeded")
	}

	// Edit the document as an external tool would and send it back; it is
	// several 9P messages long.
	doc.Vertices[10].Name = "from-120c"
	doc.Edges[0].Weight = 3
	doc.Phase = "maturity"
	edited, _ := json.Marshal(doc)
	f, err := c.FOpen("topology/import", go9p.OWRITE)
	if err != nil {
		t.Fatal(err)
	}
	for buf := edited; len(buf) > 0; {
		n, err := f.Write(buf)
		if err != nil {
			t.Fatal(err)
		}
		buf = buf[n:]
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// The document was exported before the ctl writes, so it carries the
	// old default names for vertex 0 and cell 1 and puts them back.
	if got := read9P(t, c, "topology/import"); got != "imported: 2 vertex names, 1 cell names, 1 edge weights, phase maturity\n" {
		t.Errorf("import result = %q", got)
	}
	if err := write9P(t, c, "topology/ctl", "name vertex 0 root"); err != nil {
		t.Fatal(err)
	}
	write9P(t, c, "topology/import", `{"schema":"nope"}`)
	if got := read9P(t, c, "topology/import"); !strings.HasPrefix(got, "error: schema") {
		t.Errorf("bad import result = %q", got)
	}

	want := srv.topology.ExportJSON()
	srv2 := newStatefulServer(t, path)
	if err := srv2.LoadState(); err != nil {
		t.Fatal(err)
	}
	if got := srv2.topology.ExportJSON(); got != want {
		t.Error("topology names, weights or phase did not survive a restart")
	}
	v := srv2.topology.Export().Vertices
	if v[0].Name != "root" || v[10].Name != "from-120c" || srv2.topology.Phase() != PhaseMaturity {
		t.Errorf("restored: %q %q %v", v[0].Name, v[10].Name, srv2.topology.Phase())
	}
}
