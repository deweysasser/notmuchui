package web

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// OIDC signs users in at an identity provider, with the authorization code
// flow and PKCE.
type OIDC struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	GroupsClaim  string
	Scopes       []string
	Client       *http.Client // nil: a plain one

	mu       sync.Mutex
	provider *oidc.Provider
}

// login is a sign-in that is under way. The browser keeps it, sealed, so that
// nobody can fill the server with sign-ins that are never finished.
type login struct {
	State, Nonce, Verifier, Next string
	End                          time.Time
}

const loginLife = 10 * time.Minute

func newSeal() (cipher.AEAD, error) {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Site) sealLogin(l login) (string, error) {
	plain, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	// The nonce is nil because NewGCMWithRandomNonce makes a random one for each seal.
	return base64.RawURLEncoding.EncodeToString(s.seal.Seal(nil, nil, plain, nil)), nil // #nosec G407 -- the AEAD adds a random nonce
}

func (s *Site) openLogin(cookie string) (login, bool) {
	var l login
	sealed, err := base64.RawURLEncoding.DecodeString(cookie)
	if err != nil {
		return l, false
	}
	plain, err := s.seal.Open(nil, nil, sealed, nil)
	if err != nil || json.Unmarshal(plain, &l) != nil {
		return l, false
	}
	return l, time.Now().Before(l.End)
}

func (o *OIDC) context(ctx context.Context) context.Context {
	c := o.Client
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	return oidc.ClientContext(ctx, c)
}

// connect asks for the provider's settings until it has them, so that this can
// start before the provider does.
func (o *OIDC) connect() (*oidc.Provider, *oauth2.Config, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.provider == nil {
		// Not the request's context: the provider keeps it for its keys.
		p, err := oidc.NewProvider(o.context(context.Background()), o.Issuer)
		if err != nil {
			return nil, nil, err
		}
		o.provider = p
	}
	return o.provider, &oauth2.Config{ClientID: o.ClientID, ClientSecret: o.ClientSecret, Endpoint: o.provider.Endpoint(),
		RedirectURL: o.RedirectURL, Scopes: append([]string{oidc.ScopeOpenID}, o.Scopes...)}, nil
}

// finish exchanges the code for a verified user.
func (o *OIDC) finish(ctx context.Context, l login, code string) (User, error) {
	var u User
	p, cfg, err := o.connect()
	if err != nil {
		return u, err
	}
	ctx = o.context(ctx)
	token, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(l.Verifier))
	if err != nil {
		return u, errors.New("the code was not accepted")
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return u, errors.New("no ID token")
	}
	id, err := p.Verifier(&oidc.Config{ClientID: o.ClientID}).Verify(ctx, raw)
	if err != nil {
		return u, errors.New("the ID token is not valid")
	}
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(l.Nonce)) != 1 {
		return u, errors.New("the nonce is wrong")
	}
	claims := map[string]any{}
	if err := id.Claims(&claims); err != nil {
		return u, errors.New("the claims cannot be read")
	}
	if _, ok := claims[o.GroupsClaim]; !ok && p.UserInfoEndpoint() != "" {
		info, err := p.UserInfo(ctx, cfg.TokenSource(ctx, token))
		if err != nil || info.Subject != id.Subject {
			return u, errors.New("the user's details cannot be read")
		}
		more := map[string]any{}
		if info.Claims(&more) == nil {
			claims[o.GroupsClaim] = more[o.GroupsClaim]
		}
	}
	u.Subject, u.Name = id.Subject, id.Subject
	for _, k := range []string{"preferred_username", "email", "name"} {
		if n, ok := claims[k].(string); ok && n != "" {
			u.Name = n
			break
		}
	}
	if groups, ok := claims[o.GroupsClaim].([]any); ok {
		for _, g := range groups {
			u.Groups = append(u.Groups, fmt.Sprint(g))
		}
	}
	return u, nil
}

func (s *Site) startOIDC(w http.ResponseWriter, r *http.Request, next string) {
	_, cfg, err := s.cfg.OIDC.connect()
	if err != nil {
		s.log.Error().Err(err).Msg("cannot reach the identity provider")
		s.fail(w, r, http.StatusServiceUnavailable, "The sign-in service cannot be reached. Try again shortly.")
		return
	}
	l := login{State: rand.Text(), Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier(), Next: next, End: time.Now().Add(loginLife)}
	sealed, err := s.sealLogin(l)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Something went wrong here.")
		return
	}
	s.setCookie(w, loginCookie, sealed, loginLife)
	http.Redirect(w, r, cfg.AuthCodeURL(l.State, oidc.Nonce(l.Nonce), oauth2.S256ChallengeOption(l.Verifier)), http.StatusSeeOther)
}

func (s *Site) callback(w http.ResponseWriter, r *http.Request) {
	if s.cfg.OIDC == nil {
		s.fail(w, r, http.StatusNotFound, "There is no such page.")
		return
	}
	l, ok := s.openLogin(s.cookie(r, loginCookie))
	s.setCookie(w, loginCookie, "", 0)
	q := r.URL.Query()
	if !ok || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(l.State)) != 1 {
		s.fail(w, r, http.StatusBadRequest, "That sign-in has expired. Go to the start page to try again.")
		return
	}
	if q.Get("error") != "" {
		s.fail(w, r, http.StatusForbidden, "The sign-in was refused or cancelled.")
		return
	}
	u, err := s.cfg.OIDC.finish(r.Context(), l, q.Get("code"))
	if err != nil {
		s.log.Warn().Str("reason", err.Error()).Msg("sign-in failed")
		s.fail(w, r, http.StatusForbidden, "The sign-in failed. Go to the start page to try again.")
		return
	}
	s.log.Info().Str("user", u.Name).Msg("signed in")
	s.signIn(w, r, u, l.Next)
}
