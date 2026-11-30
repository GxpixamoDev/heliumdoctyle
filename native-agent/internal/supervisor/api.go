package supervisor

import (
	"context"
	"encoding/json"
	"helium.local/native-agent/internal/egg"
	"io"
	"net/http"
	"strconv"
	"time"
)

func (r Registry) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /servers/{id}", func(w http.ResponseWriter, req *http.Request) {
		s := r[req.PathValue("id")]
		if s == nil {
			http.NotFound(w, req)
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
		defer cancel()
		st, err := s.Status(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("POST /servers/{id}/{action}", func(w http.ResponseWriter, req *http.Request) {
		s := r[req.PathValue("id")]
		if s == nil {
			http.NotFound(w, req)
			return
		}
		action := req.PathValue("action")
		var line string
		body := http.MaxBytesReader(w, req.Body, 32768)
		if s.runtime != nil && (action == "start" || action == "restart") {
			s.installMu.Lock()
			defer s.installMu.Unlock()
			var l struct {
				Environment map[string]any
				Port        int
			}
			d := json.NewDecoder(body)
			d.DisallowUnknownFields()
			if d.Decode(&l) != nil || d.Decode(new(any)) != io.EOF || l.Port < 1 || l.Port > 65535 {
				http.Error(w, "invalid runtime launch", 400)
				return
			}
			permitted := false
			for _, p := range s.ports {
				if int(p.Port()) == l.Port {
					permitted = true
				}
			}
			if !permitted {
				http.Error(w, "unassigned port", 409)
				return
			}
			argv, e := s.runtime.resolve(l.Environment, l.Port)
			if e != nil {
				http.Error(w, e.Error(), 422)
				return
			}
			s.mu.Lock()
			s.Argv = argv
			s.mu.Unlock()
			body = http.NoBody
		}
		if s.vanilla && (action == "start" || action == "restart") {
			s.installMu.Lock()
			defer s.installMu.Unlock()
			var launch egg.Launch
			decoder := json.NewDecoder(body)
			decoder.DisallowUnknownFields()
			if decoder.Decode(&launch) != nil || decoder.Decode(new(any)) != io.EOF || !launch.Valid() {
				http.Error(w, "invalid launch variables", 400)
				return
			}
			j, e := s.observeInstall(req.Context())
			if e != nil || j.State != "succeeded" {
				http.Error(w, "installation incomplete", 409)
				return
			}
			s.mu.Lock()
			s.Argv = []string{"vanilla-java21", launch.Jar, strconv.Itoa(launch.Port)}
			s.mu.Unlock()
			body = http.NoBody
		}
		switch action {
		case "console":
			d := json.NewDecoder(body)
			d.DisallowUnknownFields()
			var input struct {
				Line string `json:"line"`
			}
			if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF || !validLine(input.Line) {
				http.Error(w, "invalid console input", 400)
				return
			}
			line = input.Line
		case "start", "stop", "restart", "kill":
			b, err := io.ReadAll(body)
			if err != nil || len(b) != 0 {
				http.Error(w, "unexpected body", 400)
				return
			}
		default:
			http.NotFound(w, req)
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 30*time.Second)
		defer cancel()
		if err := s.Action(ctx, action, line); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}
