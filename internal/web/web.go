// Package web is the site: login, sessions and pages. It reaches mail only
// through mail.Service.
package web

import (
	"bytes"
	"cmp"
	"crypto/cipher"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/internal/rpc"
	"github.com/deweysasser/notmuchui/stats"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

// Archive is one archive and who may use it.
type Archive struct {
	Name     string
	Title    string
	Service  mail.Service
	Groups   []string
	Subjects []string
}

func (a Archive) allows(u User) bool {
	return u.Local || slices.Contains(a.Subjects, u.Subject) ||
		slices.ContainsFunc(a.Groups, func(g string) bool { return slices.Contains(u.Groups, g) })
}

// Config sets up a Site. Exactly one of OIDC and LocalToken is used.
type Config struct {
	PublicURL  string
	Archives   []Archive
	OIDC       *OIDC
	LocalToken string
}

// Site is the web server's handler.
type Site struct {
	cfg      Config
	log      zerolog.Logger
	secure   bool
	sessions store[User]
	seal     cipher.AEAD // of sign-ins under way
	// cookiePath is narrow in local mode: cookies ignore ports, so with "/"
	// every other server on this machine would be sent the session.
	cookiePath string
	pages      map[string]*template.Template
	handler    http.Handler
}

func New(cfg Config, log zerolog.Logger) (*Site, error) {
	if (cfg.OIDC == nil) == (cfg.LocalToken == "") {
		return nil, errors.New("set up either OIDC or a local token")
	}
	public, err := url.Parse(cfg.PublicURL)
	if err != nil || public.Host == "" || strings.Trim(public.Path, "/") != "" {
		return nil, errors.New("the public URL must be like https://mail.example.org, without a path")
	}
	s := &Site{cfg: cfg, log: log, secure: public.Scheme == "https",
		sessions:   store[User]{life: 12 * time.Hour, limit: 10000},
		cookiePath: "/"}
	if s.seal, err = newSeal(); err != nil {
		return nil, err
	}
	if cfg.LocalToken != "" {
		if len(cfg.Archives) != 1 {
			return nil, errors.New("a local site has one archive")
		}
		s.cookiePath = "/a/" + url.PathEscape(cfg.Archives[0].Name) + "/"
	}
	if cfg.OIDC != nil && !s.secure {
		return nil, errors.New("the public URL must use https")
	}
	if err := s.parse(); err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return nil, err
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /login", s.login)
	mux.HandleFunc("GET /oidc/callback", s.callback)
	mux.HandleFunc("GET /signed-out", s.signedOut)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /{$}", s.home)
	for pattern, h := range map[string]page{
		"GET /a/{archive}/{$}": (*request).start,
		// Here too, as the cookie of a local session is only sent below /a/.
		"POST /a/{archive}/logout":        func(r *request) error { s.logout(r.w, r.Request); return nil },
		"GET /a/{archive}/senders":        (*request).senders,
		"GET /a/{archive}/messages":       (*request).messages,
		"GET /a/{archive}/message":        (*request).message,
		"GET /a/{archive}/preview":        (*request).preview,
		"POST /a/{archive}/apply":         (*request).apply,
		"GET /a/{archive}/history":        (*request).history,
		"GET /a/{archive}/history/{id}":   (*request).change,
		"POST /a/{archive}/undo":          (*request).undo,
		"GET /a/{archive}/rules":          (*request).rules,
		"GET /a/{archive}/rules/edit":     (*request).editRule,
		"POST /a/{archive}/rules/turn":    (*request).turnRules,
		"GET /a/{archive}/rules/impact":   (*request).impact,
		"GET /a/{archive}/rules/tag":      (*request).previewRules,
		"POST /a/{archive}/rules/tag":     (*request).applyRules,
		"GET /a/{archive}/rules/combine":  (*request).previewCombined,
		"POST /a/{archive}/rules/combine": (*request).combineRules,
		"POST /a/{archive}/rules/term":    (*request).dropTerm,
		"POST /a/{archive}/rules/action":  (*request).dropAction,
		"POST /a/{archive}/rules/move":    (*request).moveRule,
		"POST /a/{archive}/rules/drop":    (*request).dropRule,
	} {
		mux.HandleFunc(pattern, s.inArchive(h))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, http.StatusNotFound, "There is no such page.")
	})

	guard := http.NewCrossOriginProtection()
	if err := guard.AddTrustedOrigin(public.Scheme + "://" + public.Host); err != nil {
		return nil, err
	}
	s.handler = s.outer(guard.Handler(mux))
	return s, nil
}

func (s *Site) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// outer sets headers, and logs the kind of page but never its address, which
// holds the search.
func (s *Site) outer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		if s.secure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		rec := &recorder{ResponseWriter: w}
		defer func() {
			route := cmp.Or(r.Pattern, "none") // the pattern, as the address holds the search
			if p := recover(); p != nil {
				stats.Count("http.panics", 1, stats.T("route", route))
				s.log.Error().Str("route", r.Pattern).Bytes("stack", debug.Stack()).Msg("panic")
				if rec.status == 0 {
					s.fail(rec, r, http.StatusInternalServerError, "Something went wrong here.")
				}
			}
			status := cmp.Or(rec.status, http.StatusOK) // what net/http sends when nothing was written
			stats.Count("http.requests", 1, stats.T("route", route), stats.T("status", strconv.Itoa(status)))
			stats.Since("http.duration", start, stats.T("route", route))
			if r.Pattern != "GET /healthz" {
				s.log.Info().Str("route", r.Pattern).Int("status", status).Dur("took", time.Since(start)).Send()
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// request is a request by a user for a page of an archive they may use.
type request struct {
	*http.Request
	w       http.ResponseWriter
	site    *Site
	user    User
	archive Archive
	mail    mail.Service
}

type page func(*request) error

// inArchive lets only those through who may use the archive in the path.
func (s *Site) inArchive(p page) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := s.user(r)
		if !ok {
			s.askLogin(w, r)
			return
		}
		i := slices.IndexFunc(s.cfg.Archives, func(a Archive) bool { return a.Name == r.PathValue("archive") && a.allows(u) })
		if i < 0 { // the same whether it exists or not
			s.fail(w, r, http.StatusNotFound, "There is no such archive, or you may not use it.")
			return
		}
		a := s.cfg.Archives[i]
		err := p(&request{Request: r, w: w, site: s, user: u, archive: a, mail: a.Service})
		if err != nil && r.Context().Err() == nil {
			e := mail.AsError(err)
			if e.Kind == mail.KindInternal {
				s.log.Error().Str("archive", a.Name).Str("route", r.Pattern).Msg("the archive's helper failed")
			}
			s.fail(w, r, rpc.Status(e.Kind), e.Text)
		}
	}
}

// archives are those the user may use. A session is only for users with one.
func (s *Site) archives(u User) []Archive {
	var mine []Archive
	for _, a := range s.cfg.Archives {
		if a.allows(u) {
			mine = append(mine, a)
		}
	}
	return mine
}

// home goes to the user's archive, or lets them choose.
func (s *Site) home(w http.ResponseWriter, r *http.Request) {
	u, ok := s.user(r)
	if !ok {
		s.askLogin(w, r)
		return
	}
	mine := s.archives(u)
	switch len(mine) {
	case 1:
		http.Redirect(w, r, "/a/"+url.PathEscape(mine[0].Name)+"/", http.StatusSeeOther)
	default:
		s.render(w, http.StatusOK, "home", view{Title: "Archives", User: u.Name, Data: mine})
	}
}

func (s *Site) fail(w http.ResponseWriter, r *http.Request, status int, text string) {
	u, _ := s.user(r)
	s.render(w, status, "error", view{Title: http.StatusText(status), User: u.Name, Data: text})
}

// view is what every template gets.
type view struct {
	Title   string
	User    string
	Archive *Archive
	Here    string // the current page's name, for the menu
	Error   string
	Data    any
}

func (s *Site) render(w http.ResponseWriter, status int, name string, v view) {
	var b bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&b, "layout", v); err != nil {
		s.log.Error().Err(err).Str("page", name).Msg("template")
		http.Error(w, "Something went wrong here.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = b.WriteTo(w)
}

func (s *Site) parse() error {
	files, err := fs.Glob(templateFiles, "templates/*.html")
	if err != nil {
		return err
	}
	s.pages = map[string]*template.Template{}
	for _, f := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(f, "templates/"), ".html")
		if name == "layout" {
			continue
		}
		t, err := template.New(name).Funcs(functions).ParseFS(templateFiles, "templates/layout.html", f)
		if err != nil {
			return err
		}
		s.pages[name] = t
	}
	return nil
}
