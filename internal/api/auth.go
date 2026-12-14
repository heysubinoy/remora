package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

const sessionCookie = "remora_session"

type ctxKey int

const (
	keyToken ctxKey = iota
	keyMachine
)

// Principal is who is calling.
type Principal struct {
	TokenID string
	Name    string
	Scope   string
}

// PrincipalFrom returns the authenticated caller (used by the MCP layer too).
func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(keyToken).(*Principal)
	return p
}

// WithPrincipal attaches a principal to a context (tests, MCP).
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, keyToken, p)
}

func bearer(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	return ""
}

// auth requires an API token (header) or session cookie with the given scope.
func (s *Server) auth(need string, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearer(r)
		viaCookie := false
		if tok == "" {
			if c, err := r.Cookie(sessionCookie); err == nil {
				tok, viaCookie = c.Value, true
			}
		}
		if tok == "" || !strings.HasPrefix(tok, secret.PrefixAPI) {
			writeErr(w, http.StatusUnauthorized, "sign in or send an API token (Authorization: Bearer rmr_...)")
			return
		}
		// Cookie auth is ambient: block cross-site writes.
		if viaCookie && r.Method != http.MethodGet && r.Method != http.MethodHead && !s.sameOrigin(r) {
			writeErr(w, http.StatusForbidden, "cross-origin request blocked")
			return
		}
		t, err := s.St.LookupAPIToken(r.Context(), tok)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusUnauthorized, "token is invalid or was revoked")
			return
		}
		if err != nil {
			s.writeStoreErr(w, err, "token")
			return
		}
		if !store.ScopeAllows(t.Scope, need) {
			writeErr(w, http.StatusForbidden, "this token has "+t.Scope+" scope; this action needs "+need)
			return
		}
		ctx := WithPrincipal(r.Context(), &Principal{TokenID: t.ID, Name: t.Name, Scope: t.Scope})
		h(w, r.WithContext(ctx))
	})
}

func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// Browsers always send Origin on cross-site POST/PUT/DELETE; fall back to
		// the Fetch metadata header when present.
		return r.Header.Get("Sec-Fetch-Site") == "" || r.Header.Get("Sec-Fetch-Site") == "same-origin"
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host == r.Host
}

func actor(r *http.Request) string {
	if p := PrincipalFrom(r.Context()); p != nil {
		return p.Name
	}
	return "unknown"
}

type loginReq struct {
	Token string `json:"token"`
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.allowLogin(clientIP(r)) {
		writeErr(w, http.StatusTooManyRequests, "too many attempts — wait a minute")
		return
	}
	var req loginReq
	if !decode(w, r, &req) {
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	t, err := s.St.LookupAPIToken(r.Context(), req.Token)
	if err != nil || !strings.HasPrefix(req.Token, secret.PrefixAPI) {
		writeErr(w, http.StatusUnauthorized, "that token isn't valid")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: req.Token, Path: "/", HttpOnly: true,
		Secure: s.Cfg.SecureCookies || r.TLS != nil, SameSite: http.SameSiteStrictMode,
		MaxAge: int((30 * 24 * time.Hour).Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]string{"name": t.Name, "scope": t.Scope})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", HttpOnly: true, MaxAge: -1, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	p := PrincipalFrom(r.Context())
	writeJSON(w, http.StatusOK, map[string]string{"name": p.Name, "scope": p.Scope, "tokenId": p.TokenID})
}

// allowLogin: 10 attempts per IP per minute.
func (s *Server) allowLogin(ip string) bool {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	cutoff := time.Now().Add(-time.Minute)
	var recent []time.Time
	for _, t := range s.loginTries[ip] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	if len(recent) >= 10 {
		s.loginTries[ip] = recent
		return false
	}
	s.loginTries[ip] = append(recent, time.Now())
	return true
}

// agentAuth authenticates a machine by its agent token.
func (s *Server) agentAuth(h func(http.ResponseWriter, *http.Request, *store.Machine)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearer(r)
		if !strings.HasPrefix(tok, secret.PrefixAgent) {
			writeErr(w, http.StatusUnauthorized, "agent token required")
			return
		}
		m, err := s.St.MachineByToken(r.Context(), tok)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "unknown agent — was this machine removed?")
			return
		}
		h(w, r, m)
	})
}
