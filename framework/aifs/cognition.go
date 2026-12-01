package aifs

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// Inference and attention over the knowledge graph.
//
// Both are deliberately small versions of their OpenCog namesakes:
//
//   - Infer is forward-chaining deduction over InheritanceLink only.
//   - Attention is a short-term importance (STI) value per atom that is
//     raised by use, spreads to neighbours and decays, in the spirit of
//     ECAN but without its economics (no rent, wages or long-term value).

const (
	// deductionDiscount lowers confidence at every inference step, so a
	// conclusion is never as certain as the premises it came from.
	deductionDiscount = 0.9
	// defaultInferLimit bounds how many links one Infer call may add.
	defaultInferLimit = 1000

	stiDecay  = 0.9 // fraction of importance an atom keeps per tick
	stiSpread = 0.2 // fraction of the kept importance passed to neighbours
	stiFloor  = 1e-3
)

// Infer derives new InheritanceLinks by deduction until nothing new follows
// or limit links were added (limit <= 0 means the default):
//
//	A -> B, B -> C  |-  A -> C
//
// The strength is sAB*sBC. That is the part of PLN's deduction formula that
// goes through B; the full formula adds a term for A reaching C by other
// routes, which needs term probabilities this graph does not hold, so the
// result is a lower bound. Confidence is cAB*cBC*deductionDiscount.
//
// A conclusion is only added when no link between the two atoms exists
// yet. Existing links are never revised by inference: re-deriving the same
// conclusion is not new evidence, and counting it would inflate confidence
// every time Infer ran.
func (g *KnowledgeGraph) Infer(limit int) int {
	if limit <= 0 {
		limit = defaultInferLimit
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	type pair struct{ from, to uint64 }
	have := make(map[pair]bool)
	for _, l := range g.byType[InheritanceLink] {
		if len(l.Outgoing) == 2 {
			have[pair{l.Outgoing[0], l.Outgoing[1]}] = true
		}
	}
	added := 0
	for progress := true; progress && added < limit; {
		progress = false
		// The slice grows as conclusions are added; iterating by index
		// picks them up for multi-step chains.
		links := g.byType[InheritanceLink]
		for i := 0; i < len(links) && added < limit; i++ {
			ab := links[i]
			if len(ab.Outgoing) != 2 {
				continue
			}
			a, b := ab.Outgoing[0], ab.Outgoing[1]
			for _, bc := range g.incoming[b] {
				if bc.Type != InheritanceLink || len(bc.Outgoing) != 2 || bc.Outgoing[0] != b {
					continue
				}
				c := bc.Outgoing[1]
				if c == a || have[pair{a, c}] {
					continue
				}
				tv := TruthValue{
					Strength:   ab.TV.Strength * bc.TV.Strength,
					Confidence: ab.TV.Confidence * bc.TV.Confidence * deductionDiscount,
				}
				atom := &Atom{ID: g.nextID, Type: InheritanceLink, Outgoing: []uint64{a, c}, TV: tv, Inferred: true}
				g.nextID++
				g.atoms[atom.ID] = atom
				g.byType[InheritanceLink] = append(g.byType[InheritanceLink], atom)
				g.incoming[a] = append(g.incoming[a], atom)
				g.incoming[c] = append(g.incoming[c], atom)
				have[pair{a, c}] = true
				added++
				progress = true
				if added >= limit {
					break
				}
			}
			links = g.byType[InheritanceLink]
		}
	}
	return added
}

// Stimulate raises an atom's short-term importance.
func (g *KnowledgeGraph) Stimulate(id uint64, amount float64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	a, ok := g.atoms[id]
	if !ok {
		return fmt.Errorf("atom %d does not exist", id)
	}
	a.STI += amount
	return nil
}

// neighbours returns the atoms importance flows to: for a link its
// targets, and for any atom the links that mention it.
func (g *KnowledgeGraph) neighbours(a *Atom) []*Atom {
	var out []*Atom
	for _, id := range a.Outgoing {
		if t, ok := g.atoms[id]; ok {
			out = append(out, t)
		}
	}
	return append(out, g.incoming[a.ID]...)
}

// Tick advances attention one step: every atom's importance decays, and a
// share of what is left spreads evenly to its neighbours.
func (g *KnowledgeGraph) Tick() {
	g.mu.Lock()
	defer g.mu.Unlock()
	next := make(map[uint64]float64, len(g.atoms))
	for _, a := range g.atoms {
		if a.STI == 0 {
			continue
		}
		kept := a.STI * stiDecay
		nbrs := g.neighbours(a)
		if len(nbrs) == 0 {
			next[a.ID] += kept
			continue
		}
		share := kept * stiSpread
		next[a.ID] += kept - share
		for _, n := range nbrs {
			next[n.ID] += share / float64(len(nbrs))
		}
	}
	for _, a := range g.atoms {
		a.STI = next[a.ID]
		if a.STI < stiFloor {
			a.STI = 0
		}
	}
}

// Focus returns the n most important atoms, most important first.
func (g *KnowledgeGraph) Focus(n int) []*Atom {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var hot []*Atom
	for _, a := range g.atoms {
		if a.STI > 0 {
			hot = append(hot, a)
		}
	}
	sort.Slice(hot, func(i, j int) bool {
		if hot[i].STI != hot[j].STI {
			return hot[i].STI > hot[j].STI
		}
		return hot[i].ID < hot[j].ID
	})
	if len(hot) > n {
		hot = hot[:n]
	}
	return hot
}

// Describe renders an atom with names instead of IDs, e.g.
// (InheritanceLink Cat Animal <0.950, 0.800>).
func (g *KnowledgeGraph) Describe(a *Atom) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.describe(a)
}

func (g *KnowledgeGraph) describe(a *Atom) string {
	if a.IsNode() {
		return a.Name
	}
	parts := make([]string, 0, len(a.Outgoing))
	for _, id := range a.Outgoing {
		if t, ok := g.atoms[id]; ok {
			if t.IsNode() {
				parts = append(parts, t.Name)
			} else {
				parts = append(parts, g.describe(t))
			}
		}
	}
	mark := ""
	if a.Inferred {
		mark = " inferred"
	}
	return fmt.Sprintf("(%s %s %s%s)", a.Type, strings.Join(parts, " "), a.TV, mark)
}

// words splits text into lower-case words.
func words(text string) map[string]bool {
	set := make(map[string]bool)
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-'
	}) {
		set[w] = true
	}
	return set
}

// Attend is what the graph does when a question is asked: concepts the
// text mentions by name are stimulated, attention advances one tick, and
// the links about those concepts are returned as readable facts, the most
// important first, at most limit of them.
func (g *KnowledgeGraph) Attend(text string, limit int) []string {
	mentioned := make(map[uint64]bool)
	g.mu.Lock()
	seen := words(text)
	for _, a := range g.atoms {
		if a.IsNode() && a.Type != VariableNode && seen[strings.ToLower(a.Name)] {
			a.STI++
			mentioned[a.ID] = true
		}
	}
	g.mu.Unlock()
	if len(mentioned) == 0 {
		return nil
	}
	g.Tick()

	g.mu.RLock()
	defer g.mu.RUnlock()
	var links []*Atom
	added := make(map[uint64]bool)
	for id := range mentioned {
		for _, l := range g.incoming[id] {
			if !added[l.ID] {
				added[l.ID] = true
				links = append(links, l)
			}
		}
	}
	sort.Slice(links, func(i, j int) bool {
		if links[i].STI != links[j].STI {
			return links[i].STI > links[j].STI
		}
		if links[i].TV.Confidence != links[j].TV.Confidence {
			return links[i].TV.Confidence > links[j].TV.Confidence
		}
		return links[i].ID < links[j].ID
	})
	if len(links) > limit {
		links = links[:limit]
	}
	facts := make([]string, len(links))
	for i, l := range links {
		facts[i] = g.describe(l)
	}
	return facts
}

// AttentionReport lists the atoms in focus, one per line: id, importance
// and the atom.
func (g *KnowledgeGraph) AttentionReport(n int) string {
	var b strings.Builder
	for _, a := range g.Focus(n) {
		fmt.Fprintf(&b, "%d\t%.3f\t%s\n", a.ID, a.STI, g.Describe(a))
	}
	return b.String()
}
