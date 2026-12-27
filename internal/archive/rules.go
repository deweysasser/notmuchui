package archive

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/deweysasser/notmuchui/internal/mail"
)

const maxRules = 1000

func (a *Archive) loadRules(ctx context.Context) error {
	err := loadJSON(a.path("rules.json"), &a.rules)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Older versions kept conditions as they were typed, such as "-tag:x".
	for i := range a.rules {
		a.rules[i].Query = a.rules[i].Query.Split()
	}
	// Another version of notmuch, or other settings, may see them differently.
	// If that cannot be told now, the old file stays.
	if err := a.check(ctx, a.rules); err != nil {
		return err
	}
	return a.writeRules(a.rules)
}

// check fills in how many messages each rule matches, and which rules cannot be
// used. It gives an error if the archive does not answer, which says nothing
// about the rules.
func (a *Archive) check(ctx context.Context, rules []mail.Rule) error {
	var good []*mail.Rule
	var exprs []string
	for i := range rules {
		r := &rules[i]
		r.Matches, r.Broken = 0, ""
		e, err := r.Query.ForChange()
		if err == nil {
			err = a.allowed(r.Tags, true)
		}
		if err != nil {
			r.Broken = mail.AsError(err).Text
			continue
		}
		good, exprs = append(good, r), append(exprs, e)
	}
	if counts, err := a.counts(ctx, exprs); err == nil {
		for i, n := range counts {
			good[i].Matches = n
		}
		return nil
	}
	for i, r := range good {
		var err error
		if r.Matches, err = a.count(ctx, exprs[i]); err == nil {
			continue
		}
		// It is the rule's fault only if other queries work and it fails again.
		if _, err := a.count(ctx, "()"); err != nil {
			return err
		}
		if r.Matches, err = a.count(ctx, exprs[i]); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r.Broken = mail.AsError(err).Text
		}
	}
	return nil
}

func (a *Archive) Rules(ctx context.Context) ([]mail.Rule, error) {
	a.mu.Lock()
	rules := slices.Clone(a.rules)
	a.mu.Unlock()
	if err := a.check(ctx, rules); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	changed := false
	for _, r := range rules {
		if i := index(a.rules, r.ID); i >= 0 && a.rules[i].When.Equal(r.When) && a.rules[i].Broken != r.Broken {
			a.rules[i].Broken = r.Broken
			changed = true
		}
	}
	if changed {
		return rules, a.storeRules(a.rules)
	}
	return rules, nil
}

func (a *Archive) SaveRule(ctx context.Context, who string, r mail.Rule, confirmed bool) (mail.Rule, error) {
	r.Query = r.Query.Split()
	var err error
	if r.Name, err = mail.CheckName(r.Name); err != nil {
		return r, err
	}
	expr, err := r.Query.ForChange()
	if err == nil {
		err = a.allowed(r.Tags, confirmed)
	}
	if err == nil {
		r.Matches, err = a.count(ctx, a.onNew(expr))
	}
	if err == nil {
		r.Matches, err = a.count(ctx, expr)
	}
	if err != nil {
		return r, err
	}
	r.Broken, r.Who, r.When = "", who, time.Now()

	a.mu.Lock()
	defer a.mu.Unlock()
	rules := slices.Clone(a.rules)
	if r.ID == "" {
		// The same form sent twice makes one rule.
		for _, old := range rules {
			if old.Name == r.Name && old.Same(r) {
				r.ID = old.ID
			}
		}
	}
	if r.ID == "" {
		if len(rules) >= maxRules {
			return r, mail.Invalid("There are too many rules.")
		}
		r.ID = a.newID()
		rules = append(rules, r)
	} else {
		i := index(rules, r.ID)
		if i < 0 {
			return r, mail.Missing("That rule does not exist any more.")
		}
		rules[i] = r
	}
	return r, a.storeRules(rules)
}

func (a *Archive) MoveRule(_ context.Context, id string, by int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	rules := slices.Clone(a.rules)
	i := index(rules, id)
	if i < 0 {
		return mail.Missing("That rule does not exist any more.")
	}
	r := rules[i]
	rules = slices.Delete(rules, i, i+1)
	to := min(max(i+max(min(by, maxRules), -maxRules), 0), len(rules))
	return a.storeRules(slices.Insert(rules, to, r))
}

func (a *Archive) DeleteRule(_ context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	i := index(a.rules, id)
	if i < 0 {
		return mail.Missing("That rule does not exist any more.")
	}
	return a.storeRules(slices.Delete(slices.Clone(a.rules), i, i+1))
}

func (a *Archive) Impact(ctx context.Context, ids []string) (mail.Impact, error) {
	a.mu.Lock()
	rules := slices.Clone(a.rules)
	a.mu.Unlock()
	for _, id := range ids {
		if index(rules, id) < 0 {
			return mail.Impact{}, mail.Missing("One of these rules does not exist any more.")
		}
	}
	var out mail.Impact
	matches, changes := "(or", "(or"
	for _, r := range rules {
		expr, err := r.Query.ForChange()
		if len(ids) > 0 && !slices.Contains(ids, r.ID) || r.Broken != "" || err != nil {
			continue
		}
		out.Rules++
		matches += " " + expr
		changes += " (and " + expr + " (or"
		for _, t := range r.Tags.Add {
			changes += " (not " + mail.TagExpr(t) + ")"
		}
		for _, t := range r.Tags.Remove {
			changes += " " + mail.TagExpr(t)
		}
		changes += "))"
	}
	if out.Rules == 0 {
		return out, nil
	}
	n, err := a.counts(ctx, []string{matches + ")", changes + ")"})
	if err != nil {
		return out, err
	}
	out.Messages, out.Changes = n[0], n[1]
	return out, nil
}

func index(rules []mail.Rule, id string) int {
	return slices.IndexFunc(rules, func(r mail.Rule) bool { return r.ID == id })
}

// storeRules writes both files. The caller holds mu.
func (a *Archive) storeRules(rules []mail.Rule) error {
	if err := saveJSON(a.path("rules.json"), rules); err != nil {
		return err
	}
	a.rules = rules
	return a.writeRules(rules)
}

func (a *Archive) onNew(expr string) string {
	return "(and " + mail.TagExpr(a.cfg.NewTag) + " " + expr + ")"
}

// writeRules writes the file for `notmuch tag --batch`. The s-expression is
// inside an ordinary query, because with --query=sexp notmuch 0.38.3 skips
// messages that do not need all of a rule's tags changed.
func (a *Archive) writeRules(rules []mail.Rule) error {
	var b strings.Builder
	b.WriteString("# Written by notmuchui; changes made here are lost.\n")
	b.WriteString("# Run after indexing: notmuch tag --batch --input=THIS_FILE\n")
	for _, r := range rules {
		expr, err := r.Query.ForChange()
		if !r.On || r.Broken != "" || err != nil {
			continue
		}
		b.WriteString(r.Tags.Batch() + " -- " + mail.Sexp(a.onNew(expr)) + "\n")
	}
	return save(a.info.RulesFile, 0o640, []byte(b.String()))
}
