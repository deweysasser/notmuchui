package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/rs/zerolog"

	"github.com/deweysasser/notmuchui/internal/archive"
	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/internal/testmail"
)

// provider is an identity provider that signs everyone in as next.
type provider struct {
	*httptest.Server
	key    *rsa.PrivateKey
	next   map[string]any
	info   map[string]any // userinfo, if not nil
	change func(claims map[string]any)
	asked  url.Values
}

func newProvider(t *testing.T) *provider {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &provider{key: key}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/auth", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "userinfo_endpoint": p.URL + "/userinfo", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, _ *http.Request) { reply(w, p.info) })
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		p.asked = r.URL.Query()
		http.Redirect(w, r, p.asked.Get("redirect_uri")+"?code=c&state="+url.QueryEscape(p.asked.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if r.FormValue("code") != "c" || p.asked.Get("code_challenge_method") != "S256" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != p.asked.Get("code_challenge") {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		claims := map[string]any{"iss": p.URL, "aud": "client", "exp": time.Now().Add(time.Hour).Unix(), "nonce": p.asked.Get("nonce")}
		for k, v := range p.next {
			claims[k] = v
		}
		if p.change != nil {
			p.change(claims)
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k"))
		if err != nil {
			t.Error(err)
		}
		token, err := jwt.Signed(signer).Claims(claims).Serialize()
		if err != nil {
			t.Error(err)
		}
		reply(w, map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": token})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

// none is an archive that fails the test when it is used.
type none struct {
	mail.Service
	t *testing.T
}

func (n none) Info(context.Context) (mail.Info, error) {
	n.t.Error("used an archive without permission")
	return mail.Info{}, nil
}

type site struct {
	*httptest.Server
	t *testing.T
	p *provider
}

// newSite serves two archives, for the groups a and b.
func newSite(t *testing.T, a, b mail.Service) site {
	p := newProvider(t)
	var s *Site
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.ServeHTTP(w, r) }))
	srv.StartTLS()
	t.Cleanup(srv.Close)
	var err error
	s, err = New(Config{PublicURL: srv.URL, OIDC: &OIDC{Issuer: p.URL, ClientID: "client", ClientSecret: "s",
		RedirectURL: srv.URL + "/oidc/callback", GroupsClaim: "groups", Scopes: []string{"groups"}},
		Archives: []Archive{{Name: "a", Title: "Mail of A", Service: a, Groups: []string{"a"}},
			{Name: "b", Title: "Mail of B", Service: b, Groups: []string{"b"}, Subjects: []string{"boss"}}}}, zerolog.New(zerolog.NewTestWriter(t)))
	if err != nil {
		t.Fatal(err)
	}
	return site{srv, t, p}
}

func (s site) browser() *http.Client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		s.t.Fatal(err)
	}
	c := *s.Client()
	c.Jar = jar
	return &c
}

func (s site) signedIn(sub string, groups ...string) *http.Client {
	s.t.Helper()
	s.p.next = map[string]any{"sub": sub, "preferred_username": sub + "-name", "groups": groups}
	c := s.browser()
	s.get(c, "/")
	return c
}

func (s site) get(c *http.Client, path string) (int, string) {
	s.t.Helper()
	r, err := c.Get(s.URL + path)
	return s.read(r, err)
}

func (s site) post(c *http.Client, path string, form url.Values, header ...string) (int, string) {
	s.t.Helper()
	r, err := http.NewRequest(http.MethodPost, s.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		s.t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	resp, err := c.Do(r)
	return s.read(resp, err)
}

func (s site) read(r *http.Response, err error) (int, string) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return r.StatusCode, string(b)
}

var routes = []string{"GET ", "GET senders", "GET messages", "GET message?id=x", "GET preview?q=x&add=y&now=1", "POST apply", "GET history",
	"GET history/x", "POST undo", "GET rules", "GET rules/edit?id=x", "POST rules/turn", "POST rules/move", "POST rules/drop",
	"GET rules/tag?id=x", "POST rules/tag", "POST rules/term", "POST rules/action", "GET rules/combine?id=x", "GET rules/impact", "POST rules/combine"}

func (s site) each(c *http.Client, archive string, f func(route string, status int, body string)) {
	for _, r := range routes {
		method, path, _ := strings.Cut(r, " ")
		path = "/a/" + archive + "/" + path
		var status int
		var body string
		if method == "GET" {
			status, body = s.get(c, path)
		} else {
			status, body = s.post(c, path, url.Values{"id": {"x"}})
		}
		f(r, status, body)
	}
}

func TestOnlyOwnArchive(t *testing.T) {
	s := newSite(t, none{t: t}, none{t: t})
	b := s.signedIn("bea", "b")
	s.each(b, "a", func(route string, status int, body string) {
		if status != http.StatusNotFound || strings.Contains(body, "Mail of A") {
			t.Errorf("%s: %d", route, status)
		}
	})
	_, missing := s.get(b, "/a/nothing/")
	if _, body := s.get(b, "/a/a/"); body != missing {
		t.Error("tells that the archive exists")
	}
	stranger := s.signedIn("eve", "c")
	if status, body := s.get(stranger, "/"); status != http.StatusForbidden || !strings.Contains(body, "eve-name") {
		t.Error(status, body)
	}
	if status, body := s.get(s.signedIn("both", "a", "b"), "/"); status != 200 || !strings.Contains(body, "Mail of A") || !strings.Contains(body, "Mail of B") {
		t.Error(status, body)
	}
}

// Nothing is served without a session, whatever the path.
func TestLoginIsNeeded(t *testing.T) {
	s := newSite(t, none{t: t}, none{t: t})
	c := s.browser()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	s.each(c, "a", func(route string, status int, _ string) {
		if status != http.StatusSeeOther {
			t.Errorf("%s: %d", route, status)
		}
	})
}

type noMail struct{ mail.Service }

func (noMail) Info(context.Context) (mail.Info, error)       { return mail.Info{NewTag: "new"}, nil }
func (noMail) Summary(context.Context) (mail.Summary, error) { return mail.Summary{}, nil }

func TestSessions(t *testing.T) {
	s := newSite(t, noMail{}, noMail{})
	c := s.signedIn("al", "a")
	if status, body := s.get(c, "/a/a/"); status != 200 || !strings.Contains(body, "al-name") {
		t.Error(status, body)
	}
	if s.p.asked.Get("code_challenge_method") != "S256" || s.p.asked.Get("scope") != "openid groups" {
		t.Error(s.p.asked)
	}
	u, _ := url.Parse(s.URL)
	for _, k := range c.Jar.Cookies(u) {
		if !strings.HasPrefix(k.Name, "__Host-") {
			t.Error(k.Name)
		}
	}
	// Other sites cannot act for the user.
	if status, _ := s.post(c, "/logout", nil, "Sec-Fetch-Site", "cross-site"); status != http.StatusForbidden {
		t.Error(status)
	}
	if status, _ := s.post(c, "/a/a/undo", nil, "Sec-Fetch-Site", "", "Origin", "https://evil.example"); status != http.StatusForbidden {
		t.Error(status)
	}
	old := *c
	if status, body := s.post(c, "/logout", nil); status != 200 || !strings.Contains(body, "Signed out") {
		t.Error(status, body)
	}
	old.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if status, _ := s.get(&old, "/a/a/"); status != http.StatusSeeOther {
		t.Error("still signed in")
	}
	if status, _ := s.get(s.signedIn("boss"), "/a/b/"); status != 200 {
		t.Error("a subject cannot use the archive")
	}
}

func TestBadSignIns(t *testing.T) {
	s := newSite(t, noMail{}, noMail{})
	for name, change := range map[string]func(map[string]any){
		"nonce":    func(c map[string]any) { c["nonce"] = "x" },
		"audience": func(c map[string]any) { c["aud"] = "other" },
		"issuer":   func(c map[string]any) { c["iss"] = "https://other.example" },
		"expired":  func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() },
	} {
		s.p.change = change
		s.p.next = map[string]any{"sub": "al", "groups": []string{"a"}}
		c := s.browser()
		if status, _ := s.get(c, "/"); status != http.StatusForbidden {
			t.Errorf("%s: %d", name, status)
		}
	}
	s.p.change = nil
	if status, _ := s.get(s.browser(), "/oidc/callback?code=c&state=x"); status != http.StatusBadRequest {
		t.Error(status)
	}
	// A sign-in that was begun by someone else, or is old, is not accepted.
	c := s.browser()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	s.get(c, "/login")
	if status, _ := s.get(c, "/oidc/callback?code=c&state=x"); status != http.StatusBadRequest {
		t.Error(status)
	}
	site, err := New(Config{PublicURL: "https://x.example", OIDC: &OIDC{}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	old, err := site.sealLogin(login{State: "s", End: time.Now().Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := site.openLogin(old); ok {
		t.Error("accepted an old sign-in")
	}
	// Groups that are only in the user's details, which must be the same user's.
	s.p.next = map[string]any{"sub": "al"}
	s.p.info = map[string]any{"sub": "al", "groups": []string{"a"}}
	if status, _ := s.get(s.browser(), "/a/a/"); status != 200 {
		t.Error(status)
	}
	s.p.info["sub"] = "other"
	if status, _ := s.get(s.browser(), "/a/a/"); status != http.StatusForbidden {
		t.Error(status)
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{"/a/x/messages?q=a%22b": "/a/x/messages?q=a%22b", "": "/", "//evil.example": "/", "https://evil.example": "/",
		`/\evil.example`: "/", "evil": "/", "/a\nb": "/"} {
		if got := safeNext(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestLocalToken(t *testing.T) {
	s, err := New(Config{PublicURL: "http://127.0.0.1:1", LocalToken: "secret", Archives: []Archive{{Name: "m", Service: noMail{}}}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login?token=secret", nil))
	if c := w.Result().Cookies(); w.Header().Get("Location") != "/a/m/" || len(c) != 1 || c[0].Path != "/a/m/" {
		t.Errorf("%v %v", w.Header(), c)
	}
	// Signing out ends the session, not just the cookie.
	cookie := w.Result().Cookies()[0]
	for _, step := range []struct {
		method, path string
		want         int
	}{{"GET", "/a/m/", 200}, {"POST", "/a/m/logout", 303}, {"GET", "/a/m/", 303}} {
		r := httptest.NewRequest(step.method, step.path, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		if s.ServeHTTP(w, r); w.Code != step.want {
			t.Errorf("%s: %d", step.path, w.Code)
		}
	}
	for path, want := range map[string]int{"/login": 403, "/login?token=": 403, "/login?token=x": 403, "/login?token=secret": 303, "/oidc/callback": 404} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func hidden(body string) url.Values {
	v := url.Values{}
	_, form, ok := strings.Cut(body, `action="apply"`)
	form, _, end := strings.Cut(form, "</form>")
	if !ok || !end {
		panic("no form for apply in\n" + body)
	}
	unescape := strings.NewReplacer("&#34;", `"`, "&amp;", "&", "&lt;", "<", "&gt;", ">", "&#39;", "'", "&#43;", "+")
	for _, m := range regexp.MustCompile(`<input type="hidden" name="(\w+)" value="([^"]*)">`).FindAllStringSubmatch(form, -1) {
		v.Add(m[1], unescape.Replace(m[2]))
	}
	return v
}

// The whole way, from a sender to tagged mail, a rule, and undo.
func TestJourney(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a, err := archive.Open(t.Context(), archive.Config{Program: program, NotmuchConfig: h.Config, StateDir: t.TempDir(), NewTag: "new",
			Danger: map[string]string{"purge": "it is deleted"}}, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		s := newSite(t, a, none{t: t})
		c := s.signedIn("al", "a")
		has := func(what string, status int, body string, texts ...string) {
			t.Helper()
			if status != 200 {
				t.Fatalf("%s: %d %s", what, status, body)
			}
			for _, x := range texts {
				if !strings.Contains(body, x) {
					t.Errorf("%s has no %s:\n%s", what, x, body)
				}
			}
		}
		status, body := s.get(c, "/")
		has("start", status, body, "10 messages", "10 unread", `href="senders?q=tag%3A%22unread%22"`)
		status, body = s.get(c, "/a/a/senders?q=tag:unread")
		has("senders", status, body, "3 senders, 10 messages", "news@shop.example", `href="messages?q=tag%3Aunread&amp;q=from%3A%22news%40shop.example%22"`)
		status, body = s.get(c, "/a/a/senders?find=BOB")
		has("find", status, body, "1 sender, 2 of 10 messages")
		status, body = s.get(c, "/a/a/messages?q=from:eve")
		has("hostile subject", status, body, "&lt;script&gt;alert(1)", "message?id=odd%2520%22id%5C%40x")
		if strings.Contains(body, "<script>alert") {
			t.Error("mail is not escaped")
		}
		status, body = s.get(c, "/a/a/message?q=from:eve&id=odd%2520%22id%5C%40x")
		has("message", status, body, "body of odd", "eve@example.net", "leave out")
		status, body = s.get(c, "/a/a/messages?q=date:rubbish..")
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, `value="date:rubbish.."`) {
			t.Error("a bad search cannot be corrected", status, body)
		}

		status, body = s.get(c, "/a/a/messages?q=from:shop.example&pick=your+order")
		has("pick", status, body, "6 messages", `value="subject:&#34;your order&#34;"`)
		status, body = s.get(c, "/a/a/messages?q=from:shop.example")
		has("sender's address first", status, body, `href="messages?q=from%3Ashop.example&amp;q=from%3A%22news%40shop.example%22">The Shop</a>`)
		status, body = s.get(c, "/a/a/messages?q=from:%22news@shop.example%22")
		has("then the name", status, body, `href="messages?q=from%3A%22news%40shop.example%22&amp;q=from%3A%22The&#43;Shop%22">The Shop</a>`)
		status, body = s.get(c, "/a/a/messages?q=from:%22news@shop.example%22&q=from:%22The+Shop%22")
		has("address and name", status, body, "7 messages")
		status, body = s.get(c, "/a/a/messages?q=tag:unread&q=from:shop.example&x=subject:4470&at=0")
		has("delete a condition", status, body,
			`href="messages?q=from%3Ashop.example&amp;x=subject%3A4470" title="Delete" aria-label="Delete tag:unread"`,
			`href="messages?q=tag%3Aunread&amp;x=subject%3A4470" title="Delete"`,
			`href="messages?q=tag%3Aunread&amp;q=from%3Ashop.example" title="Delete" aria-label="Delete not subject:4470"`)
		has("switch a condition", status, body,
			`<a class="toggle" href="messages?q=from%3Ashop.example&amp;x=tag%3Aunread&amp;x=subject%3A4470" title="Leave this out">match</a>`,
			`<a class="toggle" href="messages?q=tag%3Aunread&amp;q=from%3Ashop.example&amp;q=subject%3A4470" title="Match this">not</a>`)
		status, body = s.get(c, "/a/a/messages?q=from:shop.example+-subject:4470")
		has("typed together", status, body, "6 messages", `name="q" value="from:shop.example"`, `name="x" value="subject:4470"`)
		status, body = s.get(c, "/a/a/messages?q=tag:unread")
		has("delete the only condition", status, body, `href="messages?q=" title="Delete"`)
		if n := strings.Count(body, `title="Delete"`); n != 1 {
			t.Errorf("%d conditions can be deleted, not 1", n)
		}
		status, body = s.get(c, "/a/a/senders?q=tag:unread&x=from:eve&find=bob&by=domain&at=0")
		has("delete a condition of senders", status, body,
			`href="senders?by=domain&amp;find=bob&amp;x=from%3Aeve" title="Delete" aria-label="Delete tag:unread"`,
			`href="senders?by=domain&amp;find=bob&amp;q=tag%3Aunread" title="Delete" aria-label="Delete not from:eve"`)
		status, body = s.get(c, "/a/a/messages?q=from:shop.example&leave=our+ord&part=1")
		has("leave out", status, body, "1 message<", `name="x"`)
		status, body = s.get(c, "/a/a/messages?q=from:example&x=subject:nosuchword")
		has("useless condition", status, body, "leaves nothing out", "From 3 senders", "leave out")
		status, body = s.get(c, "/a/a/messages?q=from:example&at=500")
		has("page that is gone", status, body, "10 messages")
		if status, _ = s.get(c, "/a/a/preview?q=*&remove=new&now=1"); status != http.StatusUnprocessableEntity {
			t.Error("the preview takes a reserved tag", status)
		}

		q := url.Values{"q": {"from:shop.example", `subject:"your order"`}, "x": {"subject:4470"}, "add": {"receipts, a b"}, "remove": {"unread"},
			"now": {"1"}, "rule": {"1"}, "name": {"Shop"}}
		status, body = s.get(c, "/a/a/preview?"+q.Encode())
		has("preview", status, body, "<strong>5 messages</strong>", "+receipts", "a b", "Tag 5 messages and save the rule")
		if h.Run("count", "tag:receipts") != "0" {
			t.Error("a preview changed something")
		}
		status, body = s.post(c, "/a/a/apply", hidden(body))
		has("change", status, body)
		for range 100 {
			if h.Run("count", "tag:receipts and not tag:unread") == "5" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		changes, err := a.Changes(t.Context())
		if err != nil || len(changes) != 1 || changes[0].Who != "al-name" {
			t.Fatal(changes, err)
		}
		for range 100 {
			if status, body = s.get(c, "/a/a/history/"+changes[0].ID); strings.Contains(body, "Tagged 5 messages") {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		has("done", status, body, "Tagged 5 messages", "Undo")
		status, body = s.get(c, "/a/a/messages?q=from:shop.example")
		has("recent tags", status, body, `name="add" value="receipts"`, `name="add" value="a b"`, `name="remove" value="unread"`)
		status, body = s.get(c, "/a/a/preview?q=from:shop.example&now=1&add=+typed,receipts&add=receipts&add=a+b&remove=&remove=unread")
		has("picked tags", status, body, `name="add" value="typed, receipts, a b"`, `name="remove" value="unread"`)
		status, body = s.get(c, "/a/a/rules")
		has("rules", status, body, "Shop", ">5 messages</a>", "rules.batch")
		status, _ = s.post(c, "/a/a/undo", url.Values{"id": {changes[0].ID}})
		if status != 200 {
			t.Error(status)
		}

		q = url.Values{"q": {"from:bob"}, "add": {"purge"}, "now": {"1"}}
		status, body = s.get(c, "/a/a/preview?"+q.Encode())
		has("danger", status, body, "it is deleted", `name="confirmed"`)
		if status, _ = s.post(c, "/a/a/apply", hidden(body)); status != http.StatusUnprocessableEntity {
			t.Error("not confirmed, but", status)
		}
		// The same questions come again when a tag returns in another way.
		q = url.Values{"q": {"from:bob"}, "remove": {"purge"}, "now": {"1"}}
		h.Run("tag", "+purge", "from:bob")
		_, body = s.get(c, "/a/a/preview?"+q.Encode())
		s.post(c, "/a/a/apply", hidden(body))
		changes = check(a.Changes(t.Context()))
		for i := 0; changes[0].Busy(); i++ {
			if i > 500 {
				t.Fatal("the change does not end")
			}
			time.Sleep(20 * time.Millisecond)
			changes = check(a.Changes(t.Context()))
		}
		if status, _ = s.post(c, "/a/a/undo", url.Values{"id": {changes[0].ID}}); status != http.StatusUnprocessableEntity || h.Run("count", "tag:purge") != "0" {
			t.Error("undo put purge back unasked", status)
		}
		rule := mail.Rule{Name: "p", Query: mail.Query{{Text: "from:bob"}}, Tags: mail.Tags{Add: []string{"purge"}}}
		rule = check(a.SaveRule(t.Context(), "me", rule, true))
		s.post(c, "/a/a/rules/turn", url.Values{"id": {rule.ID}, "on": {"1"}})
		for _, r := range check(a.Rules(t.Context())) {
			if r.ID == rule.ID && r.On {
				t.Error("a dangerous rule was turned on unasked")
			}
		}
		if status, _ = s.get(c, "/a/a/apply"); status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
			t.Error("a GET can change tags", status)
		}
	})
}

func TestSessionsPerUser(t *testing.T) {
	s := store[int]{life: time.Hour, limit: 100}
	other := s.put("other", -1)
	var keys []string
	for i := range 500 {
		keys = append(keys, s.put("one", i))
	}
	if v, ok := s.get(other); !ok || v != -1 || len(s.m) != perOwner+1 {
		t.Error("one user fills the store")
	}
	if _, ok := s.get(keys[499]); !ok {
		t.Error("the newest session is gone")
	}
}

func TestHeadersAndCookies(t *testing.T) {
	s := newSite(t, none{t: t}, none{t: t})
	s.p.next = map[string]any{"sub": "x", "groups": []string{"a", "b"}}
	c := s.browser()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	next := s.URL + "/login?next=" + url.QueryEscape("https://evil.example/")
	cookies := 0
	for range 3 {
		r, err := c.Get(next)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		for _, k := range r.Cookies() {
			if cookies++; !k.HttpOnly || !k.Secure || k.SameSite != http.SameSiteLaxMode || k.MaxAge > 12*3600 {
				t.Errorf("%+v", k)
			}
		}
		next = r.Header.Get("Location")
	}
	if next != "/" || cookies < 2 {
		t.Error(next, cookies)
	}
	r, err := c.Get(s.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	csp := r.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, want) {
			t.Error(csp)
		}
	}
	if strings.Contains(csp, "unsafe") || r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("Strict-Transport-Security") == "" {
		t.Error(r.Header)
	}
}

func TestSessionExpires(t *testing.T) {
	s := store[User]{life: -time.Second, limit: 1}
	if _, ok := s.get(s.put("x", User{})); ok {
		t.Error("an expired session works")
	}
}

type secretive struct{ mail.Service }

func (secretive) Info(context.Context) (mail.Info, error) {
	return mail.Info{}, errors.New("hidden-one")
}
func (secretive) Senders(context.Context, mail.Query) (mail.Senders, error) {
	return mail.Senders{}, mail.Internal("hidden-two")
}

func TestLogsHoldNoSearches(t *testing.T) {
	if _, err := New(Config{PublicURL: "http://x.example", OIDC: &OIDC{}}, zerolog.Nop()); err == nil {
		t.Error("sign-in without https")
	}
	var log bytes.Buffer
	s, err := New(Config{PublicURL: "http://127.0.0.1:1", LocalToken: "hidden-token", Archives: []Archive{{Name: "m", Service: secretive{}}}}, zerolog.New(&log))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/login?token=hidden-token", nil))
	r := httptest.NewRequest("GET", "/a/m/senders?q=hidden-three", nil)
	r.AddCookie(w.Result().Cookies()[0])
	s.ServeHTTP(httptest.NewRecorder(), r)
	if text := log.String(); strings.Contains(text, "hidden") || !strings.Contains(text, "senders") {
		t.Error(text)
	}
}

func check[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestRecentTags(t *testing.T) {
	var changes []mail.Change
	for i := range 20 {
		changes = append(changes, mail.Change{Tags: mail.Tags{Add: []string{"same", strconv.Itoa(i)}}})
	}
	changes[3].Tags.Remove = []string{"inbox"}
	got := recentTags(changes)
	if want := []string{"same", "0", "1", "2", "3", "4", "5", "6"}; !slices.Equal(got.Add, want) {
		t.Error(got.Add)
	}
	if !slices.Equal(got.Remove, []string{"inbox"}) {
		t.Error(got.Remove)
	}
}

func TestSenderTerm(t *testing.T) {
	const shop = `"The Shop" <news@shop.example>`
	for _, c := range []struct {
		have mail.Term
		from string
		want string
	}{
		{mail.Term{Text: "tag:x"}, shop, `from:"news@shop.example"`},
		{mail.Term{Text: "from:shop.example"}, shop, `from:"news@shop.example"`},
		{mail.Term{Text: `from:"news@shop.example"`, Not: true}, shop, `from:"news@shop.example"`},
		{mail.Term{Text: `from:"news@shop.example"`}, shop, `from:"The Shop"`},
		{mail.Term{Text: "from:News@Shop.example"}, shop, `from:"The Shop"`}, // as typed
		{mail.Term{Text: `from:"news@shop.example"`}, "news@shop.example", `from:"news@shop.example"`},
	} {
		if got := (search{mail.Query{c.have}}).Sender(c.from); got.Text != c.want || got.Not {
			t.Errorf("%v, %s: %v, not %s", c.have, c.from, got, c.want)
		}
	}
}

func TestSeveralRules(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a := check(archive.Open(t.Context(), archive.Config{Program: program, NotmuchConfig: h.Config, StateDir: t.TempDir(), NewTag: "new",
			Danger: map[string]string{"purge": "it is deleted"}}, zerolog.Nop()))
		defer a.Close()
		s := newSite(t, a, none{t: t})
		c := s.signedIn("al", "a")
		save := func(name, tag string, q ...mail.Term) string {
			return check(a.SaveRule(t.Context(), "me", mail.Rule{Name: name, Query: q, Tags: mail.Tags{Add: []string{tag}}, On: true}, true)).ID
		}
		bob := mail.Term{Text: "from:bob"}
		one := save("one", "t1", bob, mail.Term{Text: "subject:lunch"}, mail.Term{Text: "subject:x", Not: true})
		two := save("two", "t2", bob)
		three := save("three", "purge", bob, mail.Term{Text: "subject:lunch"})
		rule := func(id string) mail.Rule {
			all := check(a.Rules(t.Context()))
			return all[slices.IndexFunc(all, func(r mail.Rule) bool { return r.ID == id })]
		}
		form := func(body string) url.Values {
			return hidden(strings.Replace(body, `method="post" action="t`, `action="apply" x="`, 1))
		}
		must := func(what string, want int) func(int, string) string {
			return func(status int, body string) string {
				t.Helper()
				if status != want {
					t.Fatalf("%s: %d, not %d\n%s", what, status, want, body)
				}
				return body
			}
		}

		body := must("rules", 200)(s.get(c, "/a/a/rules"))
		for _, x := range []string{`<a href="rules/edit?id=` + one + `">one</a>`, `name="id" value="` + two + `" form="selected"`, `aria-label="Remove not subject:x from the rule"`} {
			if !strings.Contains(body, x) {
				t.Errorf("no %s", x)
			}
		}
		if n := strings.Count(body, "Remove from the rule"); n != 5 { // not from the rule with one
			t.Error(n)
		}

		if !strings.Contains(body, "All 3 rules together match 2 messages. Tagging existing mail would change 2.") {
			t.Error("no summary", body)
		}
		if body = must("impact", 200)(s.get(c, "/a/a/rules/impact?id="+one)); body != "The selected rule matches 1 message. Tagging existing mail would change 1." {
			t.Error(body)
		}
		if body = must("impact", 200)(s.get(c, "/a/a/rules/impact?shown=1&id="+one+"&id="+two)); !strings.HasPrefix(body, "The 2 rules shown together match 2 messages.") {
			t.Error(body)
		}

		must("none", 422)(s.get(c, "/a/a/rules/tag"))
		must("none", 422)(s.post(c, "/a/a/rules/turn", nil))
		must("missing", 404)(s.post(c, "/a/a/rules/turn", url.Values{"id": {one, "x"}}))
		must("off", 200)(s.post(c, "/a/a/rules/turn", url.Values{"id": {one, three}}))
		if rule(one).On || !rule(two).On || rule(three).On {
			t.Error("not those that were selected are off")
		}
		must("unseen", 409)(s.post(c, "/a/a/rules/turn", url.Values{"id": {one, three}, "on": {"1"}, "confirmed": {"1"}}))
		body = must("on", 200)(s.post(c, "/a/a/rules/turn", url.Values{"id": {one, three}, "on": {"1"}}))
		if rule(one).On || rule(three).On || !strings.Contains(body, "it is deleted") || !strings.Contains(body, `name="confirmed"`) {
			t.Error("a dangerous rule does not need confirmation", body)
		}
		v := form(body)
		v.Set("confirmed", "1")
		must("confirmed", 200)(s.post(c, "/a/a/rules/turn", v))
		if !rule(one).On || !rule(three).On {
			t.Error("still off")
		}

		// All three match the same message.
		body = must("preview", 200)(s.get(c, "/a/a/rules/tag?id="+three+"&id="+one+"&id="+two))
		v = form(body)
		must("not confirmed", 422)(s.post(c, "/a/a/rules/tag", v))
		v.Set("confirmed", "1")
		must("tag", 200)(s.post(c, "/a/a/rules/tag", v))
		for i := 0; slices.ContainsFunc(check(a.Changes(t.Context())), mail.Change.Busy); i++ {
			if i > 500 {
				t.Fatal("the changes do not end")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if n, all := h.Run("count", "tag:t2"), h.Run("count", "tag:t1 and tag:t2 and tag:purge"); n != "2" || all != "1" {
			t.Error(n, all)
		}

		must("term", 200)(s.post(c, "/a/a/rules/term", url.Values{"id": {one}, "term": {"subject:x"}, "not": {"1"}}))
		must("again", 200)(s.post(c, "/a/a/rules/term", url.Values{"id": {one}, "term": {"subject:x"}, "not": {"1"}}))
		if q := rule(one).Query; !slices.Equal(q, mail.Query{bob, {Text: "subject:lunch"}}) || !rule(one).On {
			t.Error(q)
		}
		must("changed since", 409)(s.post(c, "/a/a/rules/tag", v))
		must("last term", 422)(s.post(c, "/a/a/rules/term", url.Values{"id": {two}, "term": {"from:bob"}}))
		body = must("dangerous term", 200)(s.post(c, "/a/a/rules/term", url.Values{"id": {three}, "term": {"subject:lunch"}}))
		if len(rule(three).Query) != 2 || !strings.Contains(body, `name="confirmed"`) {
			t.Error("a dangerous rule got wider unasked")
		}

		four := check(a.SaveRule(t.Context(), "me", mail.Rule{Name: "four", Query: mail.Query{bob}, Tags: mail.Tags{Add: []string{"t4", "purge"}, Remove: []string{"unread"}}, On: true}, true)).ID
		body = must("rules", 200)(s.get(c, "/a/a/rules"))
		for _, x := range []string{`aria-label="Remove +t4 from the rule"`, `aria-label="Remove −unread from the rule"`} {
			if !strings.Contains(body, x) {
				t.Errorf("no %s", x)
			}
		}
		must("action", 200)(s.post(c, "/a/a/rules/action", url.Values{"id": {four}, "tag": {"unread"}, "remove": {"1"}}))
		must("again", 200)(s.post(c, "/a/a/rules/action", url.Values{"id": {four}, "tag": {"unread"}, "remove": {"1"}}))
		must("add", 200)(s.post(c, "/a/a/rules/action", url.Values{"id": {four}, "tag": {"t4"}}))
		if g := rule(four).Tags; !slices.Equal(g.Add, []string{"purge"}) || len(g.Remove) != 0 || !rule(four).On {
			t.Error(g)
		}
		must("last action", 422)(s.post(c, "/a/a/rules/action", url.Values{"id": {four}, "tag": {"purge"}}))
	})
}

func TestRuleName(t *testing.T) {
	long := strings.Repeat("é", 300)
	for _, c := range []struct {
		query, typed, want string
	}{
		{`q=from:"news@shop.example"&q=subject:"your++order"&x=tag:x`, "", "from:news@shop.example, subject:your order, not tag:x"},
		{`q=subject:"a+b"+or+(subject:"c"+and+to:me+)`, "", "subject:a b or (subject:c and to:me)"},
		{`q=from:"news@shop.example"`, "+Mine+", "Mine"},
		{`q=` + long, "", long[:2*99] + "…"},
	} {
		v := check(url.ParseQuery(c.query + "&add=t&rule=1&name=" + c.typed))
		f := readForm(v)
		if f.Name != c.want || f.check() != nil {
			t.Errorf("%q, not %q (%v)", f.Name, c.want, f.check())
		}
	}
}

// people is an archive with nobody in it, which knows the last search.
type people struct {
	mail.Service
	asked *mail.Query
}

func (p people) Senders(_ context.Context, q mail.Query) (mail.Senders, error) {
	*p.asked = q
	if len(q) > 0 && q[0].Text == "bad" {
		return mail.Senders{}, mail.Invalid("bad search")
	}
	return mail.Senders{}, nil
}

func TestLastSenders(t *testing.T) {
	var asked mail.Query
	s := newSite(t, people{asked: &asked}, people{asked: &asked})
	c := s.signedIn("both", "a", "b")
	shows := func(what, page string, want mail.Query, texts ...string) {
		t.Helper()
		_, body := s.get(c, page)
		if !slices.Equal(asked, want) {
			t.Errorf("%s: asked for %v, not %v", what, asked, want)
		}
		for _, x := range texts {
			if !strings.Contains(body, x) {
				t.Errorf("%s: no %s", what, x)
			}
		}
	}
	inbox, bob := mail.Term{Text: "tag:inbox"}, mail.Term{Text: "from:bob", Not: true}
	shows("nothing yet", "/a/a/senders", nil)
	shows("search", "/a/a/senders?q=tag:inbox&x=from:bob&find=sm%26ith&by=domain&at=100", mail.Query{inbox, bob})
	shows("again", "/a/a/senders", mail.Query{inbox, bob}, `value="sm&amp;ith"`, `value="domain" selected`)
	shows("other archive", "/a/b/senders", nil)
	shows("a bad search", "/a/a/senders?q=bad", mail.Query{{Text: "bad"}})
	shows("is not kept", "/a/a/senders", mail.Query{inbox, bob})
	shows("a tag", "/a/a/senders?q=tag:x", mail.Query{{Text: "tag:x"}}, `name="find" value=""`)
	shows("replaces everything", "/a/a/senders", mail.Query{{Text: "tag:x"}}, `name="find" value=""`, `value="count" selected`)
	shows("cleared", "/a/a/senders?q=&find=&by=count", nil)
	shows("stays clear", "/a/a/senders", nil)
	shows("too long", "/a/a/senders?q="+strings.Repeat("y", 4000), mail.Query{{Text: strings.Repeat("y", 4000)}})
	shows("is not kept either", "/a/a/senders", nil)

	shows("before signing out", "/a/a/senders?q=tag:x", mail.Query{{Text: "tag:x"}})
	s.post(c, "/logout", nil)
	u := check(url.Parse(s.URL + "/a/a/senders"))
	for _, k := range c.Jar.Cookies(u) {
		if k.Name == sendersCookie {
			t.Error("the search is left after signing out")
		}
	}
}

func TestCombineRules(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		a := check(archive.Open(t.Context(), archive.Config{Program: program, NotmuchConfig: h.Config, StateDir: t.TempDir(), NewTag: "new",
			Danger: map[string]string{"purge": "it is deleted"}}, zerolog.Nop()))
		defer a.Close()
		s := newSite(t, a, none{t: t})
		c := s.signedIn("al", "a")
		save := func(name string, tags []string, on bool, texts ...string) string {
			var q mail.Query
			for _, x := range texts {
				q = append(q, mail.Term{Text: x})
			}
			return check(a.SaveRule(t.Context(), "me", mail.Rule{Name: name, Query: q, Tags: mail.Tags{Add: tags}, On: on}, true)).ID
		}
		names := func() (out []string) {
			for _, r := range check(a.Rules(t.Context())) {
				out = append(out, r.Name)
			}
			return out
		}
		get := func(want int, text string, ids ...string) string {
			t.Helper()
			status, body := s.get(c, "/a/a/rules/combine?"+url.Values{"id": ids}.Encode())
			if status != want || !strings.Contains(body, text) {
				t.Errorf("%d, no %s:\n%s", status, text, body)
			}
			return body
		}
		form := func(body string) url.Values {
			return hidden(strings.Replace(body, `action="combine"`, `action="apply"`, 1))
		}
		one := save("from:shop.example, subject:4470", []string{"x", "y"}, true, "from:shop.example", "subject:4470")
		mid := save("between", []string{"z"}, true, "from:bob")
		two := save("Orders", []string{"y", "x"}, true, `subject:"winter sale"`, "from:shop.example")
		off := save("off", []string{"x", "y"}, false, "subject:4471")
		p1, p2 := save("p1", []string{"purge"}, true, "subject:4470"), save("p2", []string{"purge"}, true, "subject:4471")

		_, page := s.get(c, "/a/a/rules")
		for _, x := range []string{"2 rules that differ in one condition", `href="rules/combine?id=` + one + `&amp;id=` + two + `"`, `href="rules/combine?id=` + p1 + `&amp;id=` + p2 + `"`,
			`<li class=" differs deletable"><code>subject:4470</code>`, "the order of their numbers"} {
			if !strings.Contains(page, x) {
				t.Errorf("no %s in\n%s", x, page)
			}
		}
		if at := regexp.MustCompile(`<li id="rule-([^"]+)"`).FindAllStringSubmatch(page, -1); len(at) != 6 || at[0][1] != one || at[1][1] != two || at[2][1] != mid {
			t.Error("not in groups", at)
		}

		get(422, "2 to 30", one)
		get(422, "same tags", one, mid)
		get(422, "some are off", one, off)
		body := get(200, `subject:4470 or subject:&#34;winter sale&#34;`, two, one)
		if !strings.Contains(body, "same 2 messages") || !strings.Contains(body, `value="Orders"`) {
			t.Error(body)
		}
		v := form(body)
		if status, body := s.post(c, "/a/a/rules/combine", v); status != 200 {
			t.Fatal(status, body)
		}
		rules := check(a.Rules(t.Context()))
		if got := names(); !slices.Equal(got, []string{"Orders", "between", "off", "p1", "p2"}) || rules[0].ID != one || !rules[0].On || rules[0].Matches != 2 ||
			!slices.Equal(rules[0].Query, mail.Query{{Text: "from:shop.example"}, {Text: `subject:4470 or subject:"winter sale"`}}) {
			t.Error(got, rules[0])
		}
		if status, _ := s.post(c, "/a/a/rules/combine", v); status != 404 {
			t.Error("combined twice", status)
		}
		v = form(get(200, "it is deleted", p1, p2))
		if status, _ := s.post(c, "/a/a/rules/combine", v); status != 422 || len(names()) != 5 {
			t.Error("a dangerous rule was not confirmed", status, names())
		}
		v.Set("confirmed", "1")
		v.Set("name", "Mine")
		if status, _ := s.post(c, "/a/a/rules/combine", v); status != 200 || !slices.Equal(names(), []string{"Orders", "between", "off", "Mine"}) {
			t.Error(status, names())
		}
	})
}

func TestDuplicateRules(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h, state := testmail.New(t, program).Shop(), t.TempDir()
		// As an older version left them.
		old := `[{"id":"1","name":"one","query":[{"text":"from:bob"},{"text":"-tag:x"}],"tags":{"add":["x"]},"on":true},
			{"id":"2","name":"two","query":[{"text":"tag:x","not":true},{"text":"from:bob"}],"tags":{"add":["x"]},"on":true},
			{"id":"3","name":"three","query":[{"text":"from:bob"},{"text":"subject:lunch"}],"tags":{"add":["z"]},"on":false},
			{"id":"4","name":"four","query":[{"text":"from:bob"}],"tags":{"add":["z"]},"on":true}]`
		if err := os.WriteFile(filepath.Join(state, "rules.json"), []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		a := check(archive.Open(t.Context(), archive.Config{Program: program, NotmuchConfig: h.Config, StateDir: state, NewTag: "new"}, zerolog.Nop()))
		defer a.Close()
		s := newSite(t, a, none{t: t})
		c := s.signedIn("al", "a")
		has := func(what string, want int, texts ...string) func(int, string) {
			return func(status int, body string) {
				t.Helper()
				if status != want {
					t.Errorf("%s: %d, not %d\n%s", what, status, want, body)
				}
				for _, x := range texts {
					if !strings.Contains(body, x) {
						t.Errorf("%s: no %s in\n%s", what, x, body)
					}
				}
			}
		}
		if q := check(a.Rules(t.Context()))[0].Query; !slices.Equal(q, mail.Query{{Text: "from:bob"}, {Text: "tag:x", Not: true}}) {
			t.Error(q)
		}
		has("edit an old rule", 200, `name="x" value="tag:x"`)(s.get(c, "/a/a/rules/edit?id=1"))
		has("grouped", 200, "2 rules that do the same")(s.get(c, "/a/a/rules"))

		same := "The rule “three” does the same already. It is off"
		has("new, in another order", 409, same)(s.get(c, "/a/a/preview?rule=1&q=subject:lunch&q=from:bob&add=z"))
		form := url.Values{"rule": {"1"}, "q": {"subject:lunch", "from:bob"}, "add": {"z"}, "name": {"new"}}
		has("the same", 409, same)(s.post(c, "/a/a/apply", form))
		has("other tags", 200)(s.get(c, "/a/a/preview?rule=1&q=subject:lunch&q=from:bob&add=z2"))
		has("only tag mail", 200)(s.get(c, "/a/a/preview?now=1&q=subject:lunch&q=from:bob&add=z"))
		has("an edit", 409, same)(s.get(c, "/a/a/preview?rule=1&rid=4&name=four&q=subject:lunch&q=from:bob&add=z"))
		has("no change", 200)(s.get(c, "/a/a/preview?rule=1&rid=1&name=other&q=from:bob&x=tag:x&add=x"))
		has("less", 409, "“four”")(s.post(c, "/a/a/rules/term", url.Values{"id": {"3"}, "term": {"subject:lunch"}}))
		more := check(a.SaveRule(t.Context(), "me", mail.Rule{Name: "more", Query: mail.Query{{Text: "from:bob"}}, Tags: mail.Tags{Add: []string{"z"}, Remove: []string{"q"}}, On: true}, true)).ID
		has("fewer tags", 409, "“four”")(s.post(c, "/a/a/rules/action", url.Values{"id": {more}, "tag": {"q"}, "remove": {"1"}}))
		if err := a.DeleteRule(t.Context(), more); err != nil {
			t.Fatal(err)
		}
		form.Set("add", "z3")
		has("saved", 200)(s.post(c, "/a/a/apply", form))
		has("sent twice", 200)(s.post(c, "/a/a/apply", form))
		if n := len(check(a.Rules(t.Context()))); n != 5 {
			t.Errorf("%d rules, not 5", n)
		}

		_, body := s.get(c, "/a/a/rules/combine?id=1&id=2")
		has("combined", 200)(s.post(c, "/a/a/rules/combine", hidden(strings.Replace(body, `action="combine"`, `action="apply"`, 1))))
		rules := check(a.Rules(t.Context()))
		if len(rules) != 4 || rules[0].Name != "one" || len(rules[0].Query) != 2 {
			t.Error(rules)
		}
	})
}
