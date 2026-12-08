package report

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alexedwards/scs/sqlite3store"
	"github.com/alexedwards/scs/v2"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"

	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/store"
)

// Auth: accounts with a role (admin or user). The first account, created at /register on a fresh
// install, is the admin; later accounts come from the admin's user page, from /register while
// sign-up is on, or from single sign-on (OIDC, set up on the settings page) for people on its
// allow list. Passwords: bcrypt. Sessions: alexedwards/scs in SQLite, holding the account id.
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

type userKey struct{}

// me is the signed-in user (by session or API token), if any.
func me(r *http.Request) (store.User, bool) {
	u, ok := r.Context().Value(userKey{}).(store.User)
	return u, ok
}

func withUser(r *http.Request, u store.User) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), userKey{}, u))
}

// identify loads the session's account on every request, so a role change or a deleted account
// takes effect at once. Sessions from before accounts had ids carry the sign-in name instead.
func (s *Server) identify(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		uid := s.sm.GetInt64(ctx, "uid")
		if uid == 0 {
			if old := s.sm.GetString(ctx, "user"); old != "" {
				uid = s.legacyUser(r, old)
			}
		}
		if uid != 0 {
			u, err := s.Store.User(ctx, uid)
			switch {
			case err == nil:
				r = withUser(r, u)
				// last seen for the Users page; written at most every few minutes
				if now := s.now(); now.Sub(u.LastSeen) > 5*time.Minute {
					if err := s.Store.TouchUser(ctx, u.ID, now); err != nil {
						slog.Warn("last seen", "err", err)
					}
				}
			case errors.Is(err, store.ErrNoUser):
				s.sm.Remove(ctx, "uid")
			default:
				slog.Error("load user", "err", err)
			}
		}
		h.ServeHTTP(w, r)
	})
}

// legacyUser maps a pre-v4 session's sign-in name ("name" or "name (SSO)") to its account.
func (s *Server) legacyUser(r *http.Request, old string) int64 {
	ctx := r.Context()
	s.sm.Remove(ctx, "user")
	var u store.User
	var err error
	if strings.HasSuffix(old, " (SSO)") {
		u, err = s.Store.UserBySSO(ctx, old)
	} else {
		u, _, err = s.Store.UserByName(ctx, old)
	}
	if err != nil {
		return 0
	}
	s.sm.Put(ctx, "uid", u.ID)
	return u.ID
}

// signIn renews the session token (no fixation) and records the account.
func (s *Server) signIn(r *http.Request, uid int64) error {
	if err := s.sm.RenewToken(r.Context()); err != nil {
		return err
	}
	s.sm.Remove(r.Context(), "user")
	s.sm.Put(r.Context(), "uid", uid)
	return nil
}

// viewer guards the report and roadworks: open to anyone when the public-report setting is on
// (the report pages then serve visitors the public summary, see public.go), otherwise like member.
func (s *Server) viewer(h http.Handler) http.Handler {
	gated := s.member(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := me(r); !ok && s.Live.Get().PublicReport {
			w.Header().Set("Cache-Control", "no-store")
			h.ServeHTTP(w, r)
			return
		}
		gated.ServeHTTP(w, r)
	})
}

// subject is whose data a page shows: the signed-in user's, else (public report) the owner's.
func (s *Server) subject(r *http.Request) (int64, bool) {
	if u, ok := me(r); ok {
		return u.ID, true
	}
	o, err := s.Store.Owner(r.Context())
	if err != nil {
		return 0, false
	}
	return o.ID, false
}

// uid is the signed-in user's id; only for handlers behind member or admin.
func uid(r *http.Request) int64 {
	u, _ := me(r)
	return u.ID
}

// member requires a signed-in user. Before the first account exists, it sends people to /register.
func (s *Server) member(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := me(r); ok {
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

// admin requires a signed-in admin.
func (s *Server) admin(h http.Handler) http.Handler {
	return s.member(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, _ := me(r); !u.Admin() {
			http.Error(w, "only an admin can open this page", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	}))
}

type authView struct {
	Register bool
	First    bool // the first account: the admin of a fresh install
	SignUp   bool // the sign-in page offers "create an account"
	Username string
	Name     string
	Error    string
	Min      int
	OIDC     string     // button label when OIDC is configured
	Rail     []railStep // the first account: the setup guide's steps beside the form
}

func (s *Server) renderAuth(w http.ResponseWriter, code int, v authView) {
	v.Min = minPassword
	cfg := s.Live.Get()
	if cfg.OIDCEnabled() && !v.Register {
		v.OIDC = cfg.OIDCName
	}
	v.SignUp = cfg.SignUp && !v.Register
	if v.First {
		v.Rail = rail(true, "", "", 0, "")
	}
	w.Header().Set("Cache-Control", "no-store")
	render(w, authPage, code, v)
}

// registration is whether /register may create an account now: the first one (the admin) on a
// fresh install, later only while the admin has sign-up turned on.
func (s *Server) registration(ctx context.Context) (open, first bool, err error) {
	n, err := s.Store.UserCount(ctx)
	if err != nil {
		return false, false, err
	}
	if n == 0 {
		return true, true, nil
	}
	return s.Live.Get().SignUp, false, nil
}

func (s *Server) registerGet(w http.ResponseWriter, r *http.Request) {
	open, first, err := s.registration(r.Context())
	if err != nil || !open {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	s.renderAuth(w, http.StatusOK, authView{Register: true, First: first})
}

func (s *Server) registerPost(w http.ResponseWriter, r *http.Request) {
	user := strings.TrimSpace(r.PostFormValue("username"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	pw, pw2 := r.PostFormValue("password"), r.PostFormValue("password2")
	open, first, err := s.registration(r.Context())
	if err != nil || !open {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	v := authView{Register: true, First: first, Username: user, Name: name}
	switch {
	case len([]rune(name)) > 64:
		v.Error = "Keep your name to 64 characters."
	case user == "" || len(user) > 64:
		v.Error = "Pick a user name (up to 64 characters)."
	case len([]rune(pw)) < minPassword:
		v.Error = fmt.Sprintf("The password needs at least %d characters.", minPassword)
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
	id, err := s.Store.CreateUser(r.Context(), store.User{Username: user, DisplayName: name}, string(hash), first)
	if errors.Is(err, store.ErrUserExists) {
		if first {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		v.Error = "That user name is taken."
		s.renderAuth(w, http.StatusUnprocessableEntity, v)
		return
	}
	if err == nil && first {
		s.browserTZ(r)
	}
	if err == nil {
		err = s.signIn(r, id)
	}
	if err != nil {
		slog.Error("register", "err", err)
		http.Error(w, "register failed", http.StatusInternalServerError)
		return
	}
	slog.Info("account created", "user", user, "admin", first)
	http.Redirect(w, r, "/setup", http.StatusSeeOther)
}

// browserTZ makes the time zone the browser reported at sign-up the app's zone, unless one is saved.
// A missing or unknown zone leaves the default (UTC); it can be changed in Settings → Schedule.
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
	if u, ok := me(r); ok {
		http.Redirect(w, r, s.landing(r.Context(), u), http.StatusSeeOther)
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
	if user == "" || pw == "" {
		s.renderAuth(w, http.StatusUnprocessableEntity, authView{Username: user, Error: "Enter your user name and password."})
		return
	}
	u, hash, err := s.Store.UserByName(r.Context(), user)
	if err != nil && !errors.Is(err, store.ErrNoUser) {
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
	if err := s.signIn(r, u.ID); err != nil {
		slog.Error("login session", "err", err)
		http.Error(w, "login failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, s.landing(r.Context(), u), http.StatusSeeOther)
}

// landing is where a fresh sign-in goes: the setup guide until it is done, then the report.
func (s *Server) landing(ctx context.Context, u store.User) string {
	if s.setupStep(ctx, u) != stepDone {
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
	u, err := s.ssoAccount(ctx, cfg.OIDCIssuer, idt.Subject, c)
	if err != nil {
		fail("Single sign-on failed.", err)
		return
	}
	if err := s.signIn(r, u.ID); err != nil {
		fail("Single sign-on failed.", err)
		return
	}
	name := u.Username
	slog.Info("oidc login", "user", name)
	http.Redirect(w, r, s.landing(r.Context(), u), http.StatusSeeOther)
}

// ssoKey names a single sign-on identity: issuer and subject, which the provider keeps stable.
func ssoKey(issuer, subject string) string { return "oidc:" + issuer + "#" + subject }

// ssoAccount finds the account of a single sign-on identity, or creates one. An identity is never
// matched to an existing account by name or email, since anyone on the allow list could otherwise
// claim the admin's user name; a person links SSO to their account from their profile instead.
func (s *Server) ssoAccount(ctx context.Context, issuer, subject string, c oidcClaims) (store.User, error) {
	key := ssoKey(issuer, subject)
	u, err := s.Store.UserBySSO(ctx, key)
	if err == nil || !errors.Is(err, store.ErrNoUser) {
		return u, err
	}
	login := c.PreferredUsername
	if login == "" {
		login = c.Email
	}
	if login == "" {
		login = subject
	}
	// Identities stored before v4 are keyed by their sign-in name; move them to issuer and subject.
	if u, err := s.Store.UserBySSO(ctx, login+" (SSO)"); err == nil {
		return u, s.Store.LinkSSO(ctx, u.ID, key)
	}
	nu := store.User{Username: login, DisplayName: strings.TrimSpace(c.Name), SSO: key, Role: store.RoleUser}
	for i := 2; ; i++ {
		id, err := s.Store.CreateUser(ctx, nu, "", false)
		if errors.Is(err, store.ErrUserExists) && i < 100 {
			nu.Username = login + "-" + strconv.Itoa(i)
			continue
		}
		if err != nil {
			return store.User{}, err
		}
		slog.Info("account created by single sign-on", "user", nu.Username)
		return s.Store.User(ctx, id)
	}
}
