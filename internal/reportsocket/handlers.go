package reportsocket

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/fdefilippo/resman/internal/reportapi"
)

// handler serves one opened socket. History requests end with lifetime.
func (s *Server) handler(lifetime context.Context) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(reportapi.PathAccessPolicy, s.live(s.handleAccessPolicy))
	mux.HandleFunc(reportapi.PathListener, s.live(s.handleListener))
	mux.HandleFunc(reportapi.PathStatus, s.live(s.handleStatus))
	mux.HandleFunc(reportapi.PathCurrentUsers, s.live(s.handleCurrentUsers))
	s.registerHistory(mux, lifetime)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		defer s.requests.Add(-1)
		w.Header().Set(reportapi.ProtocolHeader, strconv.Itoa(reportapi.ProtocolVersion))
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "the report socket is read-only", http.StatusMethodNotAllowed)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// live bounds a handler that reads in-memory state.
func (s *Server) live(handle http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), s.timeouts.io)
		defer cancel()
		handle(w, r.WithContext(ctx))
	}
}

func (s *Server) accessPolicy() reportapi.AccessPolicy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.policy
}

func (s *Server) handleAccessPolicy(w http.ResponseWriter, r *http.Request) {
	if !peerIsRoot(r.Context()) {
		http.Error(w, "the access policy is reserved to UID 0", http.StatusForbidden)
		return
	}
	s.respond(w, r, s.accessPolicy(), nil)
}

func (s *Server) handleListener(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	listener := s.listener
	s.mu.RUnlock()
	s.respond(w, r, listener, nil)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.options.Source.Status(r.Context())
	status.PolicyGeneration = s.accessPolicy().Generation
	s.respond(w, r, status, err)
}

func (s *Server) handleCurrentUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.options.Source.CurrentUsers(r.Context())
	if users == nil {
		users = []reportapi.CurrentUser{}
	}
	s.respond(w, r, users, err)
}

var errOversized = fmt.Errorf("the response exceeds %d bytes", reportapi.MaxResponseBytes)

func encode(value any) ([]byte, error) {
	body, err := json.Marshal(value)
	if err == nil && len(body) > reportapi.MaxResponseBytes {
		return nil, errOversized
	}
	return body, err
}

// respond sends one bounded JSON value. A failure is logged with its cause and
// answered without it.
func (s *Server) respond(w http.ResponseWriter, r *http.Request, value any, err error) {
	var body []byte
	if err == nil {
		body, err = encode(value)
	}
	if err != nil {
		s.options.Logger.Error("Report request failed", "path", r.URL.Path, "error", err)
		http.Error(w, "the report request failed", http.StatusInternalServerError)
		return
	}
	s.send(w, r, body)
}

func (s *Server) send(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if _, err := w.Write(body); err != nil {
		s.options.Logger.Warn("Report response was not delivered", "path", r.URL.Path, "error", err)
	}
}
