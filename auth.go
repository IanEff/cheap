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

type session struct {
	user    user
	expires time.Time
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
	sessions map[string]session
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
		sessions: map[string]session{},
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
	u, err := a.finishLogin(r)
	if err != nil {
		slog.Warn("login failed", "err", err)
		http.Error(w, "Login failed: "+err.Error(), http.StatusUnauthorized)
		return
	}
	id := randomToken()
	a.mu.Lock()
	a.sessions[id] = session{user: u, expires: time.Now().Add(sessionTTL)}
	a.mu.Unlock()
	a.setCookie(w, loginCookie, "", -time.Second)
	a.setCookie(w, sessionCookie, id, sessionTTL)
	slog.Info("login", "user", u.Username(), "name", u.Name)
	http.Redirect(w, r, "/", http.StatusFound)
}

func (a *auth) finishLogin(r *http.Request) (user, error) {
	c, err := r.Cookie(loginCookie)
	if err != nil || c.Value == "" || c.Value != r.URL.Query().Get("state") {
		return user{}, errors.New("state doesn't match this browser's login; start again")
	}
	a.mu.Lock()
	p, ok := a.logins[c.Value]
	delete(a.logins, c.Value)
	a.mu.Unlock()
	if !ok || time.Now().After(p.expires) {
		return user{}, errors.New("login expired; start again")
	}
	if e := r.URL.Query().Get("error"); e != "" {
		return user{}, fmt.Errorf("batchmate.id said %s: %s", e, r.URL.Query().Get("error_description"))
	}
	tok, err := a.oauth.Exchange(r.Context(), r.URL.Query().Get("code"), oauth2.VerifierOption(p.verifier))
	if err != nil {
		return user{}, fmt.Errorf("token exchange: %w", err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok {
		return user{}, errors.New("no id_token in the token response")
	}
	idt, err := a.verifier.Verify(r.Context(), raw)
	if err != nil {
		return user{}, fmt.Errorf("id token: %w", err)
	}
	if idt.Nonce != p.nonce {
		return user{}, errors.New("id token nonce doesn't match")
	}
	var claims struct {
		Name       string `json:"name"`
		IDPIssuer  string `json:"idp_issuer"`
		IDPSubject string `json:"idp_subject"`
	}
	if err := idt.Claims(&claims); err != nil {
		return user{}, fmt.Errorf("id token claims: %w", err)
	}
	if claims.IDPIssuer != rcIssuer || claims.IDPSubject == "" {
		return user{}, fmt.Errorf("not a recurse.com login (idp_issuer %q)", claims.IDPIssuer)
	}
	for _, r := range claims.IDPSubject {
		if r < '0' || r > '9' {
			return user{}, fmt.Errorf("RC id %q isn't a number", claims.IDPSubject)
		}
	}
	return user{RCID: claims.IDPSubject, Name: claims.Name}, nil
}

// current returns the session's user, or false if there isn't a live one.
func (a *auth) current(r *http.Request) (user, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return user{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[c.Value]
	if !ok || time.Now().After(s.expires) {
		delete(a.sessions, c.Value)
		return user{}, false
	}
	return s.user, true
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
