package web

import (
	"cmp"
	"errors"
	"html/template"
	"net/http"
	netmail "net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/internal/rpc"
)

const (
	messagesPage = 50
	sendersPage  = 200
	sampleSize   = 10
)

var functions = template.FuncMap{
	"number": func(n int) string {
		s := strconv.Itoa(n)
		for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
			s = s[:i] + "," + s[i:]
		}
		return s
	},
	"plural": func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	},
	"date": func(t time.Time) string {
		if t.Unix() <= 0 {
			return "no date"
		}
		return t.Local().Format("2006-01-02")
	},
	"datetime": func(t time.Time) string {
		if t.Unix() <= 0 {
			return "no date"
		}
		return t.Local().Format("2006-01-02 15:04")
	},
	"tagterm": func(t string) mail.Term { return mail.Term{Text: mail.Phrase("tag", t)} },
	"from":    func(a string) mail.Term { return mail.Term{Text: mail.Phrase("from", a)} },
	"name":    func(from string) string { n, a := address(from); return cmp.Or(n, a, from) },
	"address": func(from string) string { _, a := address(from); return a },
	"join":    func(l []string) string { return strings.Join(l, ", ") },
	"add":     func(a, b int) int { return a + b },
	"dropaction": func(id, tag string, remove bool) any {
		return struct {
			ID, Tag string
			Remove  bool
		}{id, tag, remove}
	},
	"messagelink": func(id string, s search, at int) string {
		v := s.values()
		if at > 0 {
			v.Set("at", strconv.Itoa(at))
		}
		v.Set("id", id)
		return "message?" + v.Encode()
	},
	"minus":    func(a, b int) int { return a - b },
	"editable": func(s search, page string, keep ...string) editable { return editable{s, page, keep} },
	"rulelink": func(r mail.Rule, now bool) string { return "preview?" + ruleValues(r, now).Encode() },
}

// address splits a From header, as well as it can.
func address(from string) (name, addr string) {
	if a, err := netmail.ParseAddress(from); err == nil {
		return a.Name, a.Address
	}
	if i := strings.LastIndex(from, "<"); i >= 0 {
		addr, _, _ = strings.Cut(from[i+1:], ">")
		return strings.Trim(from[:i], ` "`), strings.TrimSpace(addr)
	}
	return "", strings.TrimSpace(from)
}

// search is a query as it is written in addresses: q for each condition to
// meet, x for each to leave out.
type search struct{ mail.Query }

func readSearch(v url.Values) search {
	var q mail.Query
	for _, t := range v["q"] {
		q = append(q, mail.Term{Text: t})
	}
	for _, t := range v["x"] {
		q = append(q, mail.Term{Text: t, Not: true})
	}
	return search{q.Split()}
}

func (s search) values() url.Values {
	v := url.Values{}
	for _, t := range s.Query {
		if t.Not {
			v.Add("x", t.Text)
		} else {
			v.Add("q", t.Text)
		}
	}
	return v
}

// To links to another page with the same search.
func (s search) To(page string) string {
	if len(s.Query) == 0 {
		return page
	}
	return page + "?" + s.values().Encode()
}

func (s search) And(t mail.Term) search { return search{s.With(t)} }
func (s search) AndNot(t mail.Term) search {
	t.Not = true
	return search{s.With(t)}
}

// Sender returns the term to add for a From header: the address or, when the
// search has that already, the name.
func (s search) Sender(from string) mail.Term {
	name, addr := address(from)
	term := mail.Term{Text: mail.Phrase("from", addr)}
	if name != "" && slices.ContainsFunc(s.Query, func(t mail.Term) bool {
		typed, ok := strings.CutPrefix(t.Text, "from:")
		return !t.Not && (t == term || ok && strings.EqualFold(strings.Trim(typed, `"`), addr))
	}) {
		term.Text = mail.Phrase("from", name)
	}
	return term
}

// name describes the search, for a rule without a name.
func (s search) name() string {
	const most = 100
	var parts []string
	for _, t := range s.Query {
		text := strings.Join(strings.Fields(strings.ReplaceAll(t.Text, `"`, " ")), " ")
		text = strings.NewReplacer(": ", ":", " )", ")").Replace(text) // where a quote was
		if t.Not {
			text = "not " + text
		}
		parts = append(parts, text)
	}
	name := []rune(strings.Join(parts, ", "))
	if len(name) > most {
		name = append(name[:most-1], '…')
	}
	return string(name)
}

// Without returns the search with one term less.
func (s search) Without(i int) search {
	return search{slices.Delete(slices.Clone(s.Query), i, i+1)}
}

// editable is a search in a form. If Page is set, each term has a link to that
// page without the term. Keep has names and values of other fields for the link.
type editable struct {
	search
	Page string
	Keep []string
}

// Delete links to the page without term i.
func (e editable) Delete(i int) string { return e.link(e.Without(i)) }

// Toggle links to the page with term i the other way: met, or left out.
func (e editable) Toggle(i int) string {
	q := slices.Clone(e.Query)
	q[i].Not = !q[i].Not
	return e.link(search{q.Clean()})
}

func (e editable) link(s search) string {
	v := s.values()
	for f := range slices.Chunk(e.Keep, 2) {
		if f[1] != "" {
			v.Set(f[0], f[1])
		}
	}
	if len(v) == 0 {
		v.Set("q", "") // without any, the page of senders shows the last search
	}
	return e.Page + "?" + v.Encode()
}

// pick returns the terms at these positions.
func (s search) pick(at []int) []mail.Term {
	var out []mail.Term
	for _, i := range at {
		if i < len(s.Query) {
			out = append(out, s.Query[i])
		}
	}
	return out
}

func (r *request) show(name, title string, data any) error {
	return r.showError(name, title, data, nil)
}

// showError shows a page that can explain what is wrong with the search, so
// that it can be corrected there. Other errors are returned.
func (r *request) showError(name, title string, data any, err error) error {
	v := view{Title: title, User: r.user.Name, Archive: &r.archive, Here: name, Data: data}
	status := http.StatusOK
	if err != nil {
		e := mail.AsError(err)
		if e.Kind != mail.KindInvalid {
			return err
		}
		v.Error, status = e.Text, rpc.Status(e.Kind)
	}
	r.site.render(r.w, status, name, v)
	return nil
}

// who is the name kept with changes and rules.
func (r *request) who() string { return cmp.Or(r.user.Name, "you") }

func (r *request) redirect(page string) error {
	http.Redirect(r.w, r.Request, "/a/"+url.PathEscape(r.archive.Name)+"/"+page, http.StatusSeeOther)
	return nil
}

func (r *request) start() error {
	sum, err := r.mail.Summary(r.Context())
	if err != nil {
		return err
	}
	info, err := r.mail.Info(r.Context())
	if err != nil {
		return err
	}
	return r.show("start", "Overview", struct {
		mail.Summary
		Program string
		Search  search
	}{sum, info.Program, search{}})
}

// pager links to the pages before and after.
type pager struct {
	First, Last, Total int
	Prev, Next         string
}

func newPager(at func(offset int) string, offset, size, total int) pager {
	p := pager{First: min(offset+1, total), Last: min(offset+size, total), Total: total}
	if offset > 0 {
		p.Prev = at(max(offset-size, 0))
	}
	if offset+size < total {
		p.Next = at(offset + size)
	}
	return p
}

// lastPage is where the last page starts, for addresses that are out of date.
func lastPage(total, size int) int { return max(total-1, 0) / size * size }

func (r *request) offset() int {
	n, _ := strconv.Atoi(r.FormValue("at"))
	return max(n, 0)
}

func (r *request) senders() error {
	if r.URL.RawQuery == "" { // from the menu: go on where the user was
		if last := r.lastSenders(); last != "" {
			return r.redirect("senders?" + last)
		}
	}
	d := struct {
		Search   search
		Find     string
		By       string
		Senders  []mail.Sender
		Messages int // that match
		Listed   int // from the senders shown on all pages
		Pager    pager
	}{Search: readSearch(r.URL.Query()), Find: strings.TrimSpace(r.FormValue("find")), By: r.FormValue("by")}
	all, err := r.mail.Senders(r.Context(), d.Search.Query)
	if err != nil {
		return r.showError("senders", "Senders", d, err)
	}
	d.Messages = all.Messages
	find := strings.ToLower(d.Find)
	for _, s := range all.List {
		if strings.Contains(strings.ToLower(s.Address+"\n"+s.Name), find) {
			d.Senders = append(d.Senders, s)
			d.Listed += s.Count
		}
	}
	switch d.By {
	case "address":
		slices.SortStableFunc(d.Senders, func(a, b mail.Sender) int {
			return strings.Compare(strings.ToLower(a.Address), strings.ToLower(b.Address))
		})
	case "domain":
		domain := func(s mail.Sender) string { return strings.ToLower(s.Address[strings.LastIndex(s.Address, "@")+1:]) }
		slices.SortStableFunc(d.Senders, func(a, b mail.Sender) int { return strings.Compare(domain(a), domain(b)) })
	default:
		d.By = "count"
	}
	at := r.offset()
	if at >= len(d.Senders) {
		at = lastPage(len(d.Senders), sendersPage)
	}
	d.Pager = newPager(func(n int) string {
		v := d.Search.values()
		v.Set("find", d.Find)
		v.Set("by", d.By)
		v.Set("at", strconv.Itoa(n))
		return "senders?" + v.Encode()
	}, at, sendersPage, len(d.Senders))
	d.Senders = d.Senders[at:min(at+sendersPage, len(d.Senders))]
	v := d.Search.values()
	if d.Find != "" {
		v.Set("find", d.Find)
	}
	if d.By != "count" {
		v.Set("by", d.By)
	}
	r.keepSenders(v.Encode())
	return r.show("senders", "Senders", d)
}

func (r *request) messages() error {
	d := struct {
		Search   search
		Messages []mail.Message
		Senders  mail.Senders
		Empty    []mail.Term
		At       int
		Pager    pager
		Info     mail.Info
		Recent   mail.Tags
	}{Search: readSearch(r.URL.Query()), At: r.offset()}
	for field, name := range map[string]string{"pick": "q", "leave": "x"} {
		if text := strings.TrimSpace(r.FormValue(field)); text != "" { // from pick.js
			t := mail.Term{Text: mail.Phrase("subject", text), Not: name == "x"}
			if r.FormValue("part") != "" {
				t.Text = mail.Part("subject", text)
			}
			return r.redirect(search{d.Search.With(t)}.To("messages"))
		}
	}
	var err error
	if d.Info, err = r.mail.Info(r.Context()); err != nil {
		return err
	}
	at := func(n int) string {
		v := d.Search.values()
		v.Set("at", strconv.Itoa(n))
		return "messages?" + v.Encode()
	}
	p, err := r.mail.Messages(r.Context(), d.Search.Query, d.At, messagesPage)
	if err != nil {
		return r.showError("messages", "Messages", d, err)
	}
	if last := lastPage(p.Total, messagesPage); d.At > last {
		return r.redirect(at(last))
	}
	d.Messages, d.Empty = p.Messages, d.Search.pick(p.Empty)
	// Addresses match by their words, so one can bring others with it.
	if slices.ContainsFunc(d.Search.Query, func(t mail.Term) bool { return !t.Not && strings.HasPrefix(t.Text, "from:") }) {
		if d.Senders, err = r.mail.Senders(r.Context(), d.Search.Query); err != nil {
			return err
		}
	}
	d.Pager = newPager(at, d.At, messagesPage, p.Total)
	changes, err := r.mail.Changes(r.Context())
	if err != nil {
		return err
	}
	d.Recent = recentTags(changes)
	return r.show("messages", "Messages", d)
}

// recentTags finds the tags that were last added and last removed. The changes
// come newest first.
func recentTags(changes []mail.Change) mail.Tags {
	const most = 8
	var out mail.Tags
	collect := func(to *[]string, tags []string) {
		for _, t := range tags {
			if len(*to) < most && !slices.Contains(*to, t) {
				*to = append(*to, t)
			}
		}
	}
	for _, c := range changes {
		collect(&out.Add, c.Tags.Add)
		collect(&out.Remove, c.Tags.Remove)
	}
	return out
}

// trait is something about a message that others may share.
type trait struct {
	Label, Value string
	Term         mail.Term
}

// recipients finds the addresses in headers, also in ones that are not valid.
func recipients(headers ...string) []string {
	var out []string
	for _, h := range headers {
		var found []string
		if list, err := netmail.ParseAddressList(h); err == nil {
			for _, a := range list {
				found = append(found, a.Address)
			}
		} else {
			for one := range strings.SplitSeq(h, ",") {
				if _, a := address(one); strings.Contains(a, "@") {
					found = append(found, a)
				}
			}
		}
		for _, a := range found {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

func traits(m mail.Message) []trait {
	var out []trait
	add := func(label, value, field string) {
		if value != "" {
			out = append(out, trait{label, value, mail.Term{Text: mail.Phrase(field, value)}})
		}
	}
	_, from := address(m.From)
	add("Sender", from, "from")
	if _, domain, ok := strings.Cut(from, "@"); ok {
		add("Sender's domain", domain, "from")
	}
	for _, a := range recipients(m.To, m.Cc) {
		add("Recipient", a, "to")
	}
	add("Whole subject", strings.Join(strings.Fields(m.Subject), " "), "subject")
	for _, f := range m.Folders {
		if f == "." {
			out = append(out, trait{"Folder", "the top folder", mail.Term{Text: `folder:""`}})
		} else {
			add("Folder", f, "folder")
		}
	}
	for _, f := range m.Attachments {
		add("Attachment", f, "attachment")
	}
	for _, t := range m.Tags {
		add("Tag", t, "tag")
	}
	return out
}

func (r *request) message() error {
	m, err := r.mail.Message(r.Context(), r.FormValue("id"))
	if err != nil {
		return err
	}
	s := readSearch(r.URL.Query())
	back := s.To("messages")
	if at := r.offset(); at > 0 {
		v := s.values()
		v.Set("at", strconv.Itoa(at))
		back = "messages?" + v.Encode()
	}
	return r.show("message", "Message", struct {
		mail.Message
		Search search
		Traits []trait
		Back   string
	}{m, s, traits(m), back})
}

// form is a change or a rule before it is confirmed.
type form struct {
	Search      search
	Add, Remove string // as typed, separated by commas
	Now, Rule   bool
	ID, Name    string // of the rule
}

func splitTags(s string) []string {
	var out []string
	for t := range strings.SplitSeq(s, ",") {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

func (f form) tags() mail.Tags { return mail.Tags{Add: splitTags(f.Add), Remove: splitTags(f.Remove)} }

func (f form) rule() mail.Rule {
	return mail.Rule{ID: f.ID, Name: f.Name, Query: f.Search.Query, Tags: f.tags(), On: true}
}

func readForm(v url.Values) form {
	// Several values when recent tags are picked.
	tags := func(field string) string { return strings.Join(splitTags(strings.Join(v[field], ",")), ", ") }
	f := form{Search: readSearch(v), Add: tags("add"), Remove: tags("remove"), Now: v.Get("now") != "",
		Rule: v.Get("rule") != "", ID: v.Get("rid"), Name: strings.TrimSpace(v.Get("name"))}
	if f.Rule && f.Name == "" {
		f.Name = f.Search.name()
	}
	return f
}

func ruleValues(r mail.Rule, now bool) url.Values {
	v := search{r.Query}.values()
	v.Set("add", strings.Join(r.Tags.Add, ", "))
	v.Set("remove", strings.Join(r.Tags.Remove, ", "))
	if now {
		v.Set("now", "1")
	} else {
		v.Set("rule", "1")
		v.Set("rid", r.ID)
		v.Set("name", r.Name)
	}
	return v
}

func (f form) check() error {
	if !f.Now && !f.Rule {
		return mail.Invalid("Choose whether to tag these messages, new mail, or both.")
	}
	if f.Rule {
		if _, err := mail.CheckName(f.Name); err != nil {
			return err
		}
	}
	return f.tags().Check()
}

type danger struct{ Tag, Why string }

func dangers(info mail.Info, add []string) []danger {
	var out []danger
	for _, t := range add {
		if why, ok := info.Danger[t]; ok {
			out = append(out, danger{t, why})
		}
	}
	return out
}

func (r *request) preview() error {
	d := struct {
		form
		Tags     mail.Tags
		Preview  mail.Preview
		Messages []mail.Message
		Senders  mail.Senders
		Empty    []mail.Term
		Dangers  []danger
		Info     mail.Info
	}{form: readForm(r.URL.Query())}
	d.Tags = d.tags()
	var err error
	if d.Info, err = r.mail.Info(r.Context()); err != nil {
		return err
	}
	if err := d.check(); err != nil {
		return r.showError("preview", "Check the change", d, err)
	}
	if d.Rule {
		if err := r.duplicate(d.rule()); err != nil {
			return r.showError("preview", "Check the change", d, err)
		}
	}
	// Before the sample: what arrives in between is then not part of it.
	if d.Preview, err = r.mail.Preview(r.Context(), d.Search.Query, d.Tags); err != nil {
		return r.showError("preview", "Check the change", d, err)
	}
	p, err := r.mail.Messages(r.Context(), d.Search.Query, 0, sampleSize)
	if err != nil {
		return r.showError("preview", "Check the change", d, err)
	}
	d.Messages, d.Empty = p.Messages, d.Search.pick(p.Empty)
	if d.Senders, err = r.mail.Senders(r.Context(), d.Search.Query); err != nil {
		return err
	}
	d.Dangers = dangers(d.Info, d.Tags.Add)
	return r.show("preview", "Check the change", d)
}

func (r *request) apply() error {
	if err := r.ParseForm(); err != nil {
		return mail.Invalid("The form cannot be read.")
	}
	f := readForm(r.PostForm)
	if err := f.check(); err != nil {
		return err
	}
	confirmed := r.PostForm.Get("confirmed") != ""
	if f.Rule {
		// The same form sent twice is not a duplicate; the archive sees to that.
		if err := r.duplicate(f.rule()); err != nil && !errors.Is(err, errSameName) {
			return err
		}
		if _, err := r.mail.SaveRule(r.Context(), r.who(), f.rule(), confirmed); err != nil {
			return err
		}
	}
	if !f.Now {
		return r.redirect("rules")
	}
	p := mail.Preview{UUID: r.PostForm.Get("uuid")}
	var err error
	if p.Count, err = strconv.Atoi(r.PostForm.Get("count")); err == nil {
		p.Revision, err = strconv.ParseUint(r.PostForm.Get("revision"), 10, 64)
	}
	if err != nil {
		return mail.Invalid("The form cannot be read.")
	}
	c, err := r.mail.Apply(r.Context(), r.who(), mail.Request{Query: f.Search.Query, Tags: f.tags(), Preview: p, Confirmed: confirmed})
	if err != nil {
		if f.Rule {
			e := mail.AsError(err)
			return &mail.Error{Kind: e.Kind, Text: "The rule was saved, but no mail was tagged. " + e.Text}
		}
		return err
	}
	return r.redirect("history/" + c.ID)
}

func (r *request) history() error {
	c, err := r.mail.Changes(r.Context())
	if err != nil {
		return err
	}
	if slices.ContainsFunc(c, mail.Change.Busy) {
		r.w.Header().Set("Refresh", "3")
	}
	return r.show("history", "History", c)
}

func (r *request) change() error {
	c, err := r.mail.Change(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if c.Busy() {
		r.w.Header().Set("Refresh", "1")
	}
	info, err := r.mail.Info(r.Context())
	if err != nil {
		return err
	}
	return r.show("change", "Change", struct {
		mail.Change
		Search  search
		Dangers []danger // that undo would bring back
	}{c, search{c.Query}, dangers(info, c.Tags.Remove)})
}

func (r *request) undo() error {
	c, err := r.mail.Undo(r.Context(), r.who(), r.PostFormValue("id"), r.PostFormValue("confirmed") != "")
	if err != nil {
		return err
	}
	return r.redirect("history/" + c.ID)
}

func (r *request) rules() error {
	info, err := r.mail.Info(r.Context())
	if err != nil {
		return err
	}
	rules, err := r.mail.Rules(r.Context())
	if err != nil {
		return err
	}
	blocks := ruleBlocks(rules)
	var impact string
	if i, err := r.mail.Impact(r.Context(), nil); err == nil { // the page is useful without it
		impact = impactText(i, false, false)
	}
	return r.show("rules", "Rules", struct {
		Rules   []ruleBlock
		Grouped bool
		Info    mail.Info
		Impact  string
	}{blocks, slices.ContainsFunc(blocks, func(b ruleBlock) bool { return len(b.Rows) > 1 }), info, impact})
}

// ruleRow is a rule on the page of rules. Number tells when it runs, and
// Differs which condition sets it apart in its group, or is -1.
type ruleRow struct {
	mail.Rule
	Search          search
	Number, Differs int
}

// ruleBlock is one rule, or a group that can be combined.
type ruleBlock struct{ Rows []ruleRow }

// Same says that the rules do not differ at all.
func (b ruleBlock) Same() bool {
	return !slices.ContainsFunc(b.Rows, func(r ruleRow) bool { return !r.Rule.Same(b.Rows[0].Rule) })
}

// Combine links to the page for that, if it takes so many.
func (b ruleBlock) Combine() string {
	if len(b.Rows) > maxCombine {
		return ""
	}
	v := url.Values{}
	for _, r := range b.Rows {
		v.Add("id", r.ID)
	}
	return "rules/combine?" + v.Encode()
}

// ruleBlocks puts each group where its first rule is.
func ruleBlocks(rules []mail.Rule) []ruleBlock {
	row := func(i, differs int) ruleRow { return ruleRow{rules[i], search{rules[i].Query}, i + 1, differs} }
	groups, member := map[int]mail.Group{}, map[int]bool{}
	for _, g := range mail.Groups(rules) {
		groups[g.Rules[0]] = g
		for _, i := range g.Rules {
			member[i] = true
		}
	}
	var out []ruleBlock
	for i := range rules {
		var b ruleBlock
		if g, ok := groups[i]; ok {
			for j, at := range g.Rules {
				b.Rows = append(b.Rows, row(at, g.Terms[j]))
			}
			if b.Same() {
				for j := range b.Rows {
					b.Rows[j].Differs = -1
				}
			}
		} else if !member[i] {
			b.Rows = []ruleRow{row(i, -1)}
		} else {
			continue
		}
		out = append(out, b)
	}
	return out
}

// impact is for rules.js, when the selection changes.
func (r *request) impact() error {
	v := r.URL.Query()
	i, err := r.mail.Impact(r.Context(), v["id"])
	if err != nil {
		return err
	}
	r.w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, err = r.w.Write([]byte(impactText(i, len(v["id"]) > 0, v.Get("shown") != "")))
	return err
}

// impactText describes the impact of some rules or of all. Some are those that
// are selected, or else those that the search box shows.
func impactText(i mail.Impact, some, shown bool) string {
	number := functions["number"].(func(int) string)
	who := "All " + number(i.Rules) + " rules together match "
	switch {
	case some && shown && i.Rules == 1:
		who = "The rule shown matches "
	case some && shown:
		who = "The " + number(i.Rules) + " rules shown together match "
	case some && i.Rules == 1:
		who = "The selected rule matches "
	case some:
		who = "The " + number(i.Rules) + " selected rules together match "
	case i.Rules == 1:
		who = "The rule matches "
	}
	what := number(i.Messages) + " messages"
	if i.Messages == 1 {
		what = "1 message"
	}
	switch {
	case i.Messages == 0:
		return who + "no message."
	case i.Changes == 0:
		return who + what + ", already tagged."
	default:
		return who + what + ". Tagging existing mail would change " + number(i.Changes) + "."
	}
}

func (r *request) rule(id string) (mail.Rule, error) {
	rules, err := r.mail.Rules(r.Context())
	if err != nil {
		return mail.Rule{}, err
	}
	for _, u := range rules {
		if u.ID == id {
			return u, nil
		}
	}
	return mail.Rule{}, mail.Missing("That rule does not exist any more.")
}

func (r *request) editRule() error {
	u, err := r.rule(r.FormValue("id"))
	if err != nil {
		return err
	}
	return r.show("editrule", "Edit rule", struct {
		mail.Rule
		Search search
	}{u, search{u.Query}})
}

// several is a rule on the page that asks about several.
type several struct {
	mail.Rule
	Search  search
	Preview mail.Preview
	Dangers []danger
}

// Seen tells whether a rule is still the one that was shown.
func (s several) Seen() string { return seen(s.Rule) }
func seen(u mail.Rule) string  { return strconv.FormatInt(u.When.UnixNano(), 10) }

// picked returns the rules with these IDs, in the order they run in.
func (r *request) picked(ids []string) ([]several, error) {
	if len(ids) == 0 {
		return nil, mail.Invalid("Select at least one rule first.")
	}
	rules, err := r.mail.Rules(r.Context())
	if err != nil {
		return nil, err
	}
	info, err := r.mail.Info(r.Context())
	if err != nil {
		return nil, err
	}
	var out []several
	for _, u := range rules {
		if slices.Contains(ids, u.ID) {
			out = append(out, several{Rule: u, Search: search{u.Query}, Dangers: dangers(info, u.Tags.Add)})
		}
	}
	for _, id := range ids {
		if !slices.ContainsFunc(rules, func(u mail.Rule) bool { return u.ID == id }) {
			return nil, mail.Missing("One of these rules does not exist any more.")
		}
	}
	return out, nil
}

// unchanged checks that the rules are still as they were on the page that the
// form came from.
func (r *request) unchanged(rules []several) error {
	ids, was := r.PostForm["id"], r.PostForm["seen"]
	for _, u := range rules {
		if i := slices.Index(ids, u.ID); i < 0 || i >= len(was) || was[i] != u.Seen() {
			return mail.Conflict("The rule “%s” was changed since. Nothing was done; start again.", u.Name)
		}
	}
	return nil
}

// about says which rule an error is about.
func about(u mail.Rule, err error) error {
	e := mail.AsError(err)
	return &mail.Error{Kind: e.Kind, Text: "The rule “" + u.Name + "”: " + e.Text}
}

// askSeveral shows rules before something is done with all of them.
func (r *request) askSeveral(title string, tag bool, rules []several) error {
	return r.show("several", title, struct {
		Rules   []several
		Tag     bool // existing mail, or else turn them on
		Dangers bool
	}{rules, tag, slices.ContainsFunc(rules, func(u several) bool { return len(u.Dangers) > 0 })})
}

func (r *request) turnRules() error {
	on := r.PostFormValue("on") != "" // reads the form, too
	rules, err := r.picked(r.PostForm["id"])
	if err != nil {
		return err
	}
	confirmed := r.PostForm.Get("confirmed") != ""
	if confirmed {
		if err := r.unchanged(rules); err != nil {
			return err
		}
	}
	// Some may be done already, in another tab.
	rules = slices.DeleteFunc(rules, func(u several) bool { return u.On == on })
	if on && !confirmed && slices.ContainsFunc(rules, func(u several) bool { return len(u.Dangers) > 0 }) {
		if len(rules) == 1 {
			return r.redirect("preview?" + ruleValues(rules[0].Rule, false).Encode())
		}
		return r.askSeveral("Turn on rules", false, rules)
	}
	for i, u := range rules {
		u.On = on
		if _, err := r.mail.SaveRule(r.Context(), r.who(), u.Rule, confirmed || !on); err != nil {
			err := about(u.Rule, err)
			if i > 0 {
				err = &mail.Error{Kind: mail.AsError(err).Kind, Text: err.Error() + " Those before it were changed."}
			}
			return err
		}
	}
	return r.redirect("rules")
}

// previewRules is about tagging existing mail with several rules.
func (r *request) previewRules() error {
	rules, err := r.picked(r.URL.Query()["id"])
	if err != nil {
		return err
	}
	if len(rules) == 1 {
		return r.redirect("preview?" + ruleValues(rules[0].Rule, true).Encode())
	}
	if len(rules) > mail.MaxRequests {
		return mail.Invalid("Select up to %d rules at once.", mail.MaxRequests)
	}
	for i := range rules {
		u := &rules[i]
		if u.Preview, err = r.mail.Preview(r.Context(), u.Query, u.Tags); err != nil {
			return about(u.Rule, err)
		}
	}
	return r.askSeveral("Tag existing mail", true, rules)
}

func (r *request) applyRules() error {
	if err := r.ParseForm(); err != nil {
		return mail.Invalid("The form cannot be read.")
	}
	rules, err := r.picked(r.PostForm["id"])
	if err != nil {
		return err
	}
	if err := r.unchanged(rules); err != nil {
		return err
	}
	requests := make([]mail.Request, len(rules))
	for n, u := range rules {
		i := slices.Index(r.PostForm["id"], u.ID)
		q := mail.Request{Query: u.Query, Tags: u.Tags, Confirmed: r.PostForm.Get("confirmed") != ""}
		uuids, counts, revisions := r.PostForm["uuid"], r.PostForm["count"], r.PostForm["revision"]
		if i >= min(len(uuids), len(counts), len(revisions)) {
			return mail.Invalid("The form cannot be read.")
		}
		q.Preview.UUID = uuids[i]
		if q.Preview.Count, err = strconv.Atoi(counts[i]); err == nil {
			q.Preview.Revision, err = strconv.ParseUint(revisions[i], 10, 64)
		}
		if err != nil {
			return mail.Invalid("The form cannot be read.")
		}
		requests[n] = q
	}
	if _, err := r.mail.ApplyAll(r.Context(), r.who(), requests); err != nil {
		return err
	}
	return r.redirect("history")
}

// maxCombine leaves room in the query that compares the rules.
const maxCombine = 30

// combine makes one rule of several that do the same to different mail.
func (r *request) combine(rules []several) (mail.Rule, error) {
	var none mail.Rule
	if len(rules) < 2 || len(rules) > maxCombine {
		return none, mail.Invalid("Select 2 to %d rules to combine.", maxCombine)
	}
	same := func(a, b []string) bool {
		return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
	}
	out := rules[0].Rule
	queries := make([]mail.Query, len(rules))
	named := false
	for i, u := range rules {
		switch {
		case u.Broken != "":
			return none, about(u.Rule, mail.Invalid("It cannot work now. %s", u.Broken))
		case !same(u.Tags.Add, out.Tags.Add) || !same(u.Tags.Remove, out.Tags.Remove):
			return none, mail.Invalid("Only rules with the same tags can be combined. “%s” and “%s” differ.", out.Name, u.Name)
		case u.On != out.On:
			return none, mail.Invalid("Some of these rules are on and some are off. Turn all of them on or off first.")
		}
		queries[i] = u.Query
		if !named && u.Name != u.Search.name() { // someone chose it
			out.Name, named = u.Name, true
		}
	}
	var err error
	if out.Query, err = mail.Combine(queries); err != nil {
		return none, err
	}
	if !named {
		out.Name = search{out.Query}.name()
	}
	return out, r.sameMail(out, queries)
}

// sameMail makes sure that a combined rule matches what the others do, in the
// mail that is there. The texts of conditions are free, so how they read next
// to each other is up to notmuch.
func (r *request) sameMail(u mail.Rule, queries []mail.Query) error {
	combined, err := u.Query.Expr()
	if err != nil {
		return err
	}
	more := slices.Clone(u.Query)
	for _, q := range queries {
		e, err := q.Expr()
		if err != nil {
			return err
		}
		more = append(more, mail.Term{Text: mail.Sexp(e), Not: true})
	}
	differ := []mail.Query{more}
	for _, q := range queries {
		differ = append(differ, append(slices.Clone(q), mail.Term{Text: mail.Sexp(combined), Not: true}))
	}
	for _, q := range differ {
		p, err := r.mail.Preview(r.Context(), q, u.Tags)
		if err != nil {
			return err
		}
		if p.Count > 0 {
			return mail.Invalid("These rules cannot be combined: together their conditions would match other mail than they do now.")
		}
	}
	return nil
}

func (r *request) previewCombined() error {
	rules, err := r.picked(r.URL.Query()["id"])
	if err != nil {
		return err
	}
	u, err := r.combine(rules)
	if err != nil {
		return err
	}
	p, err := r.mail.Preview(r.Context(), u.Query, u.Tags)
	if err != nil {
		return err
	}
	return r.show("combine", "Combine rules", struct {
		mail.Rule
		Search  search
		Count   int
		Rules   []several
		Dangers []danger
	}{u, search{u.Query}, p.Count, rules, rules[0].Dangers})
}

func (r *request) combineRules() error {
	if err := r.ParseForm(); err != nil {
		return mail.Invalid("The form cannot be read.")
	}
	rules, err := r.picked(r.PostForm["id"])
	if err != nil {
		return err
	}
	if err := r.unchanged(rules); err != nil {
		return err
	}
	u, err := r.combine(rules)
	if err != nil {
		return err
	}
	if name := strings.TrimSpace(r.PostForm.Get("name")); name != "" {
		u.Name = name
	}
	// It takes the place of the first. The others go last: if something fails
	// before that, they are still there and do no harm.
	if u, err = r.mail.SaveRule(r.Context(), r.who(), u, !u.On || r.PostForm.Get("confirmed") != ""); err != nil {
		return err
	}
	for _, old := range rules[1:] {
		if err := r.mail.DeleteRule(r.Context(), old.ID); err != nil {
			e := mail.AsError(err)
			return &mail.Error{Kind: e.Kind, Text: "The combined rule was saved, but “" + old.Name + "” is still there. " + e.Text}
		}
	}
	return r.redirect("rules#rule-" + u.ID)
}

var errSameName = errors.New("the rule with the same name")

// duplicate gives an error if another rule does the same as u already. Rules
// that are stored are left alone unless they change.
func (r *request) duplicate(u mail.Rule) error {
	rules, err := r.mail.Rules(r.Context())
	if err != nil {
		return err
	}
	if slices.ContainsFunc(rules, func(old mail.Rule) bool { return old.ID == u.ID && old.Same(u) }) {
		return nil
	}
	for _, old := range rules {
		if old.ID == u.ID || !old.Same(u) {
			continue
		}
		off := ""
		if !old.On {
			off = " It is off; you can turn it on."
		}
		err := mail.Conflict("The rule “%s” does the same already.%s", old.Name, off)
		if u.ID == "" && old.Name == u.Name {
			return errors.Join(err, errSameName)
		}
		return err
	}
	return nil
}

// dropTerm takes one condition out of a rule.
func (r *request) dropTerm() error {
	u, err := r.rule(r.PostFormValue("id"))
	if err != nil {
		return err
	}
	i := slices.Index(u.Query, mail.Term{Text: r.PostFormValue("term"), Not: r.PostFormValue("not") != ""})
	if i < 0 { // done already, in another tab
		return r.redirect("rules#rule-" + u.ID)
	}
	if len(u.Query) == 1 {
		return mail.Invalid("A rule needs a condition. Delete the rule instead.")
	}
	u.Query = search{u.Query}.Without(i).Query
	if err := r.duplicate(u); err != nil {
		return err
	}
	info, err := r.mail.Info(r.Context())
	if err != nil {
		return err
	}
	if u.On && len(dangers(info, u.Tags.Add)) > 0 { // it will match more, which has to be confirmed there
		return r.redirect("preview?" + ruleValues(u, false).Encode())
	}
	if _, err := r.mail.SaveRule(r.Context(), r.who(), u, !u.On); err != nil {
		return about(u, err)
	}
	return r.redirect("rules#rule-" + u.ID)
}

// dropAction takes one tag to add or remove out of a rule.
func (r *request) dropAction() error {
	u, err := r.rule(r.PostFormValue("id"))
	if err != nil {
		return err
	}
	tags := &u.Tags.Add
	if r.PostFormValue("remove") != "" {
		tags = &u.Tags.Remove
	}
	i := slices.Index(*tags, r.PostFormValue("tag"))
	if i < 0 { // done already, in another tab
		return r.redirect("rules#rule-" + u.ID)
	}
	if len(u.Tags.Add)+len(u.Tags.Remove) == 1 {
		return mail.Invalid("A rule needs a tag to add or remove. Delete the rule instead.")
	}
	*tags = slices.Delete(slices.Clone(*tags), i, i+1)
	if err := r.duplicate(u); err != nil {
		return err
	}
	// It does less than before: what is left was confirmed already.
	if _, err := r.mail.SaveRule(r.Context(), r.who(), u, true); err != nil {
		return about(u, err)
	}
	return r.redirect("rules#rule-" + u.ID)
}

func (r *request) moveRule() error {
	by := 1
	if r.PostFormValue("up") != "" {
		by = -1
	}
	if err := r.mail.MoveRule(r.Context(), r.PostFormValue("id"), by); err != nil {
		return err
	}
	return r.redirect("rules")
}

func (r *request) dropRule() error {
	if err := r.mail.DeleteRule(r.Context(), r.PostFormValue("id")); err != nil {
		return err
	}
	return r.redirect("rules")
}
