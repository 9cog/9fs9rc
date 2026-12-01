package aifs

import (
	"math"
	"strings"
	"testing"
)

func mustExec(t *testing.T, g *KnowledgeGraph, cmds ...string) {
	t.Helper()
	for _, c := range cmds {
		if _, err := g.Exec(c); err != nil {
			t.Fatalf("Exec(%q): %v", c, err)
		}
	}
}

// chain builds Cat(1) -> Mammal(2) -> Animal(3) -> Thing(4).
func chain(t *testing.T) *KnowledgeGraph {
	g := NewKnowledgeGraph()
	mustExec(t, g,
		"node ConceptNode Cat", "node ConceptNode Mammal", "node ConceptNode Animal", "node ConceptNode Thing",
		"link InheritanceLink 1 2 tv 0.9 0.8",
		"link InheritanceLink 2 3 tv 0.8 0.5",
		"link InheritanceLink 3 4 tv 1.0 0.9",
	)
	return g
}

func findLink(g *KnowledgeGraph, from, to uint64) *Atom {
	for _, l := range g.GetByType(InheritanceLink) {
		if l.Outgoing[0] == from && l.Outgoing[1] == to {
			return l
		}
	}
	return nil
}

func TestInferDeduction(t *testing.T) {
	g := chain(t)
	// Three premises in a chain give three conclusions: 1->3, 2->4, 1->4.
	if n := g.Infer(0); n != 3 {
		t.Fatalf("Infer added %d links, want 3", n)
	}
	catAnimal := findLink(g, 1, 3)
	if catAnimal == nil || !catAnimal.Inferred {
		t.Fatalf("Cat -> Animal not inferred: %v", catAnimal)
	}
	if got, want := catAnimal.TV.Strength, 0.9*0.8; math.Abs(got-want) > 1e-12 {
		t.Errorf("strength = %v, want %v", got, want)
	}
	if got, want := catAnimal.TV.Confidence, 0.8*0.5*deductionDiscount; math.Abs(got-want) > 1e-12 {
		t.Errorf("confidence = %v, want %v", got, want)
	}
	// A conclusion is never more certain than its premises.
	for _, l := range g.GetByType(InheritanceLink) {
		if l.Inferred && l.TV.Confidence >= 0.5 {
			t.Errorf("inferred link %v is more confident than its weakest premise", l)
		}
	}
	// Running it again finds nothing and changes nothing.
	before := *catAnimal
	if n := g.Infer(0); n != 0 {
		t.Errorf("second Infer added %d links", n)
	}
	if catAnimal.TV != before.TV {
		t.Errorf("repeat inference changed the truth value: %v -> %v", before.TV, catAnimal.TV)
	}
	if !strings.Contains(g.Stats(), "inferred: 3") {
		t.Errorf("stats:\n%s", g.Stats())
	}
}

func TestInferEdgeCases(t *testing.T) {
	// A cycle must terminate and must not conclude that A inherits from A.
	g := NewKnowledgeGraph()
	mustExec(t, g, "node ConceptNode A", "node ConceptNode B",
		"link InheritanceLink 1 2", "link InheritanceLink 2 1")
	if n := g.Infer(0); n != 0 {
		t.Errorf("cycle produced %d conclusions", n)
	}

	// The limit is respected.
	g = chain(t)
	if n := g.Infer(1); n != 1 {
		t.Errorf("Infer(1) added %d", n)
	}

	// Other link types are not treated as transitive.
	g = NewKnowledgeGraph()
	mustExec(t, g, "node ConceptNode A", "node ConceptNode B", "node ConceptNode C",
		"link SimilarityLink 1 2", "link SimilarityLink 2 3")
	if n := g.Infer(0); n != 0 {
		t.Errorf("SimilarityLink chain produced %d conclusions", n)
	}

	// Stating a fact that was only inferred replaces the guess.
	g = chain(t)
	g.Infer(0)
	mustExec(t, g, "link InheritanceLink 1 3 tv 0.99 0.95")
	l := findLink(g, 1, 3)
	if l.Inferred || l.TV != (TruthValue{0.99, 0.95}) {
		t.Errorf("asserted link = %+v", l)
	}
	if len(g.GetByType(InheritanceLink)) != 6 {
		t.Errorf("assertion duplicated the link: %d links", len(g.GetByType(InheritanceLink)))
	}
}

func TestAttentionSpreadsAndDecays(t *testing.T) {
	g := chain(t)
	mustExec(t, g, "stimulate 1 10")
	if f := g.Focus(5); len(f) != 1 || f[0].ID != 1 {
		t.Fatalf("focus = %v", f)
	}
	total := func() float64 {
		sum := 0.0
		for _, a := range g.atoms {
			sum += a.STI
		}
		return sum
	}
	g.Tick()
	// One tick: the total shrinks by the decay, and Cat's only neighbour
	// (the Cat->Mammal link) gets the share Cat passed on.
	if got := total(); math.Abs(got-10*stiDecay) > 1e-9 {
		t.Errorf("total importance after a tick = %v, want %v", got, 10*stiDecay)
	}
	link := findLink(g, 1, 2)
	if math.Abs(link.STI-10*stiDecay*stiSpread) > 1e-9 {
		t.Errorf("link importance = %v", link.STI)
	}
	if g.atoms[3].STI != 0 {
		t.Errorf("importance jumped two hops in one tick")
	}
	g.Tick()
	if g.atoms[2].STI <= 0 {
		t.Error("importance did not reach Mammal after two ticks")
	}
	// Left alone, attention fades to nothing.
	for i := 0; i < 200; i++ {
		g.Tick()
	}
	if f := g.Focus(5); len(f) != 0 {
		t.Errorf("focus after long idle = %v", f)
	}
	for _, bad := range []string{"stimulate", "stimulate 99", "stimulate 1 -1", "stimulate x", "tick now", "infer 0", "infer x"} {
		if _, err := g.Exec(bad); err == nil {
			t.Errorf("Exec(%q) succeeded", bad)
		}
	}
}

func TestAttend(t *testing.T) {
	g := chain(t)
	g.Infer(0)
	if facts := g.Attend("what is the weather like?", 10); facts != nil {
		t.Errorf("unrelated question produced facts: %v", facts)
	}
	// Matching is by whole word, whatever the case or punctuation.
	if facts := g.Attend("concatenate these strings", 10); facts != nil {
		t.Errorf("substring matched a concept: %v", facts)
	}
	facts := g.Attend("Is a CAT, by any chance, a thing?", 10)
	joined := strings.Join(facts, "\n")
	for _, want := range []string{"(InheritanceLink Cat Mammal <0.900, 0.800>)", "(InheritanceLink Cat Thing", "inferred)"} {
		if !strings.Contains(joined, want) {
			t.Errorf("facts missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "Mammal Animal") {
		t.Errorf("fact about unmentioned concepts included:\n%s", joined)
	}
	if got := g.Attend("cat thing", 2); len(got) != 2 {
		t.Errorf("limit ignored: %d facts", len(got))
	}
	if f := g.Focus(1); len(f) != 1 || (f[0].Name != "Cat" && f[0].Name != "Thing") {
		t.Errorf("mentioned concepts are not in focus: %v", f)
	}
}

// The knowledge graph reaches the model: a question about a known concept
// carries the relevant facts, and one about nothing known carries none.
func TestAskCarriesFacts(t *testing.T) {
	srv, backend := newTestServer(t)
	tree := FSTree(srv)
	kctl := tree.Children["knowledge"].Children["ctl"]
	if err := kctl.WriteFn("node ConceptNode Cat\nnode ConceptNode Animal\nlink InheritanceLink 1 2 tv 0.95 0.8\n"); err != nil {
		t.Fatal(err)
	}
	_, dir := cloneSession(t, tree, "alice")
	if err := dir.Children["ctl"].WriteFn("hello there"); err != nil {
		t.Fatal(err)
	}
	if err := dir.Children["ctl"].WriteFn("tell me about my cat"); err != nil {
		t.Fatal(err)
	}
	for _, m := range backend.seen[0] {
		if m.Role == "system" {
			t.Errorf("unrelated question got a system message: %q", m.Content)
		}
	}
	second := backend.seen[1]
	if second[0].Role != "system" || !strings.Contains(second[0].Content, "(InheritanceLink Cat Animal <0.950, 0.800>)") {
		t.Errorf("facts missing from the request: %+v", second[0])
	}
	// Facts accompany the request but are not stored in the conversation.
	if hist := dir.Children["history"].ReadFn(); strings.Contains(hist, "InheritanceLink") {
		t.Errorf("facts leaked into history:\n%s", hist)
	}
	if got := tree.Children["knowledge"].Children["attention"].ReadFn(); !strings.Contains(got, "Cat") {
		t.Errorf("attention = %q", got)
	}
}
