package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const bindings = "/var/lib/helium-registry"

type assignment struct {
	Vanilla bool   `json:"vanilla,omitempty"`
	ID      string `json:"id"`
	Slot    string `json:"slot"`
	build
	Runtime   string           `json:"runtime,omitempty"`
	Ports     []netip.AddrPort `json:"ports,omitempty"`
	Suspended bool             `json:"suspended"`
}
type managed struct {
	profiles map[string]*runtimeProfile
	mu       sync.RWMutex
	slots    Registry
	active   Registry
	assigned map[string]assignment
}

func (m *managed) attach(a assignment) error {
	slot := m.slots[a.Slot]
	if !uuid.MatchString(a.ID) || slot == nil || (a.Runtime != "" && m.profiles[a.Runtime] == nil) {
		return errors.New("unavailable fixture profile or unsupported limits")
	}
	var err error
	a.build, err = a.build.normalize(slot.Profile)
	if err != nil {
		return err
	}
	for _, existing := range m.assigned {
		if existing.Slot == a.Slot {
			return errors.New("duplicate slot")
		}
	}
	p := slot.Profile
	p.ID = a.ID
	p.MemoryMiB = a.Memory
	p.CPUPercent = a.CPU
	m.active[a.ID] = &Server{Profile: p, uid: slot.uid, gid: slot.gid, managed: true, vanilla: a.Vanilla, suspended: a.Suspended}
	m.active[a.ID].assign(a)
	m.active[a.ID].runtime = m.profiles[a.Runtime]
	m.assigned[a.ID] = a
	return nil
}

// ManagedHandler enables registration only when a separate administrator pool is installed.
func ManagedHandler(static Registry) (http.Handler, error) {
	mux := http.NewServeMux()
	mux.Handle("/", static.Handler())
	f, err := os.Open("/etc/helium-agent/pool.json")
	if errors.Is(err, os.ErrNotExist) {
		return mux, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	pool, err := Load(f)
	if err != nil {
		return nil, err
	}
	for _, p := range pool {
		u, err := user.Lookup(p.User)
		if err != nil {
			return nil, err
		}
		groups, err := u.GroupIds()
		if err != nil {
			return nil, err
		}
		// Pool accounts must have their own primary group and no control-plane privileges.
		group, err := user.LookupGroupId(u.Gid)
		if err != nil || group.Name != p.User || len(groups) != 1 || p.User == "helium-node" {
			return nil, fmt.Errorf("pool account %s must have a private group and no supplementary groups", p.User)
		}

		for _, s := range static {
			if p.uid == s.uid {
				return nil, errors.New("pool and static accounts overlap")
			}
		}
	}
	profiles, err := loadRuntimes()
	if err != nil {
		return nil, err
	}
	m := &managed{profiles: profiles, slots: pool, active: Registry{}, assigned: map[string]assignment{}}
	paths, err := os.ReadDir(bindings)
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		if !strings.HasSuffix(path.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(bindings, path.Name()))
		if err != nil {
			return nil, err
		}
		var a assignment
		if err = json.Unmarshal(b, &a); err != nil {
			return nil, err
		}
		if path.Name() != a.ID+".json" || static[a.ID] != nil {
			return nil, errors.New("invalid persisted assignment")
		}
		if err = m.attach(a); err != nil {
			return nil, err
		}
	}
	for _, s := range m.active {
		a := m.assigned[s.ID]
		if e := s.ensureNetwork(context.Background(), a.Ports); e != nil {
			return nil, e
		}
		if a.Disk > 0 {
			if e := s.quota(context.Background(), a.Disk); e != nil {
				return nil, e
			}
		}
		if e := s.recoverBackup(); e != nil {
			return nil, e
		}
	}
	inner := http.NewServeMux()
	m.backupRoutes(inner)
	inner.HandleFunc("PUT /credentials", rotateCredentials)
	inner.Handle("/", m.active.Handler())
	inner.HandleFunc("GET /profiles", func(w http.ResponseWriter, r *http.Request) {
		labels := map[string]string{}
		for name, p := range profiles {
			labels[name] = p.Startup
		}
		json.NewEncoder(w).Encode(labels)
	})
	inner.HandleFunc("/servers/{id}/install", func(w http.ResponseWriter, r *http.Request) {
		s := m.active[r.PathValue("id")]
		if s == nil || !s.vanilla {
			http.NotFound(w, r)
			return
		}
		s.handleInstall(w, r)
	})
	inner.HandleFunc("GET /servers/{id}/install-logs", func(w http.ResponseWriter, r *http.Request) {
		s := m.active[r.PathValue("id")]
		if s == nil {
			http.NotFound(w, r)
			return
		}
		f, e := os.Open(s.installPath(".install-log"))
		if e != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		b, e := io.ReadAll(io.LimitReader(f, 1<<20))
		if e != nil {
			http.Error(w, "log unavailable", 500)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"data": string(b)})
	})
	inner.HandleFunc("/servers/{id}/files/{op}", func(w http.ResponseWriter, r *http.Request) {
		s := m.active[r.PathValue("id")]
		if s == nil {
			http.NotFound(w, r)
			return
		}
		s.fileOperation(r.Context(), w, r)
	})
	inner.HandleFunc("GET /servers", func(w http.ResponseWriter, r *http.Request) {
		ids := []string{}
		for id := range m.active {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		json.NewEncoder(w).Encode(ids)
	})
	register := func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var request struct {
			Vanilla bool
			build
			Runtime   string
			Mappings  map[string][]int
			Suspended bool
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
		dec.DisallowUnknownFields()
		if !uuid.MatchString(id) || static[id] != nil || dec.Decode(&request) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid registration", 400)
			return
		}
		old, exists := m.assigned[id]
		if r.Method == http.MethodPut && !exists {
			http.NotFound(w, r)
			return
		}
		ports, e := allocations(request.Mappings)
		if e != nil {
			http.Error(w, e.Error(), 422)
			return
		}
		for uid, other := range m.assigned {
			if uid == id {
				continue
			}
			for _, a := range ports {
				for _, b := range other.Ports {
					if collide(a, b) {
						http.Error(w, "allocation already in use", 409)
						return
					}
				}
			}
		}
		a := assignment{ID: id, build: request.build, Vanilla: request.Vanilla, Runtime: request.Runtime, Suspended: request.Suspended, Ports: ports}
		if exists {
			if old.Vanilla != a.Vanilla || old.Runtime != a.Runtime {
				http.Error(w, "runtime changes require reprovisioning", 409)
				return
			}
			a.Slot = old.Slot
			a.build, e = a.build.normalize(pool[a.Slot].Profile)
			if e != nil {
				http.Error(w, e.Error(), 422)
				return
			}
			s := m.active[id]
			if a.Suspended || ((len(old.Ports) == 0) != (len(ports) == 0) && !slices.Equal(old.Ports, ports)) {
				if e = s.Action(r.Context(), "stop", ""); e != nil {
					http.Error(w, "stop failed", 409)
					return
				}
			}
			if e = s.reconcile(r.Context(), old, a); e != nil {
				http.Error(w, e.Error(), 409)
				return
			}
			if e = save(a); e != nil {
				s.reconcile(r.Context(), a, old)
				http.Error(w, "persist failed", 500)
				return
			}
			s.assign(a)
			m.assigned[id] = a
			w.WriteHeader(204)
			return
		}
		for slot := range pool {
			a.Slot = slot
			if m.attach(a) == nil {
				break
			}
		}
		if m.active[id] == nil {
			http.Error(w, "no matching free fixture account", 409)
			return
		}
		a = m.assigned[id]
		if err := m.active[id].reconcile(r.Context(), assignment{}, a); err != nil {
			delete(m.active, id)
			delete(m.assigned, id)
			http.Error(w, err.Error(), 409)
			return
		}
		if err := save(a); err != nil {
			m.active[id].reconcile(r.Context(), a, assignment{})
			delete(m.active, id)
			delete(m.assigned, id)
			http.Error(w, "persisting assignment failed", 500)
			return
		}
		w.WriteHeader(201)
	}
	inner.HandleFunc("POST /servers/{id}", register)
	inner.HandleFunc("PUT /servers/{id}", register)
	inner.HandleFunc("DELETE /servers/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		s := m.active[id]
		if s == nil {
			w.WriteHeader(204)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		if err := s.Action(ctx, "stop", ""); err != nil {
			http.Error(w, "stop failed", 409)
			return
		}
		if s.vanilla {
			j, err := s.observeInstall(ctx)
			if err != nil || j.State == "running" {
				http.Error(w, "installation active", 409)
				return
			}
			if j.Attempt != "" {
				command(ctx, "/usr/bin/systemctl", "stop", s.installUnit())
				command(ctx, "/usr/bin/systemctl", "reset-failed", s.installUnit())
			}
			for _, ext := range []string{".install", ".install-log", ".script", ".install.tmp"} {
				if err := os.Remove(s.installPath(ext)); err != nil && !errors.Is(err, os.ErrNotExist) {
					http.Error(w, "installer cleanup failed", 500)
					return
				}
			}
		}
		if err := os.RemoveAll(filepath.Join("/var/lib/helium-data", id)); err != nil {
			http.Error(w, "data cleanup failed", 500)
			return
		}
		if err := os.Remove(s.fifo()); err != nil && !errors.Is(err, os.ErrNotExist) {
			http.Error(w, "stdin cleanup failed", 500)
			return
		}
		if e := s.reconcile(ctx, m.assigned[id], assignment{}); e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		if r.URL.Query().Get("keep_backups") != "1" {
			if e := os.RemoveAll(archiveDir(id)); e != nil {
				http.Error(w, "backup cleanup failed", 500)
				return
			}
		}
		if e := os.Remove(jobPath(id)); e != nil && !errors.Is(e, os.ErrNotExist) {
			http.Error(w, "job cleanup failed", 500)
			return
		}
		if err := os.Remove(filepath.Join(bindings, id+".json")); err != nil {
			http.Error(w, "assignment cleanup failed", 500)
			return
		}
		delete(m.active, id)
		delete(m.assigned, id)
		w.WriteHeader(204)
	})
	inner.HandleFunc("GET /servers/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		s := m.active[r.PathValue("id")]
		if s == nil {
			http.NotFound(w, r)
			return
		}
		args := []string{"--quiet", "--no-pager", "-o", "json", "--output-fields=MESSAGE", "_SYSTEMD_UNIT=" + s.unit()}
		if cursor := r.URL.Query().Get("after"); cursor != "" {
			if len(cursor) > 512 {
				http.Error(w, "invalid cursor", 400)
				return
			}
			args = append(args, "-n", "+100", "--after-cursor="+cursor)
		} else {
			args = append(args, "-n", "100")
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		out, err := command(ctx, "/usr/bin/journalctl", args...)
		if err != nil {
			http.Error(w, "journal unavailable", 503)
			return
		}
		fmt.Fprint(w, out)
	})
	mux.Handle("/managed/", http.StripPrefix("/managed", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := inner.Handler(r)
		switch pattern {
		case "PUT /credentials", "DELETE /servers/{id}", "POST /servers/{id}", "PUT /servers/{id}":
			m.mu.Lock()
			defer m.mu.Unlock()
		default:
			m.mu.RLock()
			defer m.mu.RUnlock()
		}
		var id string
		// Path values become available only after ServeHTTP dispatches.
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) >= 2 {
			id = parts[1]
		}
		if s := m.active[id]; s != nil && !(r.Method == "POST" && (pattern == "POST /servers/{id}/backup" || pattern == "POST /servers/{id}/backup/{bid}/restore")) && pattern != "GET /servers/{id}/backup-job" && pattern != "GET /servers" && !(r.Method == "GET" && (len(parts) == 2 || (len(parts) == 3 && parts[2] == "logs"))) {
			if !s.activity.TryRLock() {
				http.Error(w, "server backup operation active", 409)
				return
			}
			defer s.activity.RUnlock()
		}
		inner.ServeHTTP(w, r)
	})))
	return mux, nil
}

func save(a assignment) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	p := filepath.Join(bindings, a.ID+".json")
	if err = os.WriteFile(p+".tmp", b, 0600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}
