package router

import (
	"sort"
	"strings"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// BlanketClose is one result body used to close several items, and how many of
// them it does not appear to address.
type BlanketClose struct {
	Prefix      string   // first blanketPrefixLen runes of the shared result
	Items       []string // ids closed with it
	Unaddressed []string // ids whose id AND title appear nowhere in the full result
}

const blanketPrefixLen = 120

// SharedBlanketCloses finds result bodies that closed more than maxPerBody items.
//
// A35: a close is not "resolved" because it carries a body. One status report
// cannot be the specific resolution of 24 distinct requests, so the claim
// (item resolved) is scoped to what the body actually names: an item whose id
// and title never occur in it is listed as unaddressed. This flags candidates
// for a human; it cannot prove a close was wrong (a real document may answer
// neighbors it does not name).
func SharedBlanketCloses(items []routerstore.Item, maxPerBody int) []BlanketClose {
	type grp struct {
		items []routerstore.Item
	}
	groups := map[string]*grp{}
	for _, it := range items {
		if it.Status != "closed" {
			continue
		}
		res := strings.TrimSpace(it.Result)
		if res == "" {
			continue
		}
		r := []rune(res)
		if len(r) > blanketPrefixLen {
			r = r[:blanketPrefixLen]
		}
		k := string(r)
		g := groups[k]
		if g == nil {
			g = &grp{}
			groups[k] = g
		}
		g.items = append(g.items, it)
	}
	var out []BlanketClose
	for k, g := range groups {
		if len(g.items) <= maxPerBody {
			continue
		}
		b := BlanketClose{Prefix: k}
		for _, it := range g.items {
			b.Items = append(b.Items, it.ID)
			// Each item is checked against its OWN result: bodies that share a
			// prefix can still differ after it.
			lower := strings.ToLower(it.Result)
			named := strings.Contains(it.Result, it.ID) ||
				(strings.TrimSpace(it.Title) != "" && strings.Contains(lower, strings.ToLower(strings.TrimSpace(it.Title))))
			if !named {
				b.Unaddressed = append(b.Unaddressed, it.ID)
			}
		}
		sort.Strings(b.Items)
		sort.Strings(b.Unaddressed)
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].Items) != len(out[j].Items) {
			return len(out[i].Items) > len(out[j].Items)
		}
		return out[i].Prefix < out[j].Prefix
	})
	return out
}
