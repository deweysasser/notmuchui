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
	// Another version of notmuch may see them differently.
	a.check(ctx, a.rules)
	return a.writeRules(a.rules)
}

// check fills in what is not stored: the matches, and rules that broke.
func (a *Archive) check(ctx context.Context, rules []mail.Rule) {
	exprs := make([]string, len(rules))
	for i := range rules {
		e, err := rules[i].Query.ForChange()
		if err != nil {
			e = "(and" // counts fails, and the loop below says why
		}
		exprs[i] = e
	}
	if counts, err := a.counts(ctx, exprs); err == nil {
		for i := range rules {
			rules[i].Matches, rules[i].Broken = counts[i], ""
		}
		return
	}
	for i := range rules {
		r := &rules[i]
		r.Matches, r.Broken = 0, ""
		_, err := r.Query.ForChange()
		if err == nil {
			r.Matches, err = a.count(ctx, exprs[i])
		}
		if err != nil {
			r.Broken = mail.AsError(err).Text
		}
	}
}

func (a *Archive) Rules(ctx context.Context) ([]mail.Rule, error) {
	a.mu.Lock()
	rules := slices.Clone(a.rules)
	a.mu.Unlock()
	a.check(ctx, rules)
	return rules, ctx.Err()
}

func (a *Archive) SaveRule(ctx context.Context, who string, r mail.Rule, confirmed bool) (mail.Rule, error) {
	r.Query = r.Query.Clean()
	r.Name = strings.Join(strings.Fields(r.Name), " ")
	if r.Name == "" || len(r.Name) > 200 || mail.CheckID(r.Name) != nil {
		return r, mail.Invalid("Give the rule a name of up to 200 characters.")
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
		// allowed: the site's settings may have changed since it was saved.
		if !r.On || r.Broken != "" || err != nil || a.allowed(r.Tags, true) != nil {
			continue
		}
		b.WriteString(r.Tags.Batch() + " -- " + mail.Phrase("sexp", a.onNew(expr)) + "\n")
	}
	return save(a.info.RulesFile, 0o640, []byte(b.String()))
}
