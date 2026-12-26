package archive

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/deweysasser/notmuchui/internal/mail"
)

const (
	keepChanges = 100
	maxWaiting  = 20
	undoLine    = 500 // messages per line of a batch
)

// touched holds the messages that got or lost each tag, which undo needs.
type touched struct {
	Added   map[string][]string `json:"added"`
	Removed map[string][]string `json:"removed"`
}

func (a *Archive) changeFile(id string) string  { return a.path("changes/" + id + ".json") }
func (a *Archive) touchedFile(id string) string { return a.path("changes/" + id + ".ids") }

func (a *Archive) loadChanges() error {
	files, err := filepath.Glob(a.path("changes/*.json"))
	if err != nil {
		return err
	}
	slices.Sort(files)
	for _, f := range files {
		var c mail.Change
		if err := loadJSON(f, &c); err != nil {
			return err
		}
		if c.Busy() {
			c.Status = mail.Interrupted
			c.Error = "notmuchui was stopped while this was under way, so part of it may be missing."
			if err := saveJSON(f, c); err != nil {
				return err
			}
		}
		a.changes = append(a.changes, c)
		a.lastID = max(a.lastID, c.ID)
	}
	return nil
}

// update changes and stores one change.
func (a *Archive) update(id string, f func(*mail.Change)) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.changes {
		if a.changes[i].ID == id {
			f(&a.changes[i])
			return saveJSON(a.changeFile(id), a.changes[i])
		}
	}
	return fs.ErrNotExist
}

func (a *Archive) Changes(context.Context) ([]mail.Change, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := slices.Clone(a.changes)
	slices.Reverse(out)
	return out, nil
}

func (a *Archive) Change(_ context.Context, id string) (mail.Change, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.changes {
		if c.ID == id {
			return c, nil
		}
	}
	return mail.Change{}, mail.Missing("That change is not known any more.")
}

func (a *Archive) Apply(_ context.Context, who string, r mail.Request) (mail.Change, error) {
	r.Query = r.Query.Clean()
	expr, err := r.Query.ForChange()
	if err == nil {
		err = a.allowed(r.Tags, r.Confirmed)
	}
	if err == nil && r.Preview.UUID == "" {
		err = mail.Invalid("Look at the preview first.")
	}
	if err != nil {
		return mail.Change{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	waiting := 0
	for _, c := range a.changes {
		if c.Busy() {
			waiting++
		}
	}
	if waiting >= maxWaiting {
		return mail.Change{}, mail.Conflict("Too many changes are waiting. Try again when some are done.")
	}
	c := mail.Change{ID: a.newID(), Who: who, When: time.Now(), Query: r.Query, Tags: r.Tags,
		Status: mail.Waiting, Shown: r.Preview.Count}
	if err := saveJSON(a.changeFile(c.ID), c); err != nil {
		return c, err
	}
	a.changes = append(a.changes, c)
	a.prune()
	a.start(c.ID, func(ctx context.Context) error { return a.apply(ctx, c, expr, r.Preview) }, mail.Done)
	return c, nil
}

// prune forgets the oldest changes. The caller holds mu.
func (a *Archive) prune() {
	for len(a.changes) > keepChanges && !a.changes[0].Busy() {
		_ = os.Remove(a.touchedFile(a.changes[0].ID))
		_ = os.Remove(a.changeFile(a.changes[0].ID))
		a.changes = a.changes[1:]
	}
}

// start runs a change once those before it are done. It does not depend on
// the request that asked for it.
func (a *Archive) start(id string, f func(context.Context) error, end mail.Status) {
	a.jobs.Go(func() {
		a.work.Lock()
		defer a.work.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), changeTime)
		defer cancel()
		err := f(ctx)
		if err != nil {
			var known *mail.Error
			if !errors.As(err, &known) {
				a.log.Error().Err(err).Str("change", id).Msg("change failed")
			}
		}
		err = a.update(id, func(c *mail.Change) {
			c.Status, c.Error = end, ""
			if err != nil {
				c.Status, c.Error = mail.Failed, mail.AsError(err).Text
			}
		})
		if err != nil {
			a.log.Error().Err(err).Str("change", id).Msg("cannot store the state of a change")
		}
	})
}

func (a *Archive) apply(ctx context.Context, c mail.Change, expr string, p mail.Preview) error {
	if err := a.update(c.ID, func(c *mail.Change) { c.Status = mail.Running }); err != nil {
		return err
	}
	// Whatever arrived or changed after the preview is not touched.
	expr = "(and " + expr + " (lastmod * " + strconv.FormatUint(p.Revision, 10) + "))"
	now, err := a.revision(ctx, expr)
	if err != nil {
		return err
	}
	if now.UUID != p.UUID {
		return mail.Conflict("The index was rebuilt since the preview. Nothing was changed; start again.")
	}
	search := func(expr string) ([]string, error) {
		return a.list(ctx, "search", "--output=messages", "--format=json", exclude, sexp, "--", expr)
	}
	// Asked once: other programs may change messages from here on, which would
	// take them out of a second answer.
	matched, err := search(expr)
	if err != nil {
		return err
	}
	t := touched{Added: map[string][]string{}, Removed: map[string][]string{}}
	all := map[string]bool{}
	split := func(tag string) (with, without []string, err error) {
		tagged, err := search(mail.TagExpr(tag))
		has := map[string]bool{}
		for _, id := range tagged {
			has[id] = true
		}
		for _, id := range matched {
			if has[id] {
				with = append(with, id)
			} else {
				without = append(without, id)
			}
		}
		return with, without, err
	}
	for _, tag := range c.Tags.Add {
		if _, t.Added[tag], err = split(tag); err != nil {
			return err
		}
	}
	for _, tag := range c.Tags.Remove {
		if t.Removed[tag], _, err = split(tag); err != nil {
			return err
		}
	}
	for _, by := range []map[string][]string{t.Added, t.Removed} {
		for _, ids := range by {
			for _, id := range ids {
				all[id] = true
			}
		}
	}
	// Stored before anything changes, so that a crash can be undone.
	if err := saveJSON(a.touchedFile(c.ID), t); err != nil {
		return err
	}
	if err := a.update(c.ID, func(c *mail.Change) { c.Matched, c.Changed = len(matched), len(all) }); err != nil {
		return err
	}
	if len(all) == 0 {
		return nil
	}
	return a.tag(ctx, t, false)
}

func (a *Archive) Undo(_ context.Context, who, id string, confirmed bool) (mail.Change, error) {
	c, err := a.Change(context.Background(), id)
	if err == nil {
		err = a.allowed(mail.Tags{Add: c.Tags.Remove, Remove: c.Tags.Add}, confirmed)
	}
	if err != nil {
		return c, err
	}
	ok := false
	err = a.update(id, func(now *mail.Change) {
		if ok = now.CanUndo(); ok {
			now.Status, now.Error = mail.Undoing, ""
		}
		c = *now
	})
	if err != nil {
		return c, err
	}
	if !ok {
		return c, mail.Conflict("This change cannot be undone, or that is already under way.")
	}
	a.log.Info().Str("user", who).Str("change", id).Msg("undo")
	a.start(id, func(ctx context.Context) error {
		var t touched
		if err := loadJSON(a.touchedFile(id), &t); err != nil {
			return err
		}
		return a.tag(ctx, t, true)
	}, mail.Undone)
	return c, nil
}

// tag makes a change, or takes it back. It names the messages, so that what
// changes is what was stored. Each line has one tag: with an s-expression and
// several tags, notmuch 0.38.3 skips messages that do not need all of them.
func (a *Archive) tag(ctx context.Context, t touched, undo bool) error {
	batch := t.batch(undo)
	if len(batch) == 0 {
		return nil
	}
	_, err := a.run(ctx, batch, false, "tag", "--batch", sexp)
	return err
}

func (t touched) batch(undo bool) []byte {
	add, remove := t.Added, t.Removed
	if undo {
		add, remove = remove, add
	}
	var b bytes.Buffer
	lines := func(ids []string, tags mail.Tags) {
		ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return mail.CheckID(id) != nil })
		for part := range slices.Chunk(ids, undoLine) {
			b.WriteString(tags.Batch() + " -- " + anyID(part) + "\n")
		}
	}
	for tag, ids := range remove {
		lines(ids, mail.Tags{Remove: []string{tag}})
	}
	for tag, ids := range add {
		lines(ids, mail.Tags{Add: []string{tag}})
	}
	return b.Bytes()
}
