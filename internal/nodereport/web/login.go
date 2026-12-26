package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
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

type loginView struct{ Message, CSRF string }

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
func (s *server) renderLogin(w http.ResponseWriter, r *http.Request, code int, message string) {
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
	s.render(w, code, "login.html", loginView{Message: message, CSRF: token})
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
	log := s.Log.With("account", loggedName(username), "remote", remote)

	if wait := s.Throttle.Delay(username, remote); wait > 0 {
		seconds := int64((wait + time.Second - 1) / time.Second)
		log.Warn("Sign-in throttled", "wait", wait)
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		s.renderLogin(w, r, http.StatusTooManyRequests,
			fmt.Sprintf("Too many sign-ins have failed. Wait %d seconds, then try again.", seconds))
		return
	}
	response, err := s.askPassword(r.Context(), authcheck.Request{
		Operation: authcheck.OperationLogin, Username: username, Password: r.PostForm.Get("password"), RemoteAddress: remote,
	})
	switch {
	case err == nil && response.Outcome == authcheck.OutcomeAccepted:
		s.Throttle.Succeeded(username, remote)
		s.startSession(w, r, remote, response)
	case err == nil && response.Outcome == authcheck.OutcomeRefused:
		s.Throttle.Failed(username, remote)
		log.Warn("Sign-in refused")
		s.renderLogin(w, r, http.StatusUnauthorized, messageRefused)
	default:
		log.Error("Sign-in unavailable", "error", err)
		s.renderLogin(w, r, http.StatusServiceUnavailable, messageUnavailable)
	}
}

// askPassword checks a sign-in unless too many others are being checked. The slots
// also bound how many guesses can start before the first failure is counted.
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
	created, err := s.Sessions.Create(accepted.Username, remote, accepted.Generation)
	if err != nil {
		s.internalError(w, "Create a session", err)
		return
	}
	s.Sessions.Delete(cookieValue(r, sessionCookie))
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

const unloggedName = "(not logged)"

// accountName is the common syntax of local accounts, with dots and a domain for
// directory ones. It leaves out capital letters and most symbols on purpose.
var accountName = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}\$?(@[a-z0-9.-]{1,64})?$`)

// loggedName returns a typed name for the log. The name can be a password typed in
// the wrong field, so anything that does not look like an account is left out.
func loggedName(typed string) string {
	if !accountName.MatchString(typed) {
		return unloggedName
	}
	return typed
}
