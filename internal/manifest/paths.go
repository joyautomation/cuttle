package manifest

import (
	"fmt"
	"sort"
)

// Hop is one link on a device's path back to the site root: the link (by
// index into Manifest.Links), and the device on the far side of it, nearer
// the root.
type Hop struct {
	Link   int    `json:"link"`
	LinkID string `json:"linkId"`
	Toward string `json:"toward"`
}

// LinkID is a link's stable name: its declared id, else its two ends.
func (m *Manifest) LinkID(i int) string {
	l := m.Links[i]
	if l.ID != "" {
		return l.ID
	}
	return fmt.Sprintf("%s~%s", l.A, l.B)
}

// Paths derives, for every device reachable from Site.Root, the chain of
// links back to the root, nearest the device first. Links declared down are
// not paths. The second result lists the devices no path reaches, sorted.
//
// Paths are computed, never declared: a site states its links once, and
// "everything behind this link" follows from them. Where the graph has more
// than one route the shortest (fewest hops) wins; alternative paths are a
// later refinement.
func (m *Manifest) Paths() (map[string][]Hop, []string) {
	paths := map[string][]Hop{}
	if m.Site.Root == "" {
		return paths, nil
	}
	if _, ok := m.Devices[m.Site.Root]; !ok {
		return paths, nil
	}
	type edge struct {
		link int
		to   string
	}
	adj := map[string][]edge{}
	for i, l := range m.Links {
		if l.Expect == "down" {
			continue
		}
		a, b := parseEnd(l.A), parseEnd(l.B)
		if a.pseudo || b.pseudo || a.dev == b.dev {
			continue
		}
		adj[a.dev] = append(adj[a.dev], edge{i, b.dev})
		adj[b.dev] = append(adj[b.dev], edge{i, a.dev})
	}
	paths[m.Site.Root] = nil
	queue := []string{m.Site.Root}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		next := adj[at]
		sort.SliceStable(next, func(i, j int) bool { return next[i].to < next[j].to })
		for _, e := range next {
			if _, seen := paths[e.to]; seen {
				continue
			}
			p := make([]Hop, 0, len(paths[at])+1)
			p = append(p, Hop{Link: e.link, LinkID: m.LinkID(e.link), Toward: at})
			p = append(p, paths[at]...)
			paths[e.to] = p
			queue = append(queue, e.to)
		}
	}
	var unreachable []string
	for id := range m.Devices {
		if _, ok := paths[id]; !ok {
			unreachable = append(unreachable, id)
		}
	}
	sort.Strings(unreachable)
	return paths, unreachable
}

// Behind returns the devices whose path to the root crosses link i: what
// goes dark when that link fails.
func Behind(paths map[string][]Hop, i int) []string {
	var out []string
	for id, p := range paths {
		for _, h := range p {
			if h.Link == i {
				out = append(out, id)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}
