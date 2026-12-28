package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// User is someone who has signed in.
type User struct {
	Subject string
	Name    string
	Groups  []string
	// Local is the only user of `notmuchui local`, who may use everything.
	Local bool
}

// store keeps values under random keys for a while. It lives in memory, so a
// restart signs everyone out.
type store[T any] struct {
	life  time.Duration
	limit int
	mu    sync.Mutex
	m     map[[32]byte]entry[T]
}

const perOwner = 20

type entry[T any] struct {
	value T
	owner string
	end   time.Time
}

// put returns the key. An owner has a limited number of values, of which the
// oldest is dropped, so that nobody can fill the store alone. When the store is
// full it gives "".
func (s *store[T]) put(owner string, v T) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if len(s.m) >= s.limit {
		for k, e := range s.m {
			if now.After(e.end) {
				delete(s.m, k)
			}
		}
		if len(s.m) >= s.limit {
			return ""
		}
	}
	var oldest [32]byte
	n := 0
	for k, e := range s.m {
		if e.owner == owner {
			if n == 0 || e.end.Before(s.m[oldest].end) {
				oldest = k
			}
			n++
		}
	}
	if n >= perOwner {
		delete(s.m, oldest)
	}
	if s.m == nil {
		s.m = map[[32]byte]entry[T]{}
	}
	key := rand.Text() + rand.Text()
	s.m[sha256.Sum256([]byte(key))] = entry[T]{v, owner, now.Add(s.life)}
	return key
}

func (s *store[T]) get(key string) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[sha256.Sum256([]byte(key))]
	if !ok || time.Now().After(e.end) {
		var none T
		return none, false
	}
	return e.value, true
}

func (s *store[T]) drop(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, sha256.Sum256([]byte(key)))
}

// cookie names have the __Host- prefix where browsers allow it, which keeps
// other sites on the same domain from setting them.
func (s *Site) cookieName(name string) string {
	if s.secure {
		return "__Host-" + name
	}
	return name
}

func (s *Site) setCookie(w http.ResponseWriter, name, value string, life time.Duration) {
	age := int(life.Seconds())
	if value == "" {
		age = -1
	}
	// Secure is off only when the site is served over plain HTTP, on localhost.
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(name), Value: value, Path: s.cookiePath, MaxAge: age, // #nosec G124 -- Secure follows the scheme
		Secure: s.secure, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (s *Site) cookie(r *http.Request, name string) string {
	c, err := r.Cookie(s.cookieName(name))
	if err != nil {
		return ""
	}
	return c.Value
}

const sessionCookie, loginCookie, sendersCookie = "notmuchui", "notmuchui-login", "notmuchui-senders"

// setSenders keeps the last search for senders in an archive until the browser
// is closed. A search can be private, so it is only sent to that page. Its path
// rules out the __Host- prefix.
func (s *Site) setSenders(w http.ResponseWriter, a Archive, search string) {
	age := 0
	if search == "" || len(search) > 3500 { // browsers refuse more than 4096 bytes in all
		search, age = "", -1
	}
	http.SetCookie(w, &http.Cookie{Name: sendersCookie, Value: search, Path: "/a/" + url.PathEscape(a.Name) + "/senders", MaxAge: age, // #nosec G124 -- Secure follows the scheme
		Secure: s.secure, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (r *request) keepSenders(search string) { r.site.setSenders(r.w, r.archive, search) }

// lastSenders returns that search, or "". It takes only what the page knows.
func (r *request) lastSenders() string {
	c, err := r.Cookie(sendersCookie)
	if err != nil {
		return ""
	}
	in, err := url.ParseQuery(c.Value)
	if err != nil {
		return ""
	}
	out := readSearch(in).values()
	for _, k := range []string{"find", "by"} {
		if v := in.Get(k); v != "" {
			out.Set(k, v)
		}
	}
	return out.Encode()
}

func (s *Site) user(r *http.Request) (User, bool) { return s.sessions.get(s.cookie(r, sessionCookie)) }

func (s *Site) signIn(w http.ResponseWriter, r *http.Request, u User, next string) {
	if len(s.archives(u)) == 0 {
		s.render(w, http.StatusForbidden, "error", view{Title: "No archive", Data: "You are signed in as " + u.Name + ", but no archive is set up for you."})
		return
	}
	s.sessions.drop(s.cookie(r, sessionCookie))
	key := s.sessions.put(u.Subject, u)
	if key == "" {
		s.fail(w, r, http.StatusServiceUnavailable, "Too many people are signed in.")
		return
	}
	s.setCookie(w, sessionCookie, key, s.sessions.life)
	http.Redirect(w, r, safeNext(next), http.StatusSeeOther)
}

func (s *Site) logout(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.user(r); ok {
		for _, a := range s.archives(u) {
			s.setSenders(w, a, "")
		}
	}
	s.sessions.drop(s.cookie(r, sessionCookie))
	s.setCookie(w, sessionCookie, "", 0)
	http.Redirect(w, r, "/signed-out", http.StatusSeeOther)
}

func (s *Site) signedOut(w http.ResponseWriter, _ *http.Request) {
	s.render(w, http.StatusOK, "signedout", view{Title: "Signed out"})
}

// askLogin sends the browser to sign in, and back to the page if it was one.
func (s *Site) askLogin(w http.ResponseWriter, r *http.Request) {
	next := "/"
	if r.Method == http.MethodGet {
		next = r.URL.RequestURI()
	}
	http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusSeeOther)
}

// safeNext allows only paths on this site.
func safeNext(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.ContainsAny(next, "\\\r\n\t") || len(next) > 2000 {
		return "/"
	}
	return next
}

// login starts signing in.
func (s *Site) login(w http.ResponseWriter, r *http.Request) {
	if s.cfg.LocalToken == "" {
		s.startOIDC(w, r, safeNext(r.URL.Query().Get("next")))
		return
	}
	token := r.URL.Query().Get("token")
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.LocalToken)) != 1 {
		s.fail(w, r, http.StatusForbidden, "Open the address that notmuchui printed when it started.")
		return
	}
	s.signIn(w, r, User{Local: true}, s.cookiePath)
}
