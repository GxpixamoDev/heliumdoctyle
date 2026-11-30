// Package node implements the Pelican control protocol for supported native runtimes.
package node

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"helium.local/native-agent/internal/egg"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const Version = "0.7.0"

const image = "helium/java-fixture:1"

var uuid = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

type Config struct {
	Listen, Panel, Issuer, Audience, TokenID, Token, Cert, Key string
	LocalTest, BehindProxy                                     bool
}
type sample struct {
	when    time.Time
	cpu     uint64
	pid     string
	percent float64
}
type Node struct {
	Reload        chan struct{}
	cfg           Config
	local, panel  *http.Client
	connections   chan struct{}
	boot          int64
	mu            sync.Mutex
	samples       map[string]sample
	usedTransfers map[string]int64
	denied        map[string]int64
	lifecycle     sync.Mutex
}
type obj = map[string]any

func New(c Config) (*Node, error) {
	if c.Listen == "" || c.TokenID == "" || len(c.Token) < 32 {
		return nil, errors.New("missing listener or node credentials")
	}
	for _, s := range []string{c.Panel, c.Issuer, c.Audience} {
		u, e := url.Parse(s)
		if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(c.LocalTest && u.Scheme == "http")) {
			return nil, errors.New("invalid node or panel URL")
		}
	}
	if c.BehindProxy {
		host, _, err := net.SplitHostPort(c.Listen)
		if err != nil || !net.ParseIP(host).IsLoopback() || c.LocalTest {
			return nil, errors.New("TLS proxy requires a loopback listener and public HTTPS URLs")
		}
	}
	if !c.LocalTest && !c.BehindProxy && (c.Cert == "" || c.Key == "") {
		return nil, errors.New("TLS certificate and key required")
	}
	localTransport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/run/helium-agent/control.sock")
	}}
	return &Node{
		Reload: make(chan struct{}, 1), cfg: c, usedTransfers: make(map[string]int64), connections: make(chan struct{}, 128), boot: time.Now().Unix(),
		samples: make(map[string]sample), denied: make(map[string]int64),
		local: &http.Client{Timeout: 25 * time.Second, Transport: localTransport},
		panel: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

type failure struct {
	code int
	msg  string
}

func (f failure) Error() string { return f.msg }
func call(ctx context.Context, c *http.Client, method, path, token string, body, out any) error {
	var buf bytes.Buffer
	if body != nil {
		if e := json.NewEncoder(&buf).Encode(body); e != nil {
			return e
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, path, &buf)
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, e := c.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return failure{resp.StatusCode, "upstream returned " + resp.Status}
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
	}
	return nil
}
func (n *Node) control(ctx context.Context, method, path string, body, out any) error {
	return call(ctx, n.local, method, "http://local/managed/servers"+path, "", body, out)
}
func (n *Node) remote(ctx context.Context, method, id, suffix string, body, out any) error {
	return call(ctx, n.panel, method, n.cfg.Panel+"/api/remote/servers/"+id+suffix, n.cfg.TokenID+"."+n.cfg.Token, body, out)
}

type settings struct {
	Settings struct {
		ID          string `json:"uuid"`
		Suspended   bool
		Skip        bool `json:"skip_egg_scripts"`
		Environment map[string]any
		Allocations struct {
			Default  struct{ Port int }
			Mappings map[string][]int
		}
		Invocation string
		Container  struct{ Image string }
		Build      struct {
			Swap    int    `json:"swap"`
			Disk    int    `json:"disk_space"`
			IO      int    `json:"io_weight"`
			Threads string `json:"threads"`
			Memory  int    `json:"memory_limit"`
			CPU     int    `json:"cpu_limit"`
		}
		Egg struct {
			Denylist []string `json:"file_denylist"`
		}
		Mounts []json.RawMessage
	}
}

func (n *Node) desired(ctx context.Context, id string) (settings, error) {
	var d settings
	e := n.remote(ctx, "GET", id, "", nil, &d)
	if e == nil {
		v := d.Settings
		fixture := v.Container.Image == image && v.Invocation == "java Fixture" && v.Skip
		vanilla := v.Container.Image == egg.Image && v.Invocation == egg.Startup && !v.Skip
		custom := false
		if !fixture && !vanilla {
			var profiles map[string]string
			if err := call(ctx, n.local, "GET", "http://local/managed/profiles", "", nil, &profiles); err != nil {
				return d, err
			}
			startup, ok := profiles[v.Container.Image]
			custom = ok && startup == v.Invocation
			if custom && !v.Skip {
				var script egg.Script
				if err := n.remote(ctx, "GET", id, "/install", nil, &script); err != nil {
					return d, err
				}
				custom = strings.TrimSpace(script.Script) == ""
			}
		}
		if v.ID != id || len(v.Mounts) != 0 || (!fixture && !vanilla && !custom) {
			return d, failure{422, "unsupported native runtime, startup, installation mode or mounts"}
		}
	}
	return d, e
}
func decode(r *http.Request, out any) error {
	d := json.NewDecoder(io.LimitReader(r.Body, 32769))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil || d.Decode(new(any)) != io.EOF {
		return failure{400, "invalid request body"}
	}
	return nil
}
func (n *Node) action(ctx context.Context, id, action, line string) error {
	if action != "start" && action != "stop" && action != "restart" && action != "kill" && action != "console" {
		return failure{422, "unsupported action"}
	}
	d, e := n.desired(ctx, id)
	if e != nil {
		return e
	}
	if d.Settings.Suspended {
		return failure{409, "server is suspended"}
	}
	if action == "start" || action == "restart" {
		if e := n.control(ctx, "PUT", "/"+id, d.registration(), nil); e != nil {
			return e
		}
	}
	var body any
	if d.Settings.Container.Image == egg.Image && (action == "start" || action == "restart") {
		body = d.launch()
	}
	if d.Settings.Container.Image != image && d.Settings.Container.Image != egg.Image && (action == "start" || action == "restart") {
		body = obj{"environment": d.Settings.Environment, "port": d.Settings.Allocations.Default.Port}
	}
	if action == "console" {
		body = obj{"line": line}
	}
	return n.control(ctx, "POST", "/"+id+"/"+action, body, nil)
}
func numeric(v string) uint64 {
	i, _ := strconv.ParseUint(v, 10, 64)
	if i == ^uint64(0) {
		return 0
	}
	return i
}
func (n *Node) details(ctx context.Context, id string) (obj, error) {
	var raw map[string]string
	if e := n.control(ctx, "GET", "/"+id, nil, &raw); e != nil {
		return nil, e
	}
	state := map[string]string{"active": "running", "activating": "starting", "deactivating": "stopping"}[raw["ActiveState"]]
	if state == "" {
		state = "offline"
	}
	now := time.Now()
	cpu := numeric(raw["CPUUsageNSec"])
	n.mu.Lock()
	prev := n.samples[id]
	if prev.when.IsZero() || prev.pid != raw["MainPID"] || now.Sub(prev.when) >= 500*time.Millisecond {
		percent := float64(0)
		if prev.pid == raw["MainPID"] && cpu >= prev.cpu && !prev.when.IsZero() {
			percent = 100 * float64(cpu-prev.cpu) / float64(now.Sub(prev.when))
		}
		prev = sample{now, cpu, raw["MainPID"], percent}
		n.samples[id] = prev
	}
	n.mu.Unlock()
	uptime := uint64(0)
	if raw["MainPID"] != "0" {
		b, _ := os.ReadFile("/proc/uptime")
		var up float64
		fmt.Sscan(string(b), &up)
		started := numeric(raw["ActiveEnterTimestampMonotonic"]) / 1000
		if ms := uint64(up * 1000); started != 0 && ms > started {
			uptime = ms - started
		}
	}
	return obj{
		"configuration": obj{"uuid": id},
		"state":         state,
		"is_suspended":  raw["Suspended"] == "true",
		"utilization": obj{
			"state":              state,
			"memory_bytes":       numeric(raw["MemoryCurrent"]),
			"memory_limit_bytes": numeric(raw["MemoryMax"]),
			"cpu_absolute":       prev.percent,
			"disk_bytes":         numeric(raw["DiskBytes"]),
			"network":            obj{"rx_bytes": numeric(raw["IPIngressBytes"]), "tx_bytes": numeric(raw["IPEgressBytes"])},
			"disk_io":            obj{"read_bytes": numeric(raw["IOReadBytes"]), "write_bytes": numeric(raw["IOWriteBytes"])},
			"uptime":             uptime,
		},
	}, nil
}
func (n *Node) Monitor(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			var ids []string
			if n.control(ctx, "GET", "", nil, &ids) != nil {
				continue
			}
			for _, id := range ids {
				n.reportInstall(ctx, id)
				n.reportBackup(ctx, id)
			}
		}
	}
}

type reloadReply struct{}

type endpoint func(*http.Request) (any, error)

func (n *Node) Handler() http.Handler {
	mux := http.NewServeMux()
	route := func(pattern string, h endpoint) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("User-Agent", "Helium Native/"+Version+" (id:"+n.cfg.TokenID+")")
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+n.cfg.Token)) != 1 {
				http.Error(w, "unauthorized", 401)
				return
			}
			if id := r.PathValue("id"); id != "" && !uuid.MatchString(id) {
				http.NotFound(w, r)
				return
			}
			limit := int64(32768)
			if pattern == "POST /api/servers/{id}/backup" {
				limit = 2 << 20
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			out, e := h(r)
			w.Header().Set("Content-Type", "application/json")
			if e != nil {
				status := 502
				var f failure
				if errors.As(e, &f) {
					status = f.code
				}
				log.Printf("%s %s: %v", r.Method, r.URL.Path, e)
				w.WriteHeader(status)
				json.NewEncoder(w).Encode(obj{"error": http.StatusText(status)})
				return
			}
			if _, ok := out.(reloadReply); ok {
				w.WriteHeader(204)
				http.NewResponseController(w).Flush()
				select {
				case n.Reload <- struct{}{}:
				default:
				}
				return
			}
			if out == nil {
				w.WriteHeader(204)
				return
			}
			json.NewEncoder(w).Encode(out)
		})
	}
	n.backupRoutes(mux, route)
	route("POST /api/update", func(r *http.Request) (any, error) {
		var next Config
		if e := decode(r, &next); e != nil {
			return nil, e
		}
		if next.Audience != n.cfg.Audience || next.Issuer != n.cfg.Issuer {
			return nil, failure{409, "apply changed public addresses on the node"}
		}
		if next.TokenID == n.cfg.TokenID && next.Token == n.cfg.Token {
			return nil, nil
		}
		if e := call(r.Context(), n.local, "PUT", "http://local/managed/credentials", "", obj{"PreviousID": n.cfg.TokenID, "TokenID": next.TokenID, "Token": next.Token}, nil); e != nil {
			return nil, e
		}
		return reloadReply{}, nil
	})
	route("GET /api/system", func(r *http.Request) (any, error) {
		b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
		return obj{"architecture": runtime.GOARCH, "os": "linux", "cpu_count": runtime.NumCPU(), "kernel_version": strings.TrimSpace(string(b)), "version": Version}, nil
	})
	route("GET /api/servers", func(r *http.Request) (any, error) {
		var ids []string
		e := n.control(r.Context(), "GET", "", nil, &ids)
		if e != nil {
			return nil, e
		}
		rows := []obj{}
		for _, id := range ids {
			v, e := n.details(r.Context(), id)
			if e != nil {
				return nil, e
			}
			rows = append(rows, v)
		}
		return rows, nil
	})
	route("GET /api/servers/{id}", func(r *http.Request) (any, error) { return n.details(r.Context(), r.PathValue("id")) })
	route("POST /api/servers", n.create)
	route("POST /api/servers/{id}/reinstall", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		d, e := n.desired(r.Context(), id)
		if e != nil {
			return nil, e
		}
		return nil, n.install(r.Context(), id, d, true, false)
	})
	route("GET /api/servers/{id}/install-logs", func(r *http.Request) (any, error) {
		var logs map[string]string
		e := n.control(r.Context(), "GET", "/"+r.PathValue("id")+"/install-logs", nil, &logs)
		return logs, e
	})
	route("DELETE /api/servers/{id}", func(r *http.Request) (any, error) {
		n.lifecycle.Lock()
		defer n.lifecycle.Unlock()
		id := r.PathValue("id")
		suffix := ""
		if r.URL.Query().Get("keep_backups") == "1" {
			suffix = "?keep_backups=1"
		}
		e := n.control(r.Context(), "DELETE", "/"+id+suffix, nil, nil)
		if e == nil {
			n.mu.Lock()
			delete(n.samples, id)
			n.mu.Unlock()
		}
		return nil, e
	})
	route("POST /api/servers/{id}/power", func(r *http.Request) (any, error) {
		var b struct{ Action string }
		if e := decode(r, &b); e != nil {
			return nil, e
		}
		return nil, n.action(r.Context(), r.PathValue("id"), b.Action, "")
	})
	route("POST /api/servers/{id}/commands", func(r *http.Request) (any, error) {
		var b struct{ Commands []string }
		if e := decode(r, &b); e != nil {
			return nil, e
		}
		for _, line := range b.Commands {
			if e := n.action(r.Context(), r.PathValue("id"), "console", line); e != nil {
				return nil, e
			}
		}
		return nil, nil
	})
	route("POST /api/servers/{id}/sync", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		d, e := n.desired(r.Context(), id)
		if e != nil {
			return nil, e
		}
		return nil, n.control(r.Context(), "PUT", "/"+id, d.registration(), nil)
	})
	route("POST /api/deauthorize-user", n.revoke)
	mux.HandleFunc("GET /api/servers/{id}/ws", n.socket)
	mux.HandleFunc("/api/servers/{id}/files/{op}", n.daemonFile)
	mux.HandleFunc("GET /download/file", n.transfer)
	mux.HandleFunc("POST /upload/file", n.transfer)
	mux.HandleFunc("OPTIONS /upload/file", n.transfer)
	return mux
}
func (n *Node) create(r *http.Request) (any, error) {
	var b struct {
		ID    string `json:"uuid"`
		Start bool   `json:"start_on_completion"`
	}
	if e := decode(r, &b); e != nil {
		return nil, e
	}
	if !uuid.MatchString(b.ID) {
		return nil, failure{400, "invalid uuid"}
	}
	n.lifecycle.Lock()
	defer n.lifecycle.Unlock()
	ctx := r.Context()
	d, e := n.desired(ctx, b.ID)
	if e != nil {
		return nil, e
	}
	if e = n.control(ctx, "POST", "/"+b.ID, d.registration(), nil); e != nil {
		return nil, e
	}
	if d.Settings.Container.Image == egg.Image {
		return nil, n.install(ctx, b.ID, d, false, b.Start)
	}
	if e = n.remote(ctx, "POST", b.ID, "/install", obj{"successful": true, "reinstall": false}, nil); e != nil {
		return nil, e
	}
	if b.Start && !d.Settings.Suspended {
		return nil, n.action(ctx, b.ID, "start", "")
	}
	return nil, nil
}

func (d settings) launch() egg.Launch {
	jar, _ := d.Settings.Environment["SERVER_JARFILE"].(string)
	return egg.Launch{Jar: jar, Port: d.Settings.Allocations.Default.Port}
}
func (n *Node) install(ctx context.Context, id string, d settings, reinstall, start bool) error {
	if !d.Settings.Suspended && d.Settings.Container.Image != egg.Image && reinstall {
		// The gateway already checked the preinstalled profile and its installation mode.
		return n.remote(ctx, "POST", id, "/install", obj{"successful": true, "reinstall": true}, nil)
	}
	if d.Settings.Container.Image != egg.Image || d.Settings.Suspended {
		return failure{409, "installation unavailable"}
	}
	var script egg.Script
	if err := n.remote(ctx, "GET", id, "/install", nil, &script); err != nil {
		return err
	}
	version, _ := d.Settings.Environment["VANILLA_VERSION"].(string)
	return n.control(ctx, "POST", "/"+id+"/install", egg.Request{Launch: d.launch(), Version: version, Script: script, Reinstall: reinstall, Start: start}, nil)
}
func (n *Node) reportInstall(ctx context.Context, id string) {
	var j egg.Result
	if n.control(ctx, "GET", "/"+id+"/install", nil, &j) != nil || j.Reported || (j.State != "succeeded" && j.State != "failed") {
		return
	}
	ok := j.State == "succeeded"
	if n.remote(ctx, "POST", id, "/install", obj{"successful": ok, "reinstall": j.Reinstall}, nil) != nil {
		return
	}
	if ok && j.Start {
		if err := n.action(ctx, id, "start", ""); err != nil {
			log.Printf("post-install start %s: %v", id, err)
		}
	}
	n.control(ctx, "PUT", "/"+id+"/install?attempt="+url.QueryEscape(j.Attempt), nil, nil)
}

func (d settings) registration() obj {
	v := d.Settings
	runtime := v.Container.Image
	if runtime == image || runtime == egg.Image {
		runtime = ""
	}
	return obj{"vanilla": v.Container.Image == egg.Image, "runtime": runtime, "memory": v.Build.Memory, "swap": v.Build.Swap, "cpu": v.Build.CPU, "disk": v.Build.Disk, "io": v.Build.IO, "threads": v.Build.Threads, "mappings": v.Allocations.Mappings, "suspended": v.Suspended}
}
