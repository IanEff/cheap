// Package login logs Recursers in through batchmate.id, the OIDC gateway in
// front of recurse.com, and keeps their sessions in memory. A session holds
// the id token batchmate.id issued to cHeap for that person, which is what
// cHeap shows the API server on their behalf. The browser holds only the
// session's random id. A restart logs everyone out.
package login

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	sessionCookie = "cheap_session"
	loginCookie   = "cheap_login"
	sessionTTL    = 8 * time.Hour
	loginTTL      = 10 * time.Minute
	// rcIssuer is the identity provider batchmate.id names in idp_issuer for
	// a recurse.com login. Anything else isn't a Recurser.
	rcIssuer = "https://www.recurse.com"
)

// User is a Recurser, known by their RC id.
type User struct {
	RCID string
	Name string
}

// Username is the Kubernetes username Heap's API server gives u: what
// `kubectl auth whoami` prints, and what heap-k8s's owners lists name.
func (u User) Username() string { return "rc:" + u.RCID }

// Session is one login. Its tokens are the ones batchmate.id issued to cHeap
// for this person; cHeap shows the id token to the API server on every call,
// as kubectl does, and refreshes it before it expires. None of it leaves the
// server: the browser holds only the session's random id.
type Session struct {
	user    User
	expires time.Time

	mu      sync.Mutex // guards the token fields
	idToken string
	idExp   time.Time
	refresh string
}

// pendingLogin is what a login needs to remember between /login and
// /callback. It lives on the server, keyed by the state in a short cookie.
type pendingLogin struct {
	verifier string
	nonce    string
	expires  time.Time
}

// Config is what a [Login] needs: batchmate.id's issuer, cHeap's client, and
// URL, where browsers reach cHeap. The redirect is URL plus /callback.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	URL          *url.URL
}

// Login does the batchmate.id login and keeps the sessions.
type Login struct {
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	secure   bool

	mu       sync.Mutex
	sessions map[string]*Session
	logins   map[string]pendingLogin
}

// New finds batchmate.id's endpoints and keys by OIDC discovery.
func New(ctx context.Context, cfg Config) (*Login, error) {
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery at %s: %w", cfg.Issuer, err)
	}
	return &Login{
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  cfg.URL.JoinPath("callback").String(),
			// profile carries idp_issuer and idp_subject, the RC id.
			Scopes: []string{oidc.ScopeOpenID, "profile"},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		secure:   cfg.URL.Scheme == "https",
		sessions: map[string]*Session{},
		logins:   map[string]pendingLogin{},
	}, nil
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand doesn't fail on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (l *Login) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	// Secure follows CHEAP_URL: on Heap it is https, and a local run is plain
	// http, where a Secure cookie would never come back.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // see above
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(ttl.Seconds()),
		HttpOnly: true,
		Secure:   l.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// Start sends the browser to batchmate.id. batchmate.id refuses any
// authorize request without PKCE, so every login carries an S256 challenge.
func (l *Login) Start(w http.ResponseWriter, r *http.Request) {
	state, p := randomToken(), pendingLogin{
		verifier: oauth2.GenerateVerifier(),
		nonce:    randomToken(),
		expires:  time.Now().Add(loginTTL),
	}
	l.mu.Lock()
	l.logins[state] = p
	l.mu.Unlock()
	l.setCookie(w, loginCookie, state, loginTTL)
	http.Redirect(w, r, l.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(p.verifier), oidc.Nonce(p.nonce)), http.StatusFound)
}

// Callback finishes the login: the state must match this browser's cookie,
// the id token must verify and carry the nonce, and the login must come from
// recurse.com.
func (l *Login) Callback(w http.ResponseWriter, r *http.Request) {
	s, err := l.finishLogin(r)
	if err != nil {
		slog.Warn("login failed", "err", err)
		http.Error(w, "Login failed: "+err.Error(), http.StatusUnauthorized)
		return
	}
	u := s.user
	id := randomToken()
	l.mu.Lock()
	l.sessions[id] = s
	l.mu.Unlock()
	l.setCookie(w, loginCookie, "", -time.Second)
	l.setCookie(w, sessionCookie, id, sessionTTL)
	slog.Info("login", "user", u.Username(), "name", u.Name, "refreshable", s.refresh != "", "id_token_expires", s.idExp.Format(time.RFC3339))
	http.Redirect(w, r, "/", http.StatusFound)
}

func (l *Login) finishLogin(r *http.Request) (*Session, error) {
	c, err := r.Cookie(loginCookie)
	if err != nil || c.Value == "" || c.Value != r.URL.Query().Get("state") {
		return nil, errors.New("state doesn't match this browser's login; start again")
	}
	l.mu.Lock()
	p, ok := l.logins[c.Value]
	delete(l.logins, c.Value)
	l.mu.Unlock()
	if !ok || time.Now().After(p.expires) {
		return nil, errors.New("login expired; start again")
	}
	if e := r.URL.Query().Get("error"); e != "" {
		return nil, fmt.Errorf("batchmate.id said %s: %s", e, r.URL.Query().Get("error_description"))
	}
	tok, err := l.oauth.Exchange(r.Context(), r.URL.Query().Get("code"), oauth2.VerifierOption(p.verifier))
	if err != nil {
		return nil, fmt.Errorf("token exchange: %w", err)
	}
	raw, idt, u, err := l.verifyIDToken(r.Context(), tok)
	if err != nil {
		return nil, err
	}
	if idt.Nonce != p.nonce {
		return nil, errors.New("id token nonce doesn't match")
	}
	return &Session{
		user:    u,
		expires: time.Now().Add(sessionTTL),
		idToken: raw,
		idExp:   idt.Expiry,
		refresh: tok.RefreshToken,
	}, nil
}

// verifyIDToken checks the id token in a token response and reads who it's
// for. Only recurse.com logins with a numeric RC id get through.
func (l *Login) verifyIDToken(ctx context.Context, tok *oauth2.Token) (string, *oidc.IDToken, User, error) {
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		return "", nil, User{}, errors.New("no id_token in the token response")
	}
	idt, err := l.verifier.Verify(ctx, raw)
	if err != nil {
		return "", nil, User{}, fmt.Errorf("id token: %w", err)
	}
	var claims struct {
		Name       string `json:"name"`
		IDPIssuer  string `json:"idp_issuer"`
		IDPSubject string `json:"idp_subject"`
	}
	if err := idt.Claims(&claims); err != nil {
		return "", nil, User{}, fmt.Errorf("id token claims: %w", err)
	}
	if claims.IDPIssuer != rcIssuer || claims.IDPSubject == "" {
		return "", nil, User{}, fmt.Errorf("not a recurse.com login (idp_issuer %q)", claims.IDPIssuer)
	}
	for _, r := range claims.IDPSubject {
		if r < '0' || r > '9' {
			return "", nil, User{}, fmt.Errorf("RC id %q isn't a number", claims.IDPSubject)
		}
	}
	return raw, idt, User{RCID: claims.IDPSubject, Name: claims.Name}, nil
}

// ErrNotLoggedIn means this browser has no session.
var ErrNotLoggedIn = errors.New("not logged in")

// ErrLoginAgain means the session's token has run out and can't be
// refreshed; the person has to log in again.
var ErrLoginAgain = errors.New("your login has expired; log in again")

// Who is the person logged in on this browser, and an id token of theirs
// that's good for at least two more minutes. It returns [ErrNotLoggedIn] when
// there's no session, and [ErrLoginAgain] when its token has run out and
// can't be refreshed.
func (l *Login) Who(r *http.Request) (User, string, error) {
	s := l.current(r)
	if s == nil {
		return User{}, "", ErrNotLoggedIn
	}
	tok, err := l.token(r.Context(), s)
	return s.user, tok, err
}

// token returns an id token for s that's good for at least two more minutes,
// refreshing it if need be.
func (l *Login) token(ctx context.Context, s *Session) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Until(s.idExp) > 2*time.Minute {
		return s.idToken, nil
	}
	if s.refresh == "" {
		return "", ErrLoginAgain
	}
	tok, err := l.oauth.TokenSource(ctx, &oauth2.Token{RefreshToken: s.refresh}).Token()
	if err != nil {
		slog.Warn("refresh failed", "user", s.user.Username(), "err", err)
		return "", ErrLoginAgain
	}
	raw, idt, u, err := l.verifyIDToken(ctx, tok)
	if err != nil || u.RCID != s.user.RCID {
		slog.Warn("refresh gave no usable id token", "user", s.user.Username(), "err", err)
		return "", ErrLoginAgain
	}
	s.idToken, s.idExp = raw, idt.Expiry
	if tok.RefreshToken != "" {
		s.refresh = tok.RefreshToken
	}
	slog.Info("refreshed", "user", s.user.Username(), "id_token_expires", s.idExp.Format(time.RFC3339))
	return s.idToken, nil
}

// current returns the live session for this browser, or nil.
func (l *Login) current(r *http.Request) *Session {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	s, ok := l.sessions[c.Value]
	if !ok || now.After(s.expires) {
		delete(l.sessions, c.Value)
		s = nil
	}
	// Drop other expired sessions and abandoned logins while the lock is held.
	for id, o := range l.sessions {
		if now.After(o.expires) {
			delete(l.sessions, id)
		}
	}
	for st, p := range l.logins {
		if now.After(p.expires) {
			delete(l.logins, st)
		}
	}
	return s
}

// Logout ends this browser's session.
func (l *Login) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		l.mu.Lock()
		delete(l.sessions, c.Value)
		l.mu.Unlock()
	}
	l.setCookie(w, sessionCookie, "", -time.Second)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
