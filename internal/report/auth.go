package report

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/alexedwards/scs/sqlite3store"
	"github.com/alexedwards/scs/v2"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// Auth: one local admin account (bcrypt), created on first start via /register, plus optional
// OIDC sign-in configured on the settings page. Sessions: alexedwards/scs in SQLite.
// OIDC: coreos/go-oidc + golang.org/x/oauth2 (state, nonce, PKCE). CSRF: http.CrossOriginProtection.

const minPassword = 8

// dummyHash keeps a login for an unknown user as slow as one with a wrong password.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("not-a-password"), bcrypt.DefaultCost)

func newSessions(st *store.Store) *scs.SessionManager {
	sm := scs.New()
	sm.Store = sqlite3store.New(st.DB())
	// Sliding: each visit extends the session by 30 days; hard cap one year.
	sm.IdleTimeout = 30 * 24 * time.Hour
	sm.Lifetime = 365 * 24 * time.Hour
	sm.Cookie.Name = "commute_session"
	sm.Cookie.HttpOnly = true
	sm.Cookie.SameSite = http.SameSiteLaxMode
	sm.Cookie.Persist = true
	return sm
}

func (s *Server) userOf(r *http.Request) string { return s.sm.GetString(r.Context(), "user") }

// signIn renews the session token (no fixation) and records the user.
func (s *Server) signIn(r *http.Request, user string) error {
	if err := s.sm.RenewToken(r.Context()); err != nil {
		return err
	}
	s.sm.Put(r.Context(), "user", user)
	return nil
}

// viewer guards the report: open when the public-report setting is on, otherwise like admin.
func (s *Server) viewer(h http.Handler) http.Handler {
	gated := s.admin(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Live.Get().PublicReport {
			h.ServeHTTP(w, r)
			return
		}
		gated.ServeHTTP(w, r)
	})
}

// admin requires a signed-in user. Before the first account exists, it sends people to /register.
func (s *Server) admin(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.userOf(r) != "" {
			h.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet || strings.HasPrefix(r.URL.Path, "/settings/") {
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		n, err := s.Store.UserCount(r.Context())
		switch {
		case err != nil:
			http.Error(w, "auth failed", http.StatusInternalServerError)
		case n == 0:
			http.Redirect(w, r, "/register", http.StatusSeeOther)
		default:
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		}
	})
}

type authView struct {
	Register bool
	Username string
	Name     string
	Error    string
	Min      int
	OIDC     string // button label when OIDC is configured
}

func (s *Server) renderAuth(w http.ResponseWriter, code int, v authView) {
	v.Min = minPassword
	if cfg := s.Live.Get(); cfg.OIDCEnabled() && !v.Register {
		v.OIDC = cfg.OIDCName
	}
	w.Header().Set("Cache-Control", "no-store")
	render(w, authPage, code, v)
}

func (s *Server) registerGet(w http.ResponseWriter, r *http.Request) {
	if n, err := s.Store.UserCount(r.Context()); err != nil || n > 0 {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	s.renderAuth(w, http.StatusOK, authView{Register: true})
}

func (s *Server) registerPost(w http.ResponseWriter, r *http.Request) {
	user := strings.TrimSpace(r.PostFormValue("username"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	pw, pw2 := r.PostFormValue("password"), r.PostFormValue("password2")
	v := authView{Register: true, Username: user, Name: name}
	switch {
	case len([]rune(name)) > 64:
		v.Error = "Keep your name to 64 characters."
	case user == "" || len(user) > 64:
		v.Error = "Pick a user name (up to 64 characters)."
	case len([]rune(pw)) < minPassword:
		v.Error = "The password needs at least 8 characters."
	case pw != pw2:
		v.Error = "The two passwords don't match."
	}
	if v.Error != "" {
		s.renderAuth(w, http.StatusUnprocessableEntity, v)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		v.Error = "That password can't be used (at most 72 bytes)."
		s.renderAuth(w, http.StatusUnprocessableEntity, v)
		return
	}
	_, err = s.Store.CreateFirstUser(r.Context(), user, string(hash))
	if errors.Is(err, store.ErrUserExists) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if err == nil {
		err = s.Store.SetDisplayName(r.Context(), user, name)
	}
	if err == nil {
		s.browserTZ(r)
	}
	if err == nil {
		err = s.signIn(r, user)
	}
	if err != nil {
		slog.Error("register", "err", err)
		http.Error(w, "register failed", http.StatusInternalServerError)
		return
	}
	slog.Info("admin account created", "user", user)
	http.Redirect(w, r, "/setup", http.StatusSeeOther)
}

// browserTZ makes the time zone the browser reported at sign-up the app's zone, unless one is saved.
// A missing or unknown zone leaves the default (UTC); it can be changed in Settings → Sampling.
func (s *Server) browserTZ(r *http.Request) {
	tz := strings.TrimSpace(r.PostFormValue("tz"))
	if tz == "" || len(tz) > 64 {
		return
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return
	}
	saved, err := s.Store.Settings(r.Context())
	if err != nil || saved["COMMUTE_TZ"] != "" {
		return
	}
	if err := s.saveSetting(r.Context(), "COMMUTE_TZ", tz); err != nil {
		slog.Error("save browser time zone", "err", err)
	}
}

func (s *Server) loginGet(w http.ResponseWriter, r *http.Request) {
	if n, err := s.Store.UserCount(r.Context()); err == nil && n == 0 {
		http.Redirect(w, r, "/register", http.StatusSeeOther)
		return
	}
	if s.userOf(r) != "" {
		http.Redirect(w, r, s.landing(r.Context()), http.StatusSeeOther)
		return
	}
	v := authView{}
	if msg := s.sm.PopString(r.Context(), "flash"); msg != "" {
		v.Error = msg
	}
	s.renderAuth(w, http.StatusOK, v)
}

func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	user := strings.TrimSpace(r.PostFormValue("username"))
	pw := r.PostFormValue("password")
	_, hash, err := s.Store.UserByName(r.Context(), user)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Error("login", "err", err)
		http.Error(w, "login failed", http.StatusInternalServerError)
		return
	}
	known := err == nil
	if !known {
		hash = string(dummyHash)
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) != nil || !known {
		slog.Warn("login failed", "user", user)
		time.Sleep(time.Second) // slow down guessing
		s.renderAuth(w, http.StatusUnauthorized, authView{Username: user, Error: "Wrong user name or password."})
		return
	}
	if err := s.signIn(r, user); err != nil {
		slog.Error("login session", "err", err)
		http.Error(w, "login failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, s.landing(r.Context()), http.StatusSeeOther)
}

// landing is where a fresh sign-in goes: the setup guide until it is done, then the report.
func (s *Server) landing(ctx context.Context) string {
	if s.setupStep(ctx) != stepDone {
		return "/setup"
	}
	return "/"
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.sm.Destroy(r.Context()); err != nil {
		slog.Error("logout", "err", err)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// --- OIDC ---

type oidcCache struct {
	mu       sync.Mutex
	issuer   string
	provider *oidc.Provider
}

// provider discovers the issuer once and reuses it until the issuer setting changes.
func (s *Server) oidcProvider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	s.oidc.mu.Lock()
	defer s.oidc.mu.Unlock()
	if s.oidc.provider != nil && s.oidc.issuer == issuer {
		return s.oidc.provider, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	p, err := oidc.NewProvider(oidc.ClientContext(cctx, &http.Client{Timeout: 10 * time.Second}), issuer)
	if err != nil {
		return nil, err
	}
	s.oidc.issuer, s.oidc.provider = issuer, p
	return p, nil
}

// CallbackURL is the redirect URI to register at the identity provider.
func CallbackURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	host := r.Host
	if h := r.Header.Get("X-Forwarded-Host"); h != "" {
		host = h
	}
	return (&url.URL{Scheme: scheme, Host: host, Path: "/auth/oidc/callback"}).String()
}

func (s *Server) oauthConfig(r *http.Request, cfg *config.Config, p *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{
		ClientID: cfg.OIDCClientID, ClientSecret: cfg.OIDCClientSecret,
		Endpoint: p.Endpoint(), RedirectURL: CallbackURL(r),
		Scopes: []string{oidc.ScopeOpenID, "profile", "email", "groups"},
	}
}

func randString() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	cfg := s.Live.Get()
	if !cfg.OIDCEnabled() {
		http.NotFound(w, r)
		return
	}
	p, err := s.oidcProvider(r.Context(), cfg.OIDCIssuer)
	if err != nil {
		slog.Error("oidc discovery", "err", err)
		s.renderAuth(w, http.StatusBadGateway, authView{Error: "The identity provider can't be reached right now."})
		return
	}
	state, nonce, verifier := randString(), randString(), oauth2.GenerateVerifier()
	s.sm.Put(r.Context(), "oidc_state", state)
	s.sm.Put(r.Context(), "oidc_nonce", nonce)
	s.sm.Put(r.Context(), "oidc_verifier", verifier)
	http.Redirect(w, r, s.oauthConfig(r, cfg, p).AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

type oidcClaims struct {
	Email             string   `json:"email"`
	EmailVerified     *bool    `json:"email_verified"`
	PreferredUsername string   `json:"preferred_username"`
	Name              string   `json:"name"`
	Groups            []string `json:"groups"`
}

// allowed matches the comma-separated allow list against the user's email, user name and groups.
// An empty list lets nobody in.
func allowed(list string, c oidcClaims) bool {
	emailOK := c.Email != "" && (c.EmailVerified == nil || *c.EmailVerified)
	for _, a := range strings.Split(list, ",") {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if (emailOK && strings.EqualFold(a, c.Email)) || (c.PreferredUsername != "" && strings.EqualFold(a, c.PreferredUsername)) {
			return true
		}
		for _, g := range c.Groups {
			if a == g {
				return true
			}
		}
	}
	return false
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	fail := func(msg string, err error) {
		slog.Warn("oidc login failed", "reason", msg, "err", err)
		s.sm.Put(ctx, "flash", msg)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}
	cfg := s.Live.Get()
	if !cfg.OIDCEnabled() {
		http.NotFound(w, r)
		return
	}
	state, nonce, verifier := s.sm.PopString(ctx, "oidc_state"), s.sm.PopString(ctx, "oidc_nonce"), s.sm.PopString(ctx, "oidc_verifier")
	if e := r.URL.Query().Get("error"); e != "" {
		fail("Single sign-on was cancelled or refused.", errors.New(e))
		return
	}
	if state == "" || r.URL.Query().Get("state") != state {
		fail("Sign-in expired, please try again.", errors.New("state mismatch"))
		return
	}
	p, err := s.oidcProvider(ctx, cfg.OIDCIssuer)
	if err != nil {
		fail("The identity provider can't be reached right now.", err)
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := s.oauthConfig(r, cfg, p).Exchange(cctx, r.URL.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		fail("Single sign-on failed.", err)
		return
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok {
		fail("Single sign-on failed.", errors.New("no id_token"))
		return
	}
	idt, err := p.Verifier(&oidc.Config{ClientID: cfg.OIDCClientID}).Verify(cctx, raw)
	if err != nil || idt.Nonce != nonce {
		fail("Single sign-on failed.", err)
		return
	}
	var c oidcClaims
	if err := idt.Claims(&c); err != nil {
		fail("Single sign-on failed.", err)
		return
	}
	if !allowed(cfg.OIDCAllowed, c) {
		fail("Your account isn't on this app's allow list.", errors.New("not allowed: "+c.Email+" / "+c.PreferredUsername))
		return
	}
	name := c.PreferredUsername
	if name == "" {
		name = c.Email
	}
	if name == "" {
		name = idt.Subject
	}
	user := name + " (SSO)"
	if err := s.signIn(r, user); err != nil {
		fail("Single sign-on failed.", err)
		return
	}
	// First SSO sign-in: show the provider's full name instead of an email or login.
	if cur, err := s.Store.DisplayName(ctx, user); err == nil && cur == "" && strings.TrimSpace(c.Name) != "" {
		if err := s.Store.SetDisplayName(ctx, user, strings.TrimSpace(c.Name)); err != nil {
			slog.Error("display name", "err", err)
		}
	}
	slog.Info("oidc login", "user", name)
	http.Redirect(w, r, s.landing(r.Context()), http.StatusSeeOther)
}
