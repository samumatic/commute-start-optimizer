package report

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/samumatic/commute-start-optimizer/internal/config"
)

// fakeIdP is a minimal OpenID provider: discovery, JWKS and a token endpoint
// that returns an RS256 id_token for the nonce seen at the authorize step.
type fakeIdP struct {
	*httptest.Server
	key          *rsa.PrivateKey
	nonce, email string
	groups       []string
	verifierSeen bool
}

func newFakeIdP(t *testing.T) *fakeIdP {
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	f := &fakeIdP{key: k, email: "me@example.com"}
	mux := http.NewServeMux()
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.URL, "authorization_endpoint": f.URL + "/authorize", "token_endpoint": f.URL + "/token",
			"jwks_uri": f.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &k.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.verifierSeen = r.PostForm.Get("code_verifier") != ""
		sig, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: k}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
		claims, _ := json.Marshal(map[string]any{
			"iss": f.URL, "aud": "client", "sub": "123", "nonce": f.nonce, "email": f.email, "email_verified": true,
			"preferred_username": "me", "groups": f.groups, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(),
		})
		jws, _ := sig.Sign(claims)
		tok, _ := jws.CompactSerialize()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": tok})
	})
	return f
}

func TestOIDCLogin(t *testing.T) {
	srv, live, _ := settingsServer(t)
	idp := newFakeIdP(t)
	c := client(t)
	register(t, c, srv)

	// configure via the settings page: discovery is checked on save
	f := baseForm()
	f.Set("oidc_issuer", idp.URL)
	f.Set("oidc_client_id", "client")
	f.Set("oidc_secret", "s3cret")
	f.Set("oidc_name", "Test SSO")
	if code, body := do(t, c, srv, "POST", "/settings", f); code != 422 || !strings.Contains(body, "allowed") {
		t.Fatalf("empty allow list accepted: %d", code)
	}
	f.Set("oidc_allowed", "someone@else, me@example.com")
	if code, body := do(t, c, srv, "POST", "/settings", f); code != 200 {
		t.Fatalf("save oidc: %d %s", code, body)
	}
	if !live.Get().OIDCEnabled() || live.Get().OIDCClientSecret != "s3cret" {
		t.Fatal("oidc not live")
	}

	login := func(ok bool) {
		t.Helper()
		b := client(t)
		if code, body := do(t, b, srv, "GET", "/login", nil); code != 200 || !strings.Contains(body, "Continue with Test SSO") {
			t.Fatalf("login page: %d", code)
		}
		code, loc := do(t, b, srv, "GET", "/auth/oidc/login", nil)
		u, err := url.Parse(loc)
		if code != http.StatusFound || err != nil || !strings.HasPrefix(loc, idp.URL+"/authorize") {
			t.Fatalf("start: %d %s", code, loc)
		}
		q := u.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != srv.URL+"/auth/oidc/callback" {
			t.Fatalf("authorize params: %v", q)
		}
		idp.nonce = q.Get("nonce")
		// a forged state is refused
		if code, loc := do(t, b, srv, "GET", "/auth/oidc/callback?code=x&state=forged", nil); code != http.StatusSeeOther || loc != "/login" {
			t.Fatalf("forged state: %d %s", code, loc)
		}
		code, loc = do(t, b, srv, "GET", "/auth/oidc/login", nil)
		u, _ = url.Parse(loc)
		idp.nonce = u.Query().Get("nonce")
		code, loc = do(t, b, srv, "GET", "/auth/oidc/callback?code=x&state="+url.QueryEscape(u.Query().Get("state")), nil)
		want := "/setup" // no addresses saved yet, so the first-run guide
		if !ok {
			want = "/login"
		}
		if code != http.StatusSeeOther || loc != want {
			t.Fatalf("callback: %d %s, want %s", code, loc, want)
		}
		code, body := do(t, b, srv, "GET", "/profile", nil)
		if ok && (code != 200 || !strings.Contains(body, "<code>me</code>") || !strings.Contains(body, "You sign in with Test SSO")) {
			t.Fatalf("after sso: %d", code)
		}
		if !ok && code == 200 {
			t.Fatal("not-allowed user got in")
		}
		if !idp.verifierSeen {
			t.Fatal("no PKCE verifier sent")
		}
	}
	login(true)
	idp.email = "stranger@example.com"
	login(false)
	idp.groups = []string{"admins"}
	cfg, _ := config.LoadWith(map[string]string{"OIDC_ISSUER": idp.URL, "OIDC_CLIENT_ID": "client", "OIDC_ALLOWED": "admins", "OIDC_NAME": "Test SSO"})
	live.Set(cfg)
	login(true)
}

func TestAllowed(t *testing.T) {
	no := false
	if allowed("", oidcClaims{Email: "a@b"}) {
		t.Fatal("empty list allowed")
	}
	if allowed("a@b", oidcClaims{Email: "a@b", EmailVerified: &no}) {
		t.Fatal("unverified email allowed")
	}
	if !allowed(" A@B ", oidcClaims{Email: "a@b"}) || !allowed("me", oidcClaims{PreferredUsername: "Me"}) || !allowed("x,g", oidcClaims{Groups: []string{"g"}}) {
		t.Fatal("match failed")
	}
}
