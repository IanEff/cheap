package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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

// user is who a session belongs to. RCID is the Recurser's RC id, which
// Heap's API server turns into the username rc:<RCID>.
type user struct {
	RCID string
	Name string
}

// Username is the Kubernetes username Heap gives this user.
func (u user) Username() string { return "rc:" + u.RCID }

// Sandbox is the name of this user's HeapSandbox and namespace.
func (u user) Sandbox() string { return "u-" + u.RCID }

// session is one login. Its tokens are the ones batchmate.id issued to cHeap
// for this person; cHeap shows the id token to the API server on every call,
// as kubectl does, and refreshes it before it expires. None of it leaves the
// server: the browser holds only the session's random id.
type session struct {
	user    user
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

// auth does the batchmate.id login and keeps sessions in memory. A restart
// logs everyone out.
type auth struct {
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	secure   bool

	mu       sync.Mutex
	sessions map[string]*session
	logins   map[string]pendingLogin
}

func newAuth(ctx context.Context, cfg config) (*auth, error) {
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery at %s: %w", cfg.Issuer, err)
	}
	return &auth{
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
		sessions: map[string]*session{},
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

func (a *auth) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(ttl.Seconds()),
		HttpOnly: true,
		Secure:   a.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// login sends the browser to batchmate.id. batchmate.id refuses any
// authorize request without PKCE, so every login carries an S256 challenge.
func (a *auth) login(w http.ResponseWriter, r *http.Request) {
	state, p := randomToken(), pendingLogin{
		verifier: oauth2.GenerateVerifier(),
		nonce:    randomToken(),
		expires:  time.Now().Add(loginTTL),
	}
	a.mu.Lock()
	a.logins[state] = p
	a.mu.Unlock()
	a.setCookie(w, loginCookie, state, loginTTL)
	http.Redirect(w, r, a.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(p.verifier), oidc.Nonce(p.nonce)), http.StatusFound)
}

// callback finishes the login: the state must match this browser's cookie,
// the id token must verify and carry the nonce, and the login must come from
// recurse.com.
func (a *auth) callback(w http.ResponseWriter, r *http.Request) {
	s, err := a.finishLogin(r)
	if err != nil {
		slog.Warn("login failed", "err", err)
		http.Error(w, "Login failed: "+err.Error(), http.StatusUnauthorized)
		return
	}
	u := s.user
	id := randomToken()
	a.mu.Lock()
	a.sessions[id] = s
	a.mu.Unlock()
	a.setCookie(w, loginCookie, "", -time.Second)
	a.setCookie(w, sessionCookie, id, sessionTTL)
	slog.Info("login", "user", u.Username(), "name", u.Name, "refreshable", s.refresh != "", "id_token_expires", s.idExp.Format(time.RFC3339))
	http.Redirect(w, r, "/", http.StatusFound)
}

func (a *auth) finishLogin(r *http.Request) (*session, error) {
	c, err := r.Cookie(loginCookie)
	if err != nil || c.Value == "" || c.Value != r.URL.Query().Get("state") {
		return nil, errors.New("state doesn't match this browser's login; start again")
	}
	a.mu.Lock()
	p, ok := a.logins[c.Value]
	delete(a.logins, c.Value)
	a.mu.Unlock()
	if !ok || time.Now().After(p.expires) {
		return nil, errors.New("login expired; start again")
	}
	if e := r.URL.Query().Get("error"); e != "" {
		return nil, fmt.Errorf("batchmate.id said %s: %s", e, r.URL.Query().Get("error_description"))
	}
	tok, err := a.oauth.Exchange(r.Context(), r.URL.Query().Get("code"), oauth2.VerifierOption(p.verifier))
	if err != nil {
		return nil, fmt.Errorf("token exchange: %w", err)
	}
	raw, idt, u, err := a.verifyIDToken(r.Context(), tok)
	if err != nil {
		return nil, err
	}
	if idt.Nonce != p.nonce {
		return nil, errors.New("id token nonce doesn't match")
	}
	return &session{
		user:    u,
		expires: time.Now().Add(sessionTTL),
		idToken: raw,
		idExp:   idt.Expiry,
		refresh: tok.RefreshToken,
	}, nil
}

// verifyIDToken checks the id token in a token response and reads who it's
// for. Only recurse.com logins with a numeric RC id get through.
func (a *auth) verifyIDToken(ctx context.Context, tok *oauth2.Token) (string, *oidc.IDToken, user, error) {
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		return "", nil, user{}, errors.New("no id_token in the token response")
	}
	idt, err := a.verifier.Verify(ctx, raw)
	if err != nil {
		return "", nil, user{}, fmt.Errorf("id token: %w", err)
	}
	var claims struct {
		Name       string `json:"name"`
		IDPIssuer  string `json:"idp_issuer"`
		IDPSubject string `json:"idp_subject"`
	}
	if err := idt.Claims(&claims); err != nil {
		return "", nil, user{}, fmt.Errorf("id token claims: %w", err)
	}
	if claims.IDPIssuer != rcIssuer || claims.IDPSubject == "" {
		return "", nil, user{}, fmt.Errorf("not a recurse.com login (idp_issuer %q)", claims.IDPIssuer)
	}
	for _, r := range claims.IDPSubject {
		if r < '0' || r > '9' {
			return "", nil, user{}, fmt.Errorf("RC id %q isn't a number", claims.IDPSubject)
		}
	}
	return raw, idt, user{RCID: claims.IDPSubject, Name: claims.Name}, nil
}

// errLoginAgain means the session's token has run out and can't be
// refreshed; the person has to log in again.
var errLoginAgain = errors.New("your login has expired; log in again")

// token returns an id token for s that's good for at least two more minutes,
// refreshing it if need be.
func (a *auth) token(ctx context.Context, s *session) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Until(s.idExp) > 2*time.Minute {
		return s.idToken, nil
	}
	if s.refresh == "" {
		return "", errLoginAgain
	}
	tok, err := a.oauth.TokenSource(ctx, &oauth2.Token{RefreshToken: s.refresh}).Token()
	if err != nil {
		slog.Warn("refresh failed", "user", s.user.Username(), "err", err)
		return "", errLoginAgain
	}
	raw, idt, u, err := a.verifyIDToken(ctx, tok)
	if err != nil || u.RCID != s.user.RCID {
		slog.Warn("refresh gave no usable id token", "user", s.user.Username(), "err", err)
		return "", errLoginAgain
	}
	s.idToken, s.idExp = raw, idt.Expiry
	if tok.RefreshToken != "" {
		s.refresh = tok.RefreshToken
	}
	slog.Info("refreshed", "user", s.user.Username(), "id_token_expires", s.idExp.Format(time.RFC3339))
	return s.idToken, nil
}

// current returns the live session for this browser, or nil.
func (a *auth) current(r *http.Request) *session {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	s, ok := a.sessions[c.Value]
	if !ok || now.After(s.expires) {
		delete(a.sessions, c.Value)
		s = nil
	}
	// Drop other expired sessions and abandoned logins while the lock is held.
	for id, o := range a.sessions {
		if now.After(o.expires) {
			delete(a.sessions, id)
		}
	}
	for st, p := range a.logins {
		if now.After(p.expires) {
			delete(a.logins, st)
		}
	}
	return s
}

func (a *auth) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
	a.setCookie(w, sessionCookie, "", -time.Second)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
