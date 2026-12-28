package archive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/stats"
)

const (
	keepChanges = 100
	maxWaiting  = 20
	undoLine    = 500 // messages per line of a batch
)

// touched holds the messages of one step that got or lost each tag, which undo
// needs. The journal of a change has one per line.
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
		if err := loadJSON(f, &c); err != nil || c.ID+".json" != filepath.Base(f) {
			// Not worth losing the archive for.
			a.log.Error().Err(err).Str("file", f).Msg("a damaged change is set aside")
			if err := os.Rename(f, f+".bad"); err != nil {
				return err
			}
			continue
		}
		if c.Busy() {
			kind := "change"
			if c.Status == mail.Undoing {
				kind = "undo"
			}
			interrupted(&c)
			stats.Count("changes", 1, stats.T("kind", kind), stats.T("status", string(c.Status)))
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

func (a *Archive) Apply(ctx context.Context, who string, r mail.Request) (mail.Change, error) {
	c, err := a.ApplyAll(ctx, who, []mail.Request{r})
	if err != nil {
		return mail.Change{}, err
	}
	return c[0], nil
}

func (a *Archive) ApplyAll(_ context.Context, who string, requests []mail.Request) ([]mail.Change, error) {
	if len(requests) == 0 || len(requests) > mail.MaxRequests {
		return nil, mail.Invalid("Ask for 1 to %d changes at once.", mail.MaxRequests)
	}
	requests = slices.Clone(requests)
	exprs := make([]string, len(requests))
	for i := range requests {
		r := &requests[i]
		r.Query = r.Query.Clean()
		var err error
		if exprs[i], err = r.Query.ForChange(); err == nil {
			err = a.allowed(r.Tags, r.Confirmed)
		}
		if err == nil && r.Preview.UUID == "" {
			err = mail.Invalid("Look at the preview first.")
		}
		if err != nil {
			return nil, err
		}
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
		return nil, mail.Conflict("Too many changes are waiting. Try again when some are done.")
	}
	batch := make([]mail.Change, len(requests))
	for i, r := range requests {
		batch[i] = mail.Change{ID: a.newID(), Who: who, When: time.Now(), Query: r.Query, Tags: r.Tags,
			Status: mail.Waiting, Shown: r.Preview.Count}
		if err := saveJSON(a.changeFile(batch[i].ID), batch[i]); err != nil {
			for _, c := range batch[:i] {
				_ = os.Remove(a.changeFile(c.ID))
			}
			return nil, err
		}
	}
	a.changes = append(a.changes, batch...)
	a.prune()
	a.jobs.Go(func() {
		a.work.Lock()
		defer a.work.Unlock()
		matched, failed := make([][]string, len(batch)), make([]error, len(batch))
		for i, c := range batch {
			if failed[i] = errStopped; !a.stopping() {
				matched[i], failed[i] = a.match(a.ctx, c, exprs[i], requests[i].Preview)
			}
		}
		for i, c := range batch {
			a.finish(c.ID, func(ctx context.Context) error {
				if failed[i] != nil {
					return failed[i]
				}
				return a.apply(ctx, c, matched[i])
			}, mail.Done)
		}
	})
	return slices.Clone(batch), nil
}

// prune forgets the oldest changes. The caller holds mu.
func (a *Archive) prune() {
	for len(a.changes) > keepChanges && !a.changes[0].Busy() {
		_ = os.Remove(a.touchedFile(a.changes[0].ID))
		_ = os.Remove(a.changeFile(a.changes[0].ID))
		a.changes = a.changes[1:]
	}
}

var errStopped = errors.New("stopped")

// start runs a change once those before it are done. It does not depend on
// the request that asked for it.
func (a *Archive) start(id string, f func(context.Context) error, end mail.Status) {
	a.jobs.Go(func() {
		a.work.Lock()
		defer a.work.Unlock()
		a.finish(id, f, end)
	})
}

// finish runs a change and stores how it ended. The caller holds work.
func (a *Archive) finish(id string, f func(context.Context) error, end mail.Status) {
	err := a.ctx.Err()
	if err == nil && !a.stopping() {
		err = f(a.ctx)
	} else {
		err = errStopped
	}
	var known *mail.Error
	if err != nil && !errors.As(err, &known) && !a.stopping() {
		a.log.Error().Err(err).Str("change", id).Msg("change failed")
	}
	var status mail.Status
	err = a.update(id, func(c *mail.Change) {
		switch {
		case err == nil:
			c.Status, c.Error = end, ""
		case errors.Is(err, errStopped) || a.ctx.Err() != nil:
			interrupted(c)
		default:
			c.Status, c.Error = mail.Failed, mail.AsError(err).Text
		}
		status = c.Status
	})
	kind := "change"
	if end == mail.Undone {
		kind = "undo"
	}
	if status != "" {
		stats.Count("changes", 1, stats.T("kind", kind), stats.T("status", string(status)))
	}
	if err != nil {
		a.log.Error().Err(err).Str("change", id).Msg("cannot store the state of a change")
	}
}

// interrupted marks a change that notmuchui did not finish.
func interrupted(c *mail.Change) {
	c.Error = "notmuchui was stopped while this was under way, so part of it may be missing."
	if c.Status == mail.Undoing {
		c.Error = "notmuchui was stopped while undoing this. Undo it again to finish."
	} else if c.Changed == 0 {
		c.Error = "notmuchui was stopped before this began. Nothing was changed."
	}
	c.Status = mail.Interrupted
}

func (a *Archive) stopping() bool {
	select {
	case <-a.stop:
		return true
	default:
		return false
	}
}

// search returns the IDs of messages, for changes, which may take long.
func (a *Archive) search(ctx context.Context, expr string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, changeTime)
	defer cancel()
	out, err := a.run(ctx, nil, false, "search", "--output=messages", "--format=json", exclude, sexp, "--", expr)
	if err != nil {
		return nil, err
	}
	var ids []string
	return ids, decode(out, &ids)
}

// parts splits IDs so that a query for each part fits in an argument, which
// Linux limits to 128 KiB.
func parts(ids []string) [][]string {
	var out [][]string
	size := 0
	for _, id := range ids {
		n := len(mail.IDExpr(id)) + 1
		if len(out) == 0 || size+n > 100<<10 || len(out[len(out)-1]) >= undoLine {
			out, size = append(out, nil), 0
		}
		out[len(out)-1] = append(out[len(out)-1], id)
		size += n
	}
	return out
}

// match finds the messages of a change.
func (a *Archive) match(ctx context.Context, c mail.Change, expr string, p mail.Preview) ([]string, error) {
	if err := a.update(c.ID, func(c *mail.Change) { c.Status = mail.Running }); err != nil {
		return nil, err
	}
	// Whatever arrived or changed after the preview is not touched.
	expr = "(and " + expr + " (lastmod * " + strconv.FormatUint(p.Revision, 10) + "))"
	now, err := a.revision(ctx, expr)
	if err != nil {
		return nil, err
	}
	if now.UUID != p.UUID {
		return nil, mail.Conflict("The index was rebuilt since the preview. Nothing was changed; start again.")
	}
	// Asked once: other programs may change messages from here on, which would
	// take them out of a second answer.
	matched, err := a.search(ctx, expr)
	if err != nil {
		return nil, err
	}
	matched = slices.DeleteFunc(matched, func(id string) bool { return mail.CheckID(id) != nil })
	return matched, a.update(c.ID, func(c *mail.Change) { c.Matched = len(matched) })
}

func (a *Archive) apply(ctx context.Context, c mail.Change, matched []string) error {
	journal, err := os.OpenFile(a.touchedFile(c.ID), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer journal.Close()
	// In steps, so that others get at the index in between, and stopping loses
	// little.
	for step := range slices.Chunk(matched, a.cfg.Step) {
		if a.stopping() {
			return errStopped
		}
		t, n, err := a.plan(ctx, step, c.Tags)
		if err != nil {
			return err
		}
		if n > 0 {
			// Stored before anything changes, so that a crash can be undone.
			if err := json.NewEncoder(journal).Encode(t); err != nil {
				return err
			}
			if err := journal.Sync(); err != nil {
				return err
			}
			if err := a.update(c.ID, func(c *mail.Change) { c.Changed += n }); err != nil {
				return err
			}
			if err := a.tag(ctx, t, false); err != nil {
				return err
			}
			stats.Count("changes.messages", int64(n))
		}
		if err := a.update(c.ID, func(c *mail.Change) { c.Finished += len(step) }); err != nil {
			return err
		}
	}
	return nil
}

// plan finds which of the messages lack a tag to add or have one to remove,
// and how many messages that are.
func (a *Archive) plan(ctx context.Context, ids []string, tags mail.Tags) (touched, int, error) {
	t := touched{Added: map[string][]string{}, Removed: map[string][]string{}}
	all := map[string]bool{}
	for _, tag := range slices.Concat(tags.Add, tags.Remove) {
		has := map[string]bool{}
		for _, part := range parts(ids) {
			tagged, err := a.search(ctx, "(and "+mail.TagExpr(tag)+" "+anyID(part)+")")
			if err != nil {
				return t, 0, err
			}
			for _, id := range tagged {
				has[id] = true
			}
		}
		add := slices.Contains(tags.Add, tag)
		for _, id := range ids {
			switch {
			case add && !has[id]:
				t.Added[tag] = append(t.Added[tag], id)
			case !add && has[id]:
				t.Removed[tag] = append(t.Removed[tag], id)
			default:
				continue
			}
			all[id] = true
		}
	}
	return t, len(all), nil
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
		f, err := os.Open(a.touchedFile(id))
		if err != nil {
			return err
		}
		defer f.Close()
		for d := json.NewDecoder(f); ; {
			var t touched
			err := d.Decode(&t)
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil // a step cut short was never begun
			} else if err != nil {
				return err
			}
			if a.stopping() {
				return errStopped
			}
			if err := a.tag(ctx, t, true); err != nil {
				return err
			}
		}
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
	ctx, cancel := context.WithTimeout(ctx, changeTime)
	defer cancel()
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
