package server

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/OpsKiln/promdraft/internal/auth"
	"github.com/OpsKiln/promdraft/internal/store"
)

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._@-]{1,63}$`)

func (s *Server) getSession(r *request) (any, error) {
	n, err := s.store.CountUsers()
	return map[string]any{"user": r.user, "setupRequired": n == 0, "version": s.version}, err
}

// mayLogin refuses passwords over plain HTTP, except on this computer.
func (s *Server) mayLogin(r *request) error {
	if s.https(r.Request) || s.cfg.AllowHTTP || local(r.Request) {
		return nil
	}
	return fail(http.StatusForbidden, "PromDraft needs HTTPS. Set PROMDRAFT_TLS_CERT_FILE, or put a TLS proxy in front and add it to PROMDRAFT_TRUSTED_PROXIES. For a test network only, set PROMDRAFT_ALLOW_HTTP=true")
}

func newAccount(name, password string) error {
	if !validName.MatchString(name) {
		return bad("the user name needs 2 to 64 letters, digits or . _ @ -")
	}
	if err := auth.CheckPassword(name, password); err != nil {
		return bad(err.Error())
	}
	return nil
}

func (s *Server) setup(r *request) (any, error) {
	var in struct{ Token, Username, Password string }
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	if err := s.mayLogin(r); err != nil {
		return nil, err
	}
	if !s.perIP.Take("setup "+r.ip, 20) {
		return nil, fail(http.StatusTooManyRequests, "too many attempts, wait 15 minutes")
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if !s.matchSetup(in.Token) {
		return nil, fail(http.StatusForbidden, "the setup token is wrong; find it in the server log")
	}
	if err := newAccount(in.Username, in.Password); err != nil {
		return nil, err
	}
	if err := s.store.CreateUser(in.Username, auth.Hash(in.Password), "admin", false, true); err != nil {
		return nil, bad(err.Error())
	}
	s.setupToken = ""
	s.audited(r, in.Username, "setup", "first admin created")
	return s.startSession(r, in.Username)
}

func (s *Server) startSession(r *request, name string) (any, error) {
	u, err := s.store.UserByName(name)
	if err != nil {
		return nil, err
	}
	token := auth.Token()
	if err := s.store.AddSession(auth.TokenHash(token), u.ID); err != nil {
		return nil, err
	}
	s.setCookie(r, token, int(store.SessionMax.Seconds()))
	return map[string]any{"user": u}, nil
}

func (s *Server) login(r *request) (any, error) {
	var in struct{ Username, Password string }
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	if err := s.mayLogin(r); err != nil {
		return nil, err
	}
	if len(in.Username) > 64 || len(in.Password) > 256 {
		return nil, fail(http.StatusUnauthorized, "the user name or password is wrong")
	}
	pair := in.Username + "\x00" + r.ip
	if !s.perIP.Take(r.ip, 50) || !s.perUser.Take(pair, 8) {
		s.audited(r, in.Username, "login blocked", "too many attempts")
		return nil, fail(http.StatusTooManyRequests, "too many attempts, wait 15 minutes")
	}
	u, err := s.store.UserByName(in.Username)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	hash := ""
	if u != nil {
		hash = u.Hash
	}
	if !auth.Verify(hash, in.Password) || u.Disabled {
		s.audited(r, in.Username, "login failed", "")
		return nil, fail(http.StatusUnauthorized, "the user name or password is wrong")
	}
	s.perUser.Reset(pair)
	if r.user != nil { // Never keep an old session next to the new one.
		s.endSession(r)
	}
	s.audited(r, u.Username, "login", "")
	return s.startSession(r, u.Username)
}

func (s *Server) endSession(r *request) {
	if c, err := r.Cookie(s.cookieName(r.Request)); err == nil {
		if err := s.store.DeleteSession(auth.TokenHash(c.Value)); err != nil {
			s.log.Error("end session", "error", err)
		}
	}
}

func (s *Server) logout(r *request) (any, error) {
	s.endSession(r)
	s.setCookie(r, "", -1)
	s.audited(r, r.user.Username, "logout", "")
	return map[string]bool{"ok": true}, nil
}

func (s *Server) changePassword(r *request) (any, error) {
	var in struct{ Current, Password string }
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	if !s.perUser.Take("password "+r.user.Username, 8) {
		return nil, fail(http.StatusTooManyRequests, "too many attempts, wait 15 minutes")
	}
	if !auth.Verify(r.user.Hash, in.Current) {
		return nil, bad("the current password is wrong")
	}
	if in.Current == in.Password {
		return nil, bad("choose a different password")
	}
	if err := auth.CheckPassword(r.user.Username, in.Password); err != nil {
		return nil, bad(err.Error())
	}
	if err := s.store.SetPassword(r.user.ID, auth.Hash(in.Password), false); err != nil {
		return nil, err
	}
	s.audited(r, r.user.Username, "password changed", "")
	return s.startSession(r, r.user.Username)
}

func (s *Server) users(*request) (any, error) {
	u, err := s.store.Users()
	return map[string]any{"users": u}, err
}

func (s *Server) createUser(r *request) (any, error) {
	var in struct{ Username, Password, Role string }
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	if rank[in.Role] == 0 {
		return nil, bad("choose a role")
	}
	if err := newAccount(in.Username, in.Password); err != nil {
		return nil, err
	}
	if _, err := s.store.UserByName(in.Username); err == nil {
		return nil, bad("this user name exists")
	}
	if err := s.store.CreateUser(in.Username, auth.Hash(in.Password), in.Role, true, false); err != nil {
		return nil, err
	}
	s.audited(r, r.user.Username, "user created", in.Username+" as "+in.Role)
	return s.users(r)
}

func (s *Server) userByID(id int64) (*store.User, error) {
	list, err := s.store.Users()
	if err != nil {
		return nil, err
	}
	for _, u := range list {
		if u.ID == id {
			return u, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Server) updateUser(r *request) (any, error) {
	var in struct {
		ID       int64
		Role     string
		Disabled bool
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	if rank[in.Role] == 0 {
		return nil, bad("choose a role")
	}
	u, err := s.userByID(in.ID)
	if err != nil {
		return nil, err
	}
	if u.ID == r.user.ID {
		return nil, bad("you cannot change your own role")
	}
	if err := s.store.UpdateUser(in.ID, in.Role, in.Disabled); err != nil {
		return nil, err
	}
	s.audited(r, r.user.Username, "user changed", fmt.Sprintf("%s: role %s, disabled %t", u.Username, in.Role, in.Disabled))
	return s.users(r)
}

func (s *Server) deleteUser(r *request) (any, error) {
	var in struct{ ID int64 }
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	u, err := s.userByID(in.ID)
	if err != nil {
		return nil, err
	}
	if u.ID == r.user.ID {
		return nil, bad("you cannot delete your own account")
	}
	if err := s.store.DeleteUser(in.ID); err != nil {
		return nil, err
	}
	s.audited(r, r.user.Username, "user deleted", u.Username)
	return s.users(r)
}

func (s *Server) resetPassword(r *request) (any, error) {
	var in struct {
		ID       int64
		Password string
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	u, err := s.userByID(in.ID)
	if err != nil {
		return nil, err
	}
	if u.ID == r.user.ID {
		return nil, bad("use Change password for your own account")
	}
	if err := auth.CheckPassword(u.Username, in.Password); err != nil {
		return nil, bad(err.Error())
	}
	if err := s.store.SetPassword(in.ID, auth.Hash(in.Password), true); err != nil {
		return nil, err
	}
	s.audited(r, r.user.Username, "password reset", u.Username)
	return s.users(r)
}

func (s *Server) audit(r *request) (any, error) {
	before := int64(1) << 62
	fmt.Sscan(r.URL.Query().Get("before"), &before)
	events, err := s.store.Audit(before, 100)
	return map[string]any{"events": events}, err
}
