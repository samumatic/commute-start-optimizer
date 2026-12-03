package report

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

// API tokens are managed on each user's profile page and read only that user's data. A new token is shown once, on the page
// the creation redirects to, and only its hash is stored.

func (s *Server) tokenCreate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("token_name"))
	if name == "" {
		name = "API token"
	}
	if len([]rune(name)) > 64 {
		name = string([]rune(name)[:64])
	}
	tok, err := s.Store.CreateToken(r.Context(), uid(r), name)
	if err != nil {
		slog.Error("create token", "err", err)
		http.Error(w, "creating the token failed", http.StatusInternalServerError)
		return
	}
	slog.Info("api token created", "name", name)
	s.sm.Put(r.Context(), "new_token", tok)
	http.Redirect(w, r, "/profile#api", http.StatusSeeOther)
}

func (s *Server) tokenDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad token id", http.StatusBadRequest)
		return
	}
	if err := s.Store.DeleteToken(r.Context(), uid(r), id); err != nil {
		slog.Error("delete token", "err", err)
		http.Error(w, "deleting the token failed", http.StatusInternalServerError)
		return
	}
	slog.Info("api token revoked", "id", id)
	http.Redirect(w, r, "/profile#api", http.StatusSeeOther)
}
