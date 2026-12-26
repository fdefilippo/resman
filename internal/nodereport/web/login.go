package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/fdefilippo/resman/internal/httpsecurity"
	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/nodereport/session"
)

const (
	messageRefused = "The sign-in was refused. Check the account and the password, " +
		"or ask an administrator of this host whether the account may read this report."
	messageUnavailable = "Signing in is not available at the moment. Try again later."
	messageStaleForm   = "The form was no longer valid. Sign in again."
)

// refusalTime is the least time from the start of a check to a refusal. PAM delays a
// wrong password, but nothing delays a missing group, so without it the speed of the
// answer would tell that the password was right.
const refusalTime = 5 * time.Second

type loginView struct {
	Message *message // Nil on the first visit.
	CSRF    string
}

func (s *server) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, live := s.Sessions.Get(cookieValue(r, sessionCookie), false); live {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.renderLogin(w, r, http.StatusOK, "")
}

// renderLogin shows the sign-in form. There is no session yet, so its token is
// compared with a cookie. A token that the browser already has is kept, because
// the form can be open in another tab.
func (s *server) renderLogin(w http.ResponseWriter, r *http.Request, code int, explanation string) {
	token, err := session.NewToken()
	if err != nil {
		s.internalError(w, "Create a form token", err)
		return
	}
	if known := cookieValue(r, loginCookie); len(known) == len(token) {
		token = known
	} else {
		setCookie(w, loginCookie, token)
	}
	view := loginView{CSRF: token}
	if explanation != "" {
		view.Message = &message{Problem: true, Text: explanation}
	}
	s.render(w, code, "login.html", "login.html", view)
}

func validToken(r *http.Request, expected string) bool {
	return expected != "" && httpsecurity.EqualCredential(r.PostForm.Get("csrf"), expected)
}

func (s *server) signIn(w http.ResponseWriter, r *http.Request) {
	if !readForm(w, r) {
		return
	}
	if !validToken(r, cookieValue(r, loginCookie)) {
		s.renderLogin(w, r, http.StatusForbidden, messageStaleForm)
		return
	}
	remote, err := remoteAddress(r)
	if err != nil {
		s.internalError(w, "Read the browser address", err)
		return
	}
	username := r.PostForm.Get("username")
	log := s.Log.With("account", authcheck.LoggedName(username), "remote", remote)

	request := authcheck.Request{
		Operation: authcheck.OperationLogin, Username: username, Password: r.PostForm.Get("password"), RemoteAddress: remote,
	}
	if !request.Checkable() {
		// This depends only on the input and tells nothing about the host, so the
		// answer neither waits nor counts as a failure.
		log.Warn("Sign-in refused", "reason", "a field is empty, too long or malformed")
		s.renderLogin(w, r, http.StatusUnauthorized, messageRefused)
		return
	}
	attempt, wait := s.Throttle.Begin(username, remote)
	if wait > 0 {
		seconds := int64((wait + time.Second - 1) / time.Second)
		log.Warn("Sign-in throttled", "wait", wait)
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		s.renderLogin(w, r, http.StatusTooManyRequests,
			fmt.Sprintf("Too many sign-ins have failed. Wait %d seconds, then try again.", seconds))
		return
	}
	began := time.Now()
	response, err := s.askPassword(r.Context(), request)
	switch {
	case err == nil && response.Outcome == authcheck.OutcomeAccepted:
		s.Throttle.Succeeded(attempt)
		s.startSession(w, r, remote, response)
	case err == nil && response.Outcome == authcheck.OutcomeRefused:
		s.Throttle.Failed(attempt)
		log.Warn("Sign-in refused")
		s.refuse(w, r, began)
	default:
		s.Throttle.Undo(attempt)
		log.Error("Sign-in unavailable", "error", unavailableCheck(err))
		s.renderLogin(w, r, http.StatusServiceUnavailable, messageUnavailable)
	}
}

// refuse answers a refused sign-in, but not before refusalTime has passed since the
// check began. The failure counts from that time too, so neither this answer nor a
// later wait shows how long the check took. No slot is held.
func (s *server) refuse(w http.ResponseWriter, r *http.Request, began time.Time) {
	timer := time.NewTimer(time.Until(began.Add(s.refusalTime)))
	defer timer.Stop()
	select {
	case <-timer.C:
		s.renderLogin(w, r, http.StatusUnauthorized, messageRefused)
	case <-r.Context().Done(): // Nobody waits for the answer.
	}
}

// askPassword checks a sign-in unless too many others are being checked.
//
// A browser that leaves must not free its slot, because the service goes on with
// the check, nor hide a wrong password from the throttle.
func (s *server) askPassword(ctx context.Context, request authcheck.Request) (authcheck.Response, error) {
	select {
	case s.signInSlots <- struct{}{}:
		defer func() { <-s.signInSlots }()
	default:
		return authcheck.Response{}, errors.New("too many sign-ins are being checked")
	}
	return s.Auth.Check(context.WithoutCancel(ctx), request)
}

// startSession always creates a new identifier and ends the browser's previous
// session, so nobody can choose an identifier in advance.
func (s *server) startSession(w http.ResponseWriter, r *http.Request, remote string, accepted authcheck.Response) {
	created, evicted, err := s.Sessions.Create(cookieValue(r, sessionCookie), accepted.Username, remote, accepted.Generation)
	if err != nil {
		s.internalError(w, "Create a session", err)
		return
	}
	if evicted != nil {
		s.Log.Warn("Session ended", "account", evicted.Username, "remote", evicted.Remote, "reason", "too many sessions")
	}
	s.Log.Info("Sign-in accepted", "account", created.Username, "remote", remote)
	setCookie(w, sessionCookie, created.ID)
	clearCookie(w, loginCookie)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// signOut does not check the account again: leaving must always work.
func (s *server) signOut(w http.ResponseWriter, r *http.Request) {
	if !readForm(w, r) {
		return
	}
	if current, live := s.Sessions.Get(cookieValue(r, sessionCookie), false); live {
		if !validToken(r, current.CSRF) {
			http.Error(w, "This form is no longer valid. Reload the page.", http.StatusForbidden)
			return
		}
		s.Sessions.Delete(current.ID)
		s.Log.Info("Signed out", "account", current.Username, "remote", current.Remote)
	}
	clearCookie(w, sessionCookie)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
