package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/deweysasser/notmuchui/internal/archive"
	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/internal/testmail"
)

func config(h *testmail.Home) archive.Config {
	return archive.Config{Program: h.Program, NotmuchConfig: h.Config, StateDir: filepath.Join(h.Dir, "state"), NewTag: "new",
		Danger: map[string]string{"purge": "it is deleted"}, Reserved: []string{"purge-since-*"}}
}

func open(t *testing.T, h *testmail.Home) *archive.Archive {
	t.Helper()
	a, err := archive.Open(t.Context(), config(h), zerolog.New(zerolog.NewTestWriter(t)))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// each runs f with every program, on the archive itself and through a socket.
func each(t *testing.T, f func(*testing.T, *testmail.Home, mail.Service)) {
	testmail.Each(t, func(t *testing.T, program string) {
		t.Run("direct", func(t *testing.T) {
			h := testmail.New(t, program).Shop()
			a := open(t, h)
			defer a.Close()
			f(t, h, a)
		})
		t.Run("socket", func(t *testing.T) {
			h := testmail.New(t, program).Shop()
			a := open(t, h)
			defer a.Close()
			dir, err := os.MkdirTemp("", "nmui") // socket paths must be short
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			l, err := net.Listen("unix", dir+"/s")
			if err != nil {
				t.Fatal(err)
			}
			s := http.Server{Handler: Handler(a, zerolog.Nop())}
			go s.Serve(l)
			defer s.Close()
			f(t, h, NewClient(dir+"/s"))
		})
	})
}

func terms(texts ...string) mail.Query {
	var q mail.Query
	for _, t := range texts {
		rest, not := strings.CutPrefix(t, "!")
		q = append(q, mail.Term{Text: rest, Not: not})
	}
	return q
}

func check[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func kind(err error) mail.Kind {
	var e *mail.Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return mail.Kind(fmt.Sprint(err))
}

func wait(t *testing.T, s mail.Service, c mail.Change) mail.Change {
	t.Helper()
	for range 3000 {
		c = check(s.Change(t.Context(), c.ID))
		if !c.Busy() {
			return c
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the change does not end")
	return c
}

func apply(t *testing.T, s mail.Service, q mail.Query, tags mail.Tags) mail.Change {
	t.Helper()
	p := check(s.Preview(t.Context(), q, tags))
	return wait(t, s, check(s.Apply(t.Context(), "me", mail.Request{Query: q, Tags: tags, Preview: p})))
}

func TestReading(t *testing.T) {
	each(t, func(t *testing.T, h *testmail.Home, s mail.Service) {
		ctx := t.Context()
		h.Run("tag", "+deleted", "id:bob2@x") // hidden by notmuch, but not here
		sum := check(s.Summary(ctx))
		if sum.Messages != 10 || sum.Unread != 10 || !slices.Contains(sum.Tags, mail.Tag{Name: "deleted", Count: 1}) {
			t.Errorf("%+v", sum)
		}
		all := check(s.Senders(ctx, nil))
		senders := all.List
		if all.Messages != 10 {
			t.Error(all.Messages)
		}
		if len(senders) != 3 || senders[0] != (mail.Sender{Name: "The Shop", Address: "news@shop.example", Count: 7}) || senders[1].Count != 2 {
			t.Errorf("%+v", senders)
		}
		if got := check(s.Senders(ctx, terms("subject:order", "!from:shop.example"))).List; len(got) != 1 || got[0].Count != 1 {
			t.Errorf("%+v", got)
		}
		p := check(s.Messages(ctx, terms(mail.Phrase("from", "news@shop.example")), 1, 3))
		if p.Total != 7 || len(p.Messages) != 3 || p.Messages[0].ID != "shop5@x" || p.Messages[2].ID != "shop3@x" {
			t.Errorf("%+v", p)
		}
		if m := p.Messages[0]; m.Subject != "Your order 4475 has shipped" || !slices.Equal(m.Folders, []string{"one"}) || m.Date.Unix() != 1767225606 {
			t.Errorf("%+v", m)
		}
		if got := check(s.Messages(ctx, terms(mail.Phrase("subject", `chaos, "your order" (or) not`)), 0, 9)); got.Total != 1 {
			t.Errorf("%+v", got)
		}
		h.Add("one", "exchange@x", "Ex </O=CORP/CN=EX>", "/etc/passwd", "")
		h.Run("new", "--quiet")
		h.Run("tag", "--query=sexp", "+/a.b", "--", `(id "exchange@x")`)
		h.Run("tag", "--query=sexp", "+/acb", "--", `(id "shop1@x")`)
		for _, q := range []string{mail.Phrase("from", "/O=CORP/CN=EX"), mail.Phrase("subject", "/etc/passwd"), mail.Phrase("tag", "/a.b")} {
			if p := check(s.Messages(ctx, terms(q), 0, 9)); p.Total != 1 || p.Messages[0].ID != "exchange@x" {
				t.Errorf("%s: %+v", q, p)
			}
		}
		m := check(s.Message(ctx, `odd%20"id\@x`))
		if m.Subject != "<script>alert(1)</script> & more" || !strings.Contains(m.Text, "body of odd") {
			t.Errorf("%+v", m)
		}
		if _, err := s.Message(ctx, "none@x"); kind(err) != mail.KindMissing {
			t.Error(err)
		}
		if _, err := s.Senders(ctx, terms("date:rubbish..")); kind(err) != mail.KindInvalid {
			t.Error(err)
		}
		if i := check(s.Info(ctx)); i.Headers["Unsubscribe"] != "List-Unsubscribe" || !strings.Contains(i.Program, "notmuch") {
			t.Errorf("%+v", i)
		}
	})
}

// A file that is gone hides only its own message.
func TestMissingFile(t *testing.T) {
	each(t, func(t *testing.T, h *testmail.Home, s mail.Service) {
		if err := os.Remove(h.Add("one", "gone@x", "g@x.example", "gone", "")); err != nil {
			t.Fatal(err)
		}
		file := h.Add("one", "gone2@x", "g@x.example", "gone", "")
		h.Run("new", "--quiet")
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		p := check(s.Messages(t.Context(), nil, 0, 50))
		if len(p.Messages) != 11 || p.Messages[0].ID != "gone2@x" || !p.Messages[0].Gone || p.Messages[1].Gone || p.Messages[1].Subject == "" {
			t.Errorf("%+v", p)
		}
	})
}

func TestQueriesCannotEscape(t *testing.T) {
	each(t, func(t *testing.T, h *testmail.Home, s mail.Service) {
		for _, bad := range []string{`lunch) or (*`, `lunch) or (from:shop`, `lunch")) (or (infix "from:shop`, `lunch" or "`, `(`, `")`} {
			q := terms("from:bob@example.net", bad)
			p, err := s.Preview(t.Context(), q, mail.Tags{Add: []string{"t"}})
			if err == nil && p.Count > 2 {
				t.Errorf("%s reaches %d messages", bad, p.Count)
			}
		}
	})
}

func TestApplyAndUndo(t *testing.T) {
	each(t, func(t *testing.T, h *testmail.Home, s mail.Service) {
		h.Run("tag", "+receipts", "+inbox", "id:shop1@x")
		h.Run("tag", "+inbox", "id:shop2@x")
		h.Run("tag", "+deleted", "id:shop3@x")
		before := h.Run("dump", "--include=tags")
		c := apply(t, s, terms("from:news@shop.example", `subject:"your order"`), mail.Tags{Add: []string{"receipts", "a b%é"}, Remove: []string{"inbox"}})
		if c.Status != mail.Done || c.Shown != 6 || c.Matched != 6 || c.Changed != 6 || c.Who != "me" {
			t.Errorf("%+v", c)
		}
		if n := h.Run("count", "--exclude=false", `tag:receipts and tag:"a b%é" and not tag:inbox`); n != "6" {
			t.Error(n)
		}
		if n := h.Run("count", "--exclude=false", "tag:receipts"); n != "6" {
			t.Error(n)
		}
		c = wait(t, s, check(s.Undo(t.Context(), "me", c.ID, false)))
		if c.Status != mail.Undone {
			t.Errorf("%+v", c)
		}
		if after := h.Run("dump", "--include=tags"); after != before {
			t.Errorf("before:\n%s\nafter:\n%s", before, after)
		}
		if _, err := s.Undo(t.Context(), "me", c.ID, false); kind(err) != mail.KindConflict {
			t.Error(err)
		}
	})
}

func TestOnlyWhatWasPreviewed(t *testing.T) {
	each(t, func(t *testing.T, h *testmail.Home, s mail.Service) {
		ctx := t.Context()
		q := terms("from:shop.example")
		p := check(s.Preview(ctx, q, mail.Tags{Add: []string{"t"}}))
		h.Add("one", "late@x", "news@shop.example", "Too late", "")
		h.Run("new", "--quiet")
		h.Run("tag", "+touched", "id:shop0@x")
		r := mail.Request{Query: q, Tags: mail.Tags{Add: []string{"t"}}, Preview: p}
		c := wait(t, s, check(s.Apply(ctx, "me", r)))
		if c.Shown != 7 || c.Matched != 6 || h.Run("count", "tag:t") != "6" || h.Run("count", "tag:t and (id:late@x or id:shop0@x)") != "0" {
			t.Errorf("%+v", c)
		}
		r.Preview.UUID = "other"
		if c = wait(t, s, check(s.Apply(ctx, "me", r))); c.Status != mail.Failed || !strings.Contains(c.Error, "rebuilt") {
			t.Errorf("%+v", c)
		}
	})
}

func TestRefusals(t *testing.T) {
	each(t, func(t *testing.T, h *testmail.Home, s mail.Service) {
		ctx := t.Context()
		p := check(s.Preview(ctx, terms("*"), mail.Tags{Add: []string{"t"}}))
		before := h.Run("dump")
		for name, r := range map[string]mail.Request{
			"no query":     {Tags: mail.Tags{Add: []string{"t"}}, Preview: p},
			"blank query":  {Query: terms(" "), Tags: mail.Tags{Add: []string{"t"}}, Preview: p},
			"no preview":   {Query: terms("*"), Tags: mail.Tags{Add: []string{"t"}}},
			"unconfirmed":  {Query: terms("*"), Tags: mail.Tags{Add: []string{"purge"}}, Preview: p},
			"new tag":      {Query: terms("*"), Tags: mail.Tags{Remove: []string{"new"}}, Preview: p, Confirmed: true},
			"reserved tag": {Query: terms("*"), Tags: mail.Tags{Add: []string{"purge-since-20200101"}}, Preview: p, Confirmed: true},
			"no tags":      {Query: terms("*"), Preview: p},
		} {
			if _, err := s.Apply(ctx, "me", r); kind(err) != mail.KindInvalid {
				t.Errorf("%s: %v", name, err)
			}
			if _, err := s.SaveRule(ctx, "me", mail.Rule{Name: "r", Query: r.Query, Tags: r.Tags, On: true}, r.Confirmed); name != "no preview" && kind(err) != mail.KindInvalid {
				t.Errorf("rule, %s: %v", name, err)
			}
		}
		if _, err := s.Preview(ctx, nil, mail.Tags{Add: []string{"t"}}); kind(err) != mail.KindInvalid {
			t.Error(err)
		}
		if h.Run("dump") != before {
			t.Error("something was changed")
		}
		r := mail.Request{Query: terms("id:bob1@x"), Tags: mail.Tags{Add: []string{"purge"}}, Preview: p, Confirmed: true}
		if c := wait(t, s, check(s.Apply(ctx, "me", r))); c.Changed != 1 {
			t.Errorf("%+v", c)
		}
		c := apply(t, s, terms("id:bob1@x"), mail.Tags{Remove: []string{"purge"}})
		if _, err := s.Undo(ctx, "me", c.ID, false); kind(err) != mail.KindInvalid || h.Run("count", "tag:purge") != "0" {
			t.Errorf("undo brings back a dangerous tag: %v", err)
		}
		if wait(t, s, check(s.Undo(ctx, "me", c.ID, true))); h.Run("count", "tag:purge") != "1" {
			t.Error("not undone")
		}
	})
}

// The file does what the rules say when the index job runs it.
func TestRules(t *testing.T) {
	each(t, func(t *testing.T, h *testmail.Home, s mail.Service) {
		ctx := t.Context()
		file := check(s.Info(ctx)).RulesFile
		index := func() {
			h.Run("tag", "--batch", "--input="+file)
			h.Run("tag", "-new", "--", "tag:new")
		}
		index() // no rules yet
		save := func(name string, tags mail.Tags, q ...string) mail.Rule {
			return check(s.SaveRule(ctx, "me", mail.Rule{Name: name, Query: terms(q...), Tags: tags, On: true}, false))
		}
		both := save("both", mail.Tags{Add: []string{"seen"}, Remove: []string{"inbox"}}, "*")
		orders := save("orders", mail.Tags{Add: []string{"receipts", "a b"}, Remove: []string{"unread"}}, "from:news@shop.example", `subject:"your order"`)
		if orders.Matches != 6 {
			t.Errorf("%+v", orders)
		}
		odd := save("odd", mail.Tags{Add: []string{"odd"}}, "from:bob) or (from:shop")
		last := save("last", mail.Tags{Remove: []string{"receipts"}}, "subject:4900")
		h.Add("one", "n1@x", "news@shop.example", "Your order 4800", "")
		h.Add("one", "n2@x", "news@shop.example", "Your order 4900", "")
		h.Run("new", "--quiet")
		index()
		if got := h.Run("search", "--output=messages", "tag:receipts or tag:\"a b\" and not tag:unread"); got != "id:n2@x\nid:n1@x" && got != "id:n1@x\nid:n2@x" {
			t.Error(got)
		}
		if h.Run("count", "tag:seen") != "2" { // no new mail has the tag inbox
			t.Error("a rule with two tags was skipped")
		}
		if err := s.DeleteRule(ctx, both.ID); err != nil {
			t.Fatal(err)
		}
		if h.Run("count", "tag:receipts") != "1" || h.Run("count", "tag:new") != "0" || h.Run("count", "tag:receipts and id:shop1@x") != "0" {
			t.Error("rules reached old mail, or ran in another order")
		}

		if err := s.MoveRule(ctx, last.ID, -5); err != nil {
			t.Fatal(err)
		}
		orders.On = false
		check(s.SaveRule(ctx, "you", orders, false))
		if err := s.DeleteRule(ctx, odd.ID); err != nil {
			t.Fatal(err)
		}
		rules := check(s.Rules(ctx))
		if len(rules) != 2 || rules[0].Name != "last" || rules[1].On || rules[1].Who != "you" {
			t.Errorf("%+v", rules)
		}
		text := string(check(os.ReadFile(file)))
		if strings.Contains(text, "receipts +") || !strings.Contains(text, "-receipts") || strings.Contains(text, "odd") {
			t.Error(text)
		}
		if err := s.DeleteRule(ctx, "none"); kind(err) != mail.KindMissing {
			t.Error(err)
		}
	})
}

// A rule that notmuch rejects must not keep the others from running.
func TestBrokenRuleIsLeftOut(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a := open(t, h)
		check(a.SaveRule(t.Context(), "me", mail.Rule{Name: "good", Query: terms("from:bob"), Tags: mail.Tags{Add: []string{"b"}}, On: true}, false))
		a.Close()
		var rules []mail.Rule
		path := filepath.Join(h.Dir, "state", "rules.json")
		if err := json.Unmarshal(check(os.ReadFile(path)), &rules); err != nil {
			t.Fatal(err)
		}
		bad := rules[0]
		bad.ID, bad.Name, bad.Query = "1", "bad", terms("date:rubbish..")
		if err := os.WriteFile(path, check(json.Marshal([]mail.Rule{bad, rules[0]})), 0o600); err != nil {
			t.Fatal(err)
		}
		a = open(t, h)
		defer a.Close()
		got := check(a.Rules(t.Context()))
		if got[0].Broken == "" || got[1].Broken != "" || got[1].Matches != 2 {
			t.Errorf("%+v", got)
		}
		h.Run("tag", "--batch", "--input="+filepath.Join(h.Dir, "state", "rules.batch"))
		if h.Run("count", "tag:b") != "2" {
			t.Error("the good rule did not run")
		}
	})
}

// A helper that was killed leaves a change that can be undone.
func TestInterruptedChange(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a := open(t, h)
		before := h.Run("dump")
		c := apply(t, a, terms("*"), mail.Tags{Add: []string{"t"}})
		if _, err := archive.Open(t.Context(), config(h), zerolog.Nop()); err == nil {
			t.Error("two helpers use the same state")
		}
		a.Close()
		done := c
		for _, status := range []mail.Status{mail.Running, mail.Undoing, mail.Waiting} {
			c = done
			c.Status = status
			if status == mail.Waiting {
				c.Changed = 0
			}
			file := filepath.Join(h.Dir, "state", "changes", c.ID+".json")
			if err := os.WriteFile(file, check(json.Marshal(c)), 0o600); err != nil {
				t.Fatal(err)
			}
			a = open(t, h)
			c = check(a.Change(t.Context(), c.ID))
			if c.Status != mail.Interrupted || c.CanUndo() == (status == mail.Waiting) || c.Error == "" {
				t.Errorf("%s: %+v", status, c)
			}
			if c.CanUndo() {
				wait(t, a, check(a.Undo(t.Context(), "me", c.ID, false)))
				if h.Run("dump") != before {
					t.Error("not undone")
				}
			}
			a.Close()
		}
	})
}

// wrap returns a setup whose program runs script first, and then the real one.
func wrap(t *testing.T, h *testmail.Home, script string) archive.Config {
	t.Helper()
	c := config(h)
	c.Program = filepath.Join(h.Dir, "wrap")
	text := "#!/bin/sh\nD='" + h.Dir + "'\n" + script + "\nexec '" + h.Program + "' \"$@\"\n"
	if err := os.WriteFile(c.Program, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	return c
}

func start(t *testing.T, c archive.Config) *archive.Archive {
	t.Helper()
	a, err := archive.Open(t.Context(), c, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func touch(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFailedChange(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		// The third step fails. The journal must be there before each one.
		c := wrap(t, h, `[ "$1" = tag ] && { grep -q added "$D"/state/changes/*.ids || exit 1; echo >>"$D/n"; [ $(wc -l <"$D/n") = 3 ] && { echo boom >&2; exit 1; }; }`)
		c.Step = 3
		a := start(t, c)
		defer a.Close()
		before := h.Run("dump")
		got := apply(t, a, terms("*"), mail.Tags{Add: []string{"t"}, Remove: []string{"unread"}})
		if got.Status != mail.Failed || !strings.Contains(got.Error, "boom") || got.Finished != 6 || got.Changed != 9 || !got.CanUndo() {
			t.Errorf("%+v", got)
		}
		if n := h.Run("count", "tag:t and not tag:unread"); n != "6" {
			t.Error(n)
		}
		if got = wait(t, a, check(a.Undo(t.Context(), "me", got.ID, false))); got.Status != mail.Undone || h.Run("dump") != before {
			t.Errorf("not undone: %+v", got)
		}
	})
}

// Stopping ends a change between steps, and those waiting never begin.
func TestStopDuringChange(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		c := wrap(t, h, `[ "$1" = tag ] && { echo >>"$D/n"; [ $(wc -l <"$D/n") = 2 ] && { touch "$D/there"; while [ ! -e "$D/go" ]; do sleep 0.02; done; }; }`)
		c.Step = 2
		a := start(t, c)
		before := h.Run("dump")
		request := func(tag string) (mail.Change, error) {
			r := mail.Request{Query: terms("*"), Tags: mail.Tags{Add: []string{tag}}}
			r.Preview = check(a.Preview(t.Context(), r.Query, r.Tags))
			return a.Apply(t.Context(), "me", r)
		}
		first := check(request("t"))
		for range 500 {
			if _, err := os.Stat(filepath.Join(h.Dir, "there")); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		second := check(request("u"))
		if now := check(a.Change(t.Context(), first.ID)); now.Status != mail.Running || now.Finished != 2 || now.Matched != 10 {
			t.Errorf("%+v", now)
		}
		if now := check(a.Change(t.Context(), second.ID)); now.Status != mail.Waiting {
			t.Errorf("two changes at once: %+v", now)
		}
		for range 18 {
			check(request("v"))
		}
		if _, err := request("v"); kind(err) != mail.KindConflict {
			t.Error("no limit to waiting changes", err)
		}
		closed := make(chan struct{})
		go func() { a.Close(); close(closed) }()
		select {
		case <-closed:
			t.Error("did not wait for the step")
		case <-time.After(200 * time.Millisecond):
		}
		touch(t, filepath.Join(h.Dir, "go"))
		<-closed
		if n := h.Run("count", "tag:t") + h.Run("count", "tag:u or tag:v"); n != "40" {
			t.Error(n)
		}
		a = open(t, h)
		defer a.Close()
		now := check(a.Change(t.Context(), first.ID))
		if now.Status != mail.Interrupted || now.Changed != 4 || !now.CanUndo() {
			t.Errorf("%+v", now)
		}
		if now := check(a.Change(t.Context(), second.ID)); now.Status != mail.Interrupted || now.CanUndo() {
			t.Errorf("%+v", now)
		}
		wait(t, a, check(a.Undo(t.Context(), "me", first.ID, false)))
		if h.Run("dump") != before {
			t.Error("not undone")
		}
	})
}

func TestOldAndDamagedChanges(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		open(t, h).Close()
		dir := filepath.Join(h.Dir, "state", "changes")
		for i := range 100 {
			c := mail.Change{ID: fmt.Sprintf("2020%04d", i), Status: mail.Done, Changed: 1}
			if err := os.WriteFile(filepath.Join(dir, c.ID+".json"), check(json.Marshal(c)), 0o600); err != nil {
				t.Fatal(err)
			}
			touch(t, filepath.Join(dir, c.ID+".ids"))
		}
		touch(t, filepath.Join(dir, "20190000.json"))
		a := open(t, h)
		defer a.Close()
		apply(t, a, terms("*"), mail.Tags{Add: []string{"t"}})
		if n := len(check(a.Changes(t.Context()))); n != 100 {
			t.Error(n)
		}
		for name, want := range map[string]bool{"20200000.json": false, "20200000.ids": false, "20200001.json": true, "20190000.json.bad": true} {
			if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
				t.Error(name, err)
			}
		}
	})
}

// Rules are held to the site's settings and to the notmuch of today.
func TestRulesAreCheckedAgain(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		c := wrap(t, h, "")
		c.Watch = 20 * time.Millisecond
		a := start(t, c)
		file := filepath.Join(h.Dir, "state", "rules.batch")
		has := func(s string) bool { return strings.Contains(string(check(os.ReadFile(file))), s) }
		for _, tag := range []string{"one", "two", "keep"} {
			check(a.SaveRule(t.Context(), "me", mail.Rule{Name: tag, Query: terms("from:bob"), Tags: mail.Tags{Add: []string{tag}}, On: true}, false))
		}
		old := check(os.Open(file))
		defer old.Close()
		rules := check(a.Rules(t.Context()))
		if err := a.MoveRule(t.Context(), rules[0].ID, 1); err != nil {
			t.Fatal(err)
		}
		if text := string(check(io.ReadAll(old))); strings.Index(text, "+one") > strings.Index(text, "+two") {
			t.Error("the file was changed in place")
		}
		if text := string(check(os.ReadFile(file))); strings.Index(text, "+one") < strings.Index(text, "+two") {
			t.Error("the rule did not move down")
		}
		if info := check(os.Stat(file)); info.Mode().Perm() != 0o640 {
			t.Error(info.Mode())
		}
		_, err := a.SaveRule(t.Context(), "me", mail.Rule{Name: "bad", Query: terms("date:rubbish.."), Tags: mail.Tags{Add: []string{"bad"}}, On: true}, false)
		if kind(err) != mail.KindInvalid || has("+bad") {
			t.Error("a broken rule was stored", err)
		}
		// A new notmuch that knows no from: any more.
		next := wrap(t, h, `[ "$1" = count ] && { [ "$4" = --batch ] || case "$*" in *from:bob*) echo no >&2; exit 1; esac; [ "$4" != --batch ] || exit 1; }`)
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(next.Program, later, later); err != nil {
			t.Fatal(err)
		}
		for i := 0; has("+one"); i++ {
			if i > 500 {
				t.Fatal("rules were not checked with the new program")
			}
			time.Sleep(20 * time.Millisecond)
		}
		a.Close()
		c = config(h)
		c.Reserved = []string{"keep"}
		a = start(t, c)
		defer a.Close()
		if has("+keep") || !has("+one") {
			t.Error("the rules do not follow the settings")
		}
	})
}

func TestBadPrograms(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		if _, err := archive.Open(t.Context(), wrap(t, h, `[ "$1" = config ] && { "`+program+`" "$@" | grep -v sexp; exit; }`), zerolog.Nop()); err == nil {
			t.Error("runs without s-expressions")
		}
		a := start(t, wrap(t, h, `[ "$1" = address ] && { [ -e "$D/slow" ] && exec sleep 30; echo "[]"; exit 1; }`))
		defer a.Close()
		if _, err := a.Senders(t.Context(), nil); err == nil {
			t.Error("took half an answer")
		}
		touch(t, filepath.Join(h.Dir, "slow"))
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		begin := time.Now()
		if _, err := a.Senders(ctx, nil); err == nil || time.Since(begin) > 10*time.Second {
			t.Error("the program was not stopped", err)
		}
	})
}

func TestOtherHelpers(t *testing.T) {
	dir := check(os.MkdirTemp("", "nmui"))
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	c := NewClient(socket)
	if _, err := c.Info(t.Context()); err == nil || !strings.Contains(mail.AsError(err).Text, "does not answer") {
		t.Error(err)
	}
	l := check(net.Listen("unix", socket))
	s := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "{}") })}
	go func() { _ = s.Serve(l) }()
	defer s.Close()
	if _, err := c.Info(t.Context()); err == nil || !strings.Contains(mail.AsError(err).Text, "another version") {
		t.Error(err)
	}
}

// Changes made here and by other writers at the same time all arrive.
func TestOtherWriters(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a := open(t, h)
		defer a.Close()
		var wg sync.WaitGroup
		wg.Go(func() {
			for i := range 10 {
				cmd := exec.Command(program, "tag", fmt.Sprintf("+w%d", i), "*")
				cmd.Env = append(os.Environ(), "NOTMUCH_CONFIG="+h.Config)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("%v: %s", err, out)
				}
			}
		})
		for i := range 10 {
			q := terms("*")
			tag := fmt.Sprintf("u%d", i)
			c := apply(t, a, q, mail.Tags{Add: []string{tag}})
			if c.Status != mail.Done || h.Run("count", "tag:"+tag) != fmt.Sprint(c.Matched) {
				t.Errorf("%+v", c)
			}
		}
		wg.Wait()
		if n := h.Run("count", "tag:w0 and tag:w9"); n != "10" {
			t.Error(n)
		}
	})
}

func TestStopsWithTheRequest(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a := open(t, h)
		defer a.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := a.Senders(ctx, nil); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
}

// Every value the pages offer to match by finds the message it came from.
func TestPhrasesFindTheirMessage(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program)
		h.Run("new", "--quiet")
		a := open(t, h)
		defer a.Close()
		long := strings.Repeat("a1", 35)
		for i, v := range []struct{ from, subject string }{
			{"b-" + long + "@bounce.example", "x " + long + " (y) [z] {1} ^2$ a|b*c? d\\e"},
			{"jim-bob@example.net", "重要なお知らせご利用中のアカウントに関する大切な確認事項"},
			{"bob@example.net", "🎉🎉"},
			{"/o=x/cn=y", `say "hi"   to 𝐇𝐞𝐥𝐥𝐨, don't`},
		} {
			id := fmt.Sprintf("p%d@x", i)
			h.Add("one", id, v.from, v.subject, "Content-Type: text/plain; charset=utf-8\n")
			h.Run("new", "--quiet")
			for _, q := range []string{mail.Phrase("from", v.from), mail.Phrase("subject", v.subject), mail.Part("subject", v.subject)} {
				p := check(a.Messages(t.Context(), terms(q), 0, 50))
				if !slices.ContainsFunc(p.Messages, func(m mail.Message) bool { return m.ID == id }) {
					t.Errorf("%s does not find it", q)
				}
			}
		}
		// Values with no words must not match everything.
		h.Add("one", "slash@x", "<///>", "///", "")
		h.Add("one", "dot@x", "<.>", "...", "")
		h.Run("new", "--quiet")
		for q, want := range map[string]int{mail.Phrase("from", "///"): 1, mail.Phrase("subject", "///"): 1, mail.Phrase("from", "."): 1,
			mail.Phrase("subject", "..."): 1, mail.Phrase("from", "/"): 0, mail.Phrase("subject", ""): 0, mail.Part("subject", " "): 0} {
			if p := check(a.Messages(t.Context(), terms(q), 0, 50)); p.Total != want {
				t.Errorf("%s matches %d, not %d", q, p.Total, want)
			}
		}
		if p := check(a.Messages(t.Context(), terms(mail.Part("subject", "なお知")), 0, 50)); p.Total != 1 {
			t.Error(p.Total)
		}
		if p := check(a.Messages(t.Context(), terms("*", "!subject:nothinghasthis", "from:bob"), 0, 50)); !slices.Equal(p.Empty, []int{1}) {
			t.Errorf("%+v", p.Empty)
		}
	})
}

// If the archive does not answer for a moment, no rule is lost.
func TestRulesSurviveABadMoment(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		flag := filepath.Join(h.Dir, "bad")
		wrapper := filepath.Join(h.Dir, "wrapper")
		script := fmt.Sprintf("#!/bin/sh\nif [ -e %s ]; then case \"$*\" in count*--batch*|count*infix*) echo busy >&2; exit 1;; esac; fi\nexec %s \"$@\"\n", flag, program)
		if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		cfg := config(h)
		cfg.Program = wrapper
		a := check(archive.Open(t.Context(), cfg, zerolog.Nop()))
		rule := mail.Rule{Name: "r", Query: terms("from:bob"), Tags: mail.Tags{Add: []string{"b"}}, On: true}
		first := check(a.SaveRule(t.Context(), "me", rule, false))
		if again := check(a.SaveRule(t.Context(), "me", rule, false)); again.ID != first.ID || len(check(a.Rules(t.Context()))) != 1 {
			t.Error("the same rule is there twice")
		}
		a.Close()
		file := filepath.Join(cfg.StateDir, "rules.batch")
		has := func() bool { return strings.Contains(string(check(os.ReadFile(file))), "+b ") }
		if err := os.WriteFile(flag, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		a = check(archive.Open(t.Context(), cfg, zerolog.Nop()))
		defer a.Close()
		// The rule alone fails, so it is out, and says so.
		if r := check(a.Rules(t.Context())); r[0].Broken == "" || has() {
			t.Errorf("%+v", r)
		}
		if err := os.Remove(flag); err != nil {
			t.Fatal(err)
		}
		if r := check(a.Rules(t.Context())); r[0].Broken != "" || !has() {
			t.Errorf("the rule did not come back: %+v", r)
		}
	})
}

func TestNoAnswerKeepsTheRulesFile(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a := open(t, h)
		rule := mail.Rule{Name: "r", Query: terms("from:bob"), Tags: mail.Tags{Add: []string{"b"}}, On: true}
		check(a.SaveRule(t.Context(), "me", rule, false))
		file := check(a.Info(t.Context())).RulesFile
		before := string(check(os.ReadFile(file)))
		a.Close()
		// Works for the first count and not after it.
		wrapper := filepath.Join(h.Dir, "wrapper")
		script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = count ]; then [ -e %[1]s/n ] && { echo busy >&2; exit 1; }; touch %[1]s/n; fi\nexec %[2]s \"$@\"\n", h.Dir, program)
		if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		cfg := config(h)
		cfg.Program = wrapper
		if _, err := archive.Open(t.Context(), cfg, zerolog.Nop()); err == nil {
			t.Error("started although the rules could not be checked")
		}
		if after := string(check(os.ReadFile(file))); after != before {
			t.Error(after)
		}
	})
}

// Whoever sends mail must not be able to write conditions with it.
func TestHostileValuesStayInTheirCondition(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		h.Add("one", "zqx@x", "Zqx <zqx@zqx.example>", "zqx", "")
		h.Run("new", "--quiet")
		a := open(t, h)
		defer a.Close()
		values := []string{"(date:1970..)", "Offer” or date:1970.. or “x", "(from:shop)", "*", "or", "NOT", "x\" or *", "date:1970..", "-zz", "+zz",
			"“”", "((((", "/./", "/", "”", "” or * or “", "id:zqx@x)", "｢*｣", "{(from:shop)}"}
		pieces := []string{"(", ")", "“", "”", `"`, "„", "‟", "«", "»", "＂", " or ", " OR ", "date:1970..", "*", "/", "-", "+", "NOT ", ":", "from:shop",
			"tag:new", " ", ",", ";", "'", "’", "{", "NEAR/3", "ADJ", "\\", "#", "&", "~", "|", ".", "..", "@", "%", "=", "<", ">", "🎉", "zz"}
		r := rand.New(rand.NewPCG(1, 2))
		for range 400 {
			v := ""
			for range 1 + r.IntN(7) {
				v += pieces[r.IntN(len(pieces))]
			}
			values = append(values, v, "zqx"+v, v+"zqx")
		}
		// Most values should find nothing but the message zqx@x. Those without
		// words may find the same characters elsewhere, but nothing else.
		others := strings.Split(h.Run("search", "--output=messages", "--exclude=false", "not zqx"), "\n")
		var headers []string
		for _, m := range check(a.Messages(t.Context(), terms("!zqx"), 0, 50)).Messages {
			headers = append(headers, m.Subject+"\n"+m.From)
		}
		if len(headers) != len(others) {
			t.Fatal(len(headers))
		}
		quotes := regexp.MustCompile(`[\p{Pi}\p{Pf}"＂„｢｣]`)
		var exprs, names []string
		var most []int
		add := func(term string, limit int) {
			exprs = append(exprs, check(mail.Query{{Text: term}, {Text: "zqx", Not: true}}.Expr()))
			names, most = append(names, term), append(most, limit)
		}
		for _, v := range values {
			limit := 0
			if !strings.Contains(v, "zqx") {
				if regexp.MustCompile(`(?i)shop|from|order|new|date|or|not`).MatchString(v) {
					continue
				}
				if quotes.ReplaceAllString(strings.ReplaceAll(v, " ", ""), "") != "" {
					text := regexp.QuoteMeta(strings.Join(strings.Fields(v), " "))
					same := regexp.MustCompile(strings.ReplaceAll(quotes.ReplaceAllString(text, "."), " ", " +"))
					for _, x := range headers {
						if same.MatchString(x) {
							limit++
						}
					}
				}
			}
			for _, f := range []string{"subject", "from"} {
				add(mail.Phrase(f, v), limit)
				add(mail.Part(f, v), limit)
			}
			for _, f := range []string{"to", "attachment"} {
				add(mail.Phrase(f, v), 0)
			}
		}
		cmd := exec.Command(program, "count", "--batch", "--exclude=false", "--query=sexp")
		cmd.Env = append(os.Environ(), "NOTMUCH_CONFIG="+h.Config)
		cmd.Stdin = strings.NewReader(strings.Join(exprs, "\n") + "\n")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		counts := strings.Fields(string(out))
		if err != nil || len(counts) != len(exprs) {
			t.Fatalf("%v: %d counts for %d; the next is %s\n%s", err, len(counts), len(exprs), names[min(len(counts), len(names)-1)], stderr.String())
		}
		bad := 0
		for i, n := range counts {
			if c, err := strconv.Atoi(n); err != nil || c > most[i] && bad < 15 {
				bad++
				t.Errorf("%s matches %s others, not %d", names[i], n, most[i])
			}
		}
	})
}

// The first change does not hide messages from the next, and undo of all of
// them brings everything back.
func TestApplyAll(t *testing.T) {
	each(t, func(t *testing.T, h *testmail.Home, s mail.Service) {
		ctx := t.Context()
		before := h.Run("dump", "--include=tags")
		var r []mail.Request
		for _, tags := range []mail.Tags{{Add: []string{"a"}}, {Add: []string{"b"}, Remove: []string{"a"}}} {
			q := terms("from:bob")
			r = append(r, mail.Request{Query: q, Tags: tags, Preview: check(s.Preview(ctx, q, tags))})
		}
		changes := check(s.ApplyAll(ctx, "me", r))
		for i, c := range changes {
			if c = wait(t, s, c); c.Status != mail.Done || c.Matched != 2 || c.Changed != 2 {
				t.Errorf("%d: %+v", i, c)
			}
		}
		if a, b := h.Run("count", "tag:a"), h.Run("count", "tag:b"); a != "0" || b != "2" {
			t.Error(a, b)
		}
		for _, c := range slices.Backward(changes) {
			wait(t, s, check(s.Undo(ctx, "me", c.ID, false)))
		}
		if after := h.Run("dump", "--include=tags"); after != before {
			t.Error(after)
		}
		known := len(check(s.Changes(ctx)))
		r[1].Tags.Add = []string{"purge"}
		for _, bad := range [][]mail.Request{nil, r, make([]mail.Request, mail.MaxRequests+1)} {
			if _, err := s.ApplyAll(ctx, "me", bad); kind(err) != mail.KindInvalid {
				t.Error(err)
			}
		}
		if n := len(check(s.Changes(ctx))); n != known {
			t.Error("some of a refused batch began")
		}
	})
}

// Programs must read combined queries as they are meant.
func TestCombinedQueries(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a := open(t, h)
		defer a.Close()
		h.Run("tag", "+t", "from:bob or id:shop1@x")
		for _, queries := range [][]mail.Query{
			{terms("subject:4470"), terms(`subject:"winter sale"`)},
			{terms("from:shop.example", "subject:4470"), terms("from:shop.example", "subject:4471"), terms("from:shop.example", "subject:sale")},
			{terms("subject:4470 or subject:4471"), terms("subject:lunch")},
			{terms("!from:shop.example"), terms("subject:4470")},
			{terms("from:shop.example", "!tag:t"), terms("from:bob", "!subject:lunch")},
			{terms("from:shop.example subject:4470"), terms("not tag:t")},
			{terms("from:shop.example and not subject:4470"), terms("tag:t")},
			{terms("subject:/447[01]/"), terms("subject:lunch", "tag:t")},
			{terms(`subject:"/447(0|1)/"`), terms(`tag:"t"`, "from:bob")},
			{terms("date:2000.."), terms("subject:lunch")},
			{terms("date:..1970", "tag:t"), terms("path:two/**", "tag:t")},
			{terms("order", "from:bob"), terms(`"winter sale"`)},
		} {
			want := "(or"
			for _, q := range queries {
				want += " " + check(q.Expr())
			}
			got := check(check(mail.Combine(queries)).Expr())
			ids := func(e string) []string {
				l := strings.Fields(h.Run("search", "--output=messages", "--exclude=false", "--query=sexp", "--", e))
				slices.Sort(l)
				return l
			}
			if w, g := ids(want+")"), ids(got); !slices.Equal(w, g) || len(w) == 0 {
				t.Errorf("%s\nmatches %q\nnot     %q", got, g, w)
			}
		}
	})
}

func TestImpact(t *testing.T) {
	each(t, func(t *testing.T, h *testmail.Home, s mail.Service) {
		ctx := t.Context()
		if i := check(s.Impact(ctx, nil)); i != (mail.Impact{}) {
			t.Error(i)
		}
		save := func(on bool, tags mail.Tags, texts ...string) string {
			return check(s.SaveRule(ctx, "me", mail.Rule{Name: texts[0], Query: terms(texts...), Tags: tags, On: on}, false)).ID
		}
		h.Run("tag", "+a", "+inbox", "id:shop0@x")
		h.Run("tag", "+a", "from:bob")
		shop := save(true, mail.Tags{Add: []string{"a"}, Remove: []string{"inbox"}}, "from:shop.example")
		order := save(false, mail.Tags{Add: []string{"a"}}, "subject:order") // 6 of the shop, 1 of Bob
		none := save(true, mail.Tags{Add: []string{"a"}}, "subject:nosuchword")
		for _, c := range []struct {
			ids  []string
			want mail.Impact
		}{
			{nil, mail.Impact{Rules: 3, Messages: 8, Changes: 7}},
			{[]string{shop}, mail.Impact{Rules: 1, Messages: 7, Changes: 7}},
			{[]string{order}, mail.Impact{Rules: 1, Messages: 7, Changes: 5}},
			{[]string{none, order}, mail.Impact{Rules: 2, Messages: 7, Changes: 5}},
		} {
			if got := check(s.Impact(ctx, c.ids)); got != c.want {
				t.Errorf("%v: %+v, not %+v", c.ids, got, c.want)
			}
		}
		if _, err := s.Impact(ctx, []string{shop, "x"}); kind(err) != mail.KindMissing {
			t.Error(err)
		}
	})
}

// Taking a condition apart must not change what it matches.
func TestSplitKeepsMeaning(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a := open(t, h)
		defer a.Close()
		h.Run("tag", "+t", "from:bob or id:shop1@x")
		h.Run("tag", "+u", "id:shop1@x or id:bob2@x")
		for _, text := range []string{
			"from:shop.example subject:4470", "from:shop.example -subject:4470", "-subject:4470 from:shop.example", "from:shop.example not subject:4470",
			"from:shop.example and not subject:4470 and tag:unread", "not from:shop.example", "not (from:bob or subject:4470)", "not (tag:t tag:u)",
			"tag:t tag:u", "tag:t and tag:u", "tag:t (subject:lunch or from:shop.example)", "(tag:t (subject:lunch or from:shop.example) -from:eve)",
			"not tag:t tag:u", "tag:unread and not tag:t tag:u", "path:one/** path:two/**", "path:one/** and path:two/**", "id:shop0@x id:shop1@x",
			"date:2000.. from:bob", "order bob", "from:bob from:shop.example", "subject:order subject:shipped", "from:/sho/ subject:/447[01]/ tag:t",
			`subject:"your order" -"has shipped"`, "tag:t and (tag:u) and -tag:x", "+order winter", "tag:t or tag:u", "tag:t and tag:u or subject:winter", "is:t tag:u",
			"folder:one folder:two", "tag:t NOT tag:u", "tag:unread -tag:t -tag:u", "tag:unread -tag:t from:shop.example tag:u", "tag:t AND from:bob",
		} {
			ids := func(q mail.Query) []string {
				l := strings.Fields(h.Run("search", "--output=messages", "--exclude=false", "--query=sexp", "--", check(q.Expr())))
				slices.Sort(l)
				return l
			}
			parts := mail.Term{Text: text}.Split()
			if was, now := ids(terms(text)), ids(parts); !slices.Equal(was, now) {
				t.Errorf("%s\nmatches %q\n%v\nmatches %q", text, was, parts, now)
			}
		}
	})
}
