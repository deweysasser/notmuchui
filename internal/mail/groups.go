package mail

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// Group is about rules that are alike but for one condition, so that Combine
// makes a simple rule of them.
type Group struct {
	Rules []int // positions, in order
	Terms []int // where the condition is that differs, in the query of each
}

// Groups finds rules that do the same, are all on or all off, and differ in
// one condition. A rule is in one group at most, the largest it fits in.
func Groups(rules []Rule) []Group {
	found := map[string]*Group{}
	var keys []string // in the order of the rules
	for i, r := range rules {
		if r.Broken != "" {
			continue
		}
		for n, t := range r.Query {
			if t.Text == "*" || !closed(t.Text) {
				continue // Combine refuses it, or it is no condition
			}
			rest := slices.Delete(slices.Clone(r.Query), n, n+1)
			slices.SortFunc(rest, func(a, b Term) int {
				if a.Not != b.Not {
					if a.Not {
						return 1
					}
					return -1
				}
				return strings.Compare(a.Text, b.Text)
			})
			k, _ := json.Marshal([]any{rest, slices.Sorted(slices.Values(r.Tags.Add)), slices.Sorted(slices.Values(r.Tags.Remove)), r.On})
			key := string(k)
			g := found[key]
			if g == nil {
				g = &Group{}
				found[key] = g
				keys = append(keys, key)
			}
			if !slices.Contains(g.Rules, i) {
				g.Rules, g.Terms = append(g.Rules, i), append(g.Terms, n)
			}
		}
	}
	var out []Group
	used := make([]bool, len(rules))
	for {
		var best Group
		for _, k := range keys {
			var g Group
			for j, i := range found[k].Rules {
				if !used[i] {
					g.Rules, g.Terms = append(g.Rules, i), append(g.Terms, found[k].Terms[j])
				}
			}
			*found[k] = g
			if len(g.Rules) > len(best.Rules) {
				best = g
			}
		}
		if len(best.Rules) < 2 {
			return out
		}
		for _, i := range best.Rules {
			used[i] = true
		}
		out = append(out, best)
	}
}

// Same tells whether two rules do the same to the same mail, in whatever order
// their conditions and tags are. It compares what is written, so it does not
// see that different conditions happen to match the same.
func (r Rule) Same(o Rule) bool {
	return sameSet(plainTags(r.Query), plainTags(o.Query)) && sameSet(r.Tags.Add, o.Tags.Add) && sameSet(r.Tags.Remove, o.Tags.Remove)
}

var quotedTag = regexp.MustCompile(`^tag:"([\pL\pN_-]+)"$`)

// plainTags writes tag:"x" as tag:x, which is the same. With words of a
// subject, for example, quotes make a difference.
func plainTags(q Query) []Term {
	out := q.Clean()
	for i := range out {
		out[i].Text = quotedTag.ReplaceAllString(out[i].Text, "tag:$1")
	}
	return out
}

func sameSet[T comparable](a, b []T) bool {
	in := func(a, b []T) bool {
		return !slices.ContainsFunc(a, func(x T) bool { return !slices.Contains(b, x) })
	}
	return in(a, b) && in(b, a)
}
