// Package archive is the helper for one mail archive. It runs notmuch, or a
// program that works like it, and keeps the archive's rules and changes.
package archive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"github.com/deweysasser/notmuchui/internal/mail"
)

// Config is the setup of one archive.
type Config struct {
	Program       string // notmuch or notmuchmore
	NotmuchConfig string // empty: notmuch's own default
	StateDir      string
	NewTag        string
	Danger        map[string]string // tag to reason
	Reserved      []string          // tags not to touch; a final * matches any ending
	Step          int               // messages to change at once; 0 for the default
	Watch         time.Duration     // how often to look for a new notmuch; 0 for the default
}

// Archive implements mail.Service.
type Archive struct {
	cfg  Config
	log  zerolog.Logger
	info mail.Info
	root string // of the mail, for folder names
	lock *os.File

	ctx    context.Context // of changes
	cancel context.CancelFunc
	stop   chan struct{} // closed when no further step should begin

	work    sync.Mutex // held by the running change
	jobs    sync.WaitGroup
	mu      sync.Mutex // guards what follows, and the files in StateDir
	changes []mail.Change
	rules   []mail.Rule
	lastID  string
}

var _ mail.Service = (*Archive)(nil)

// exclude makes notmuch count what `tag` would change.
const exclude, sexp = "--exclude=false", "--query=sexp"

// Open checks the program and loads the rules and changes.
func Open(ctx context.Context, cfg Config, log zerolog.Logger) (*Archive, error) {
	if cfg.Step <= 0 {
		cfg.Step = 2000
	}
	a := &Archive{cfg: cfg, log: log, stop: make(chan struct{})}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	version, err := a.read(ctx, nil, "--version")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cfg.Program, err)
	}
	list, err := a.read(ctx, nil, "config", "list")
	if err != nil {
		return nil, fmt.Errorf("reading notmuch's configuration: %w", err)
	}
	settings := map[string]string{}
	headers := map[string]string{}
	for line := range strings.Lines(string(list)) {
		k, v, _ := strings.Cut(strings.TrimRight(line, "\n"), "=")
		settings[k] = v
		if f, ok := strings.CutPrefix(k, "index.header."); ok && v != "" {
			headers[f] = v
		}
	}
	if settings["built_with.sexp_queries"] != "true" {
		return nil, fmt.Errorf("%s was built without s-expression queries, which this needs", cfg.Program)
	}
	a.root = settings["database.mail_root"]
	if a.root == "" {
		a.root = settings["database.path"]
	}
	if _, err := a.read(ctx, nil, "count", exclude, sexp, "()"); err != nil {
		return nil, fmt.Errorf("the archive cannot be read: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(cfg.StateDir, "changes"), 0o700); err != nil {
		return nil, err
	}
	a.lock, err = os.OpenFile(filepath.Join(cfg.StateDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(a.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = a.lock.Close()
		return nil, fmt.Errorf("%s is in use by another notmuchui", cfg.StateDir)
	}
	a.info = mail.Info{
		Program: strings.TrimSpace(string(version)), NewTag: cfg.NewTag, Danger: cfg.Danger,
		Headers: headers, RulesFile: a.path("rules.batch"),
	}
	if err := errors.Join(a.loadChanges(), a.loadRules(ctx)); err != nil {
		_ = a.lock.Close()
		return nil, err
	}
	go a.watch()
	return a, nil
}

// watch checks the rules again when the notmuch program is replaced, since
// notmuch stops at the first rule that it cannot read.
func (a *Archive) watch() {
	state := func() string {
		path, err := exec.LookPath(a.cfg.Program)
		if err != nil {
			return ""
		}
		info, err := os.Stat(path)
		if err != nil {
			return ""
		}
		return info.ModTime().String()
	}
	tick := time.NewTicker(a.cfg.watchTime())
	defer tick.Stop()
	for known := state(); ; {
		select {
		case <-a.stop:
			return
		case <-tick.C:
		}
		if now := state(); now != "" && now != known {
			if _, err := a.Rules(a.ctx); err != nil {
				a.log.Error().Err(err).Msg("cannot check the rules")
				continue
			}
			known = now
		}
	}
}

func (c Config) watchTime() time.Duration {
	if c.Watch > 0 {
		return c.Watch
	}
	return time.Minute
}

// Close lets the step under way end, unless it takes long, as when it waits
// for the index job. Changes that did not finish are marked as interrupted.
func (a *Archive) Close() error {
	close(a.stop)
	late := time.AfterFunc(stopTime, a.cancel)
	a.jobs.Wait()
	late.Stop()
	a.cancel()
	return a.lock.Close()
}

func (a *Archive) path(name string) string { return filepath.Join(a.cfg.StateDir, name) }

func (a *Archive) Info(context.Context) (mail.Info, error) { return a.info, nil }

func (a *Archive) count(ctx context.Context, expr string) (int, error) {
	out, err := a.read(ctx, nil, "count", exclude, sexp, "--", expr)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// counts is count for many queries at once.
func (a *Archive) counts(ctx context.Context, exprs []string) ([]int, error) {
	if len(exprs) == 0 {
		return nil, nil
	}
	out, err := a.read(ctx, []byte(strings.Join(exprs, "\n")+"\n"), "count", exclude, sexp, "--batch")
	if err != nil {
		return nil, err
	}
	lines := strings.Fields(string(out))
	if len(lines) != len(exprs) {
		return nil, mail.Internal("notmuch gave %d counts for %d queries.", len(lines), len(exprs))
	}
	counts := make([]int, len(lines))
	for i, l := range lines {
		if counts[i], err = strconv.Atoi(l); err != nil {
			return nil, err
		}
	}
	return counts, nil
}

func (a *Archive) list(ctx context.Context, args ...string) ([]string, error) {
	out, err := a.read(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	var l []string
	return l, decode(out, &l)
}

func decode(out []byte, v any) error {
	if len(bytes.TrimSpace(out)) == 0 {
		return nil
	}
	if err := json.Unmarshal(out, v); err != nil {
		return mail.Internal("notmuch gave an answer that cannot be read.")
	}
	return nil
}

func (a *Archive) Summary(ctx context.Context) (mail.Summary, error) {
	var s mail.Summary
	// Only for a plain * does notmuch not read every message.
	tags, err := a.list(ctx, "search", "--output=tags", "--format=json", exclude, "--", "*")
	if err != nil {
		return s, err
	}
	exprs := []string{"()", mail.TagExpr("unread")}
	for _, t := range tags {
		exprs = append(exprs, mail.TagExpr(t))
	}
	// A tag with a line break would become two queries.
	for i, e := range exprs {
		if strings.ContainsAny(e, "\r\n") {
			exprs[i] = `(tag "")`
		}
	}
	n, err := a.counts(ctx, exprs)
	if err != nil {
		return s, err
	}
	s.Messages, s.Unread = n[0], n[1]
	for i, t := range tags {
		s.Tags = append(s.Tags, mail.Tag{Name: t, Count: n[i+2]})
	}
	return s, nil
}

func (a *Archive) Senders(ctx context.Context, q mail.Query) (mail.Senders, error) {
	var all mail.Senders
	expr, err := q.Expr()
	if err != nil {
		return all, err
	}
	if all.Messages, err = a.count(ctx, expr); err != nil {
		return all, err
	}
	out, err := a.read(ctx, nil, "address", "--output=sender", "--output=count", "--deduplicate=address",
		"--format=json", exclude, sexp, "--", expr)
	if err != nil {
		return all, err
	}
	if err := decode(out, &all.List); err != nil {
		return all, err
	}
	s := all.List
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].Count != s[j].Count {
			return s[i].Count > s[j].Count
		}
		return s[i].Address < s[j].Address
	})
	return all, nil
}

func (a *Archive) Messages(ctx context.Context, q mail.Query, offset, limit int) (mail.Page, error) {
	var p mail.Page
	expr, err := q.Expr()
	if err != nil {
		return p, err
	}
	if offset < 0 || limit < 1 || limit > 500 {
		return p, mail.Invalid("That page does not exist.")
	}
	exprs := []string{expr}
	if len(q) > 1 || len(q) == 1 && q[0].Not {
		for _, t := range q {
			e, err := mail.Query{{Text: t.Text}}.Expr()
			if err != nil {
				return p, err
			}
			exprs = append(exprs, e)
		}
	}
	counts, err := a.counts(ctx, exprs)
	if err != nil {
		return p, err
	}
	p.Total = counts[0]
	for i, n := range counts[1:] {
		if n == 0 {
			p.Empty = append(p.Empty, i)
		}
	}
	ids, err := a.list(ctx, "search", "--output=messages", "--format=json", "--sort=newest-first", exclude, sexp,
		fmt.Sprintf("--offset=%d", offset), fmt.Sprintf("--limit=%d", limit), "--", expr)
	if err != nil || len(ids) == 0 {
		return p, err
	}
	found, err := a.show(ctx, ids, false)
	if err != nil {
		return p, err
	}
	for _, id := range ids {
		m, ok := found[id]
		if !ok { // its file is gone
			m = mail.Message{ID: id, Gone: true}
		}
		p.Messages = append(p.Messages, m)
	}
	return p, nil
}

func (a *Archive) Message(ctx context.Context, id string) (mail.Message, error) {
	if err := mail.CheckID(id); err != nil {
		return mail.Message{}, err
	}
	found, err := a.show(ctx, []string{id}, true)
	if err != nil {
		return mail.Message{}, err
	}
	m, ok := found[id]
	if !ok {
		return m, mail.Missing("There is no such message, or its file is gone.")
	}
	return m, nil
}

type shown struct {
	ID        string            `json:"id"`
	Filename  json.RawMessage   `json:"filename"`
	Timestamp int64             `json:"timestamp"`
	Tags      []string          `json:"tags"`
	Headers   map[string]string `json:"headers"`
	Body      []part            `json:"body"`
}

func (a *Archive) show(ctx context.Context, ids []string, body bool) (map[string]mail.Message, error) {
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	args := []string{"show", "--format=json", "--entire-thread=false", exclude, sexp, "--body=false"}
	if body {
		args[len(args)-1] = "--include-html"
	}
	// partial: a message whose file is gone must not hide the others.
	out, err := a.run(ctx, nil, true, append(args, "--", anyID(ids))...)
	if err != nil {
		return nil, err
	}
	var tree any
	d := json.NewDecoder(bytes.NewReader(out))
	d.UseNumber()
	if err := d.Decode(&tree); err != nil {
		return nil, mail.Internal("notmuch gave an answer that cannot be read.")
	}
	found := map[string]mail.Message{}
	return found, a.walk(tree, found)
}

// walk collects messages from threads, which are lists of [message, replies].
func (a *Archive) walk(tree any, found map[string]mail.Message) error {
	switch t := tree.(type) {
	case []any:
		for _, x := range t {
			if err := a.walk(x, found); err != nil {
				return err
			}
		}
	case map[string]any:
		raw, err := json.Marshal(t)
		if err != nil {
			return err
		}
		var s shown
		if err := decode(raw, &s); err != nil {
			return err
		}
		m := mail.Message{
			ID: s.ID, Date: time.Unix(s.Timestamp, 0), Tags: s.Tags, Folders: a.folders(s.Filename),
			From: s.Headers["From"], To: s.Headers["To"], Cc: s.Headers["Cc"], Subject: s.Headers["Subject"],
		}
		m.Text, m.Attachments = readable(s.Body)
		found[m.ID] = m
	}
	return nil
}

// folders returns the Maildir folders of a message's files.
func (a *Archive) folders(filename json.RawMessage) []string {
	var files []string
	if json.Unmarshal(filename, &files) != nil {
		var one string
		if json.Unmarshal(filename, &one) != nil {
			return nil
		}
		files = []string{one}
	}
	var out []string
	for _, f := range files {
		dir := filepath.Dir(f)
		if b := filepath.Base(dir); b == "cur" || b == "new" {
			dir = filepath.Dir(dir)
		}
		rel, err := filepath.Rel(a.root, dir)
		if err == nil && !strings.HasPrefix(rel, "..") && !slices.Contains(out, rel) {
			out = append(out, rel)
		}
	}
	return out
}

func anyID(ids []string) string {
	var b strings.Builder
	b.WriteString("(or")
	for _, id := range ids {
		b.WriteString(" " + mail.IDExpr(id))
	}
	return b.String() + ")"
}

func (a *Archive) Preview(ctx context.Context, q mail.Query, t mail.Tags) (mail.Preview, error) {
	expr, err := q.ForChange()
	if err == nil {
		err = a.allowed(t, true)
	}
	if err != nil {
		return mail.Preview{}, err
	}
	return a.revision(ctx, expr)
}

func (a *Archive) revision(ctx context.Context, expr string) (mail.Preview, error) {
	var p mail.Preview
	out, err := a.read(ctx, nil, "count", "--lastmod", exclude, sexp, "--", expr)
	if err != nil {
		return p, err
	}
	if _, err := fmt.Sscan(string(out), &p.Count, &p.UUID, &p.Revision); err != nil {
		return p, mail.Internal("notmuch gave an answer that cannot be read.")
	}
	return p, nil
}

// allowed checks tags against the site's settings.
func (a *Archive) allowed(t mail.Tags, confirmed bool) error {
	if err := t.Check(); err != nil {
		return err
	}
	for _, tag := range append(slices.Clone(t.Add), t.Remove...) {
		for _, r := range append([]string{a.cfg.NewTag}, a.cfg.Reserved...) {
			prefix, wild := strings.CutSuffix(r, "*")
			if tag == r || wild && strings.HasPrefix(tag, prefix) {
				return mail.Invalid("The tag %q belongs to the archive's own jobs and cannot be changed here.", tag)
			}
		}
	}
	for _, tag := range t.Add {
		if why, ok := a.cfg.Danger[tag]; ok && !confirmed {
			return mail.Invalid("Adding %q needs to be confirmed: %s", tag, why)
		}
	}
	return nil
}

// save replaces a file in one step.
func save(path string, mode os.FileMode, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // fails once it is renamed
	_, err = f.Write(data)
	err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func saveJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return save(path, 0o600, data)
}

func loadJSON(path string, v any) error {
	data, err := os.ReadFile(path) // #nosec G304 -- a file in the archive's own state directory
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// newID returns IDs that sort by time. The caller holds mu.
func (a *Archive) newID() string {
	id := time.Now().UTC().Format("20060102T150405.000000000")
	for id <= a.lastID {
		time.Sleep(time.Microsecond)
		id = time.Now().UTC().Format("20060102T150405.000000000")
	}
	a.lastID = id
	return id
}
