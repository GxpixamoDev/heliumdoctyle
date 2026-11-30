package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/golang-jwt/jwt/v5"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

type claims struct {
	jwt.RegisteredClaims
	User        string   `json:"user_uuid"`
	Server      string   `json:"server_uuid"`
	Permissions []string `json:"permissions"`
	Scope       string
}

func (c claims) allows(p string) bool {
	return slices.Contains(c.Permissions, "*") || slices.Contains(c.Permissions, p)
}
func (n *Node) valid(c *claims) bool {
	if c == nil || c.IssuedAt == nil || c.ExpiresAt == nil || !time.Now().Before(c.ExpiresAt.Time) {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	issued := c.IssuedAt.Unix()
	return issued > n.boot && issued > n.denied[c.User] && issued > n.denied[c.User+"/"+c.Server]
}
func (n *Node) authenticate(raw, id string) (*claims, error) {
	c := new(claims)
	_, e := jwt.ParseWithClaims(raw, c, func(t *jwt.Token) (any, error) { return []byte(n.cfg.Token), nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(n.cfg.Issuer), jwt.WithAudience(n.cfg.Audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if e != nil || c.Server != id || !uuid.MatchString(c.User) || !slices.Contains(strings.Fields(c.Scope), "websocket") || !c.allows("websocket.connect") || !n.valid(c) {
		return nil, errors.New("invalid websocket credentials")
	}
	return c, nil
}
func (n *Node) revoke(r *http.Request) (any, error) {
	var b struct {
		User    string
		Servers []string
	}
	if e := decode(r, &b); e != nil {
		return nil, e
	}
	if !uuid.MatchString(b.User) {
		return nil, failure{400, "invalid user"}
	}
	for _, id := range b.Servers {
		if !uuid.MatchString(id) {
			return nil, failure{400, "invalid server"}
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now().Unix()
	for k, t := range n.denied {
		if now-t > 3600 {
			delete(n.denied, k)
		}
	}
	if len(b.Servers) == 0 {
		n.denied[b.User] = now
	}
	for _, id := range b.Servers {
		n.denied[b.User+"/"+id] = now
	}
	return nil, nil
}

type frame struct {
	Event string   `json:"event"`
	Args  []string `json:"args"`
}

func (n *Node) logs(ctx context.Context, id, cursor string) ([]string, string, error) {
	req, e := http.NewRequestWithContext(ctx, "GET", "http://local/managed/servers/"+id+"/logs?after="+url.QueryEscape(cursor), nil)
	if e != nil {
		return nil, cursor, e
	}
	resp, e := n.local.Do(req)
	if e != nil {
		return nil, cursor, e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, cursor, errors.New("journal unavailable")
	}
	var lines []string
	scan := bufio.NewScanner(resp.Body)
	for scan.Scan() {
		var row struct {
			Cursor  string `json:"__CURSOR"`
			Message string `json:"MESSAGE"`
		}
		if e := json.Unmarshal(scan.Bytes(), &row); e != nil {
			return nil, cursor, e
		}
		cursor = row.Cursor
		lines = append(lines, row.Message)
	}
	return lines, cursor, scan.Err()
}
func (n *Node) socket(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	// Compare the complete browser origin, including scheme and port, before upgrading.
	if origin := r.Header.Get("Origin"); origin != "" && origin != n.cfg.Issuer {
		http.Error(w, "forbidden origin", 403)
		return
	}
	select {
	case n.connections <- struct{}{}:
		defer func() { <-n.connections }()
	default:
		http.Error(w, "connection limit", 429)
		return
	}
	conn, e := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if e != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(8192)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	send := func(event string, args ...string) error {
		t, c := context.WithTimeout(ctx, 3*time.Second)
		defer c()
		return wsjson.Write(t, conn, frame{event, args})
	}
	incoming := make(chan frame)
	go func() {
		defer close(incoming)
		for {
			var f frame
			if wsjson.Read(ctx, conn, &f) != nil {
				return
			}
			select {
			case incoming <- f:
			case <-ctx.Done():
				return
			}
		}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	deadline := time.Now().Add(8 * time.Second)
	var c *claims
	var last, cursor string
	var logs, refresh bool
	for {
		select {
		case <-ctx.Done():
			return
		case f, ok := <-incoming:
			if !ok {
				return
			}
			arg := ""
			if len(f.Args) == 1 {
				arg = f.Args[0]
			}
			if f.Event == "auth" {
				next, e := n.authenticate(arg, id)
				if e != nil || (c != nil && c.User != next.User) {
					send("jwt error", "invalid token")
					return
				}
				c = next
				refresh = false
				if send("auth success") != nil {
					return
				}
				continue
			}
			if !n.valid(c) {
				return
			}
			switch f.Event {
			case "send logs":
				logs = true
			case "send stats":
				last = ""
			case "send command", "set state":
				action, perm := "console", "control.console"
				if f.Event == "set state" {
					action = arg
					perm = "control." + arg
					if arg == "kill" {
						perm = "control.stop"
					}
					if !slices.Contains([]string{"start", "stop", "restart", "kill"}, arg) {
						send("daemon error", "unsupported power action")
						continue
					}
				}
				if !c.allows(perm) {
					send("daemon error", "permission denied")
					continue
				}
				if e := n.action(ctx, id, action, arg); e != nil {
					send("daemon error", "server rejected the action")
				}
			}
		case <-ticker.C:
			if c == nil {
				if time.Now().After(deadline) {
					return
				}
				continue
			}
			if !n.valid(c) {
				send("token expired")
				return
			}
			if !refresh && time.Until(c.ExpiresAt.Time) < time.Minute {
				if send("token expiring") != nil {
					return
				}
				refresh = true
			}
			info, e := n.details(ctx, id)
			if e != nil {
				return
			}
			state := info["state"].(string)
			if state != last {
				if send("status", state) != nil {
					return
				}
				last = state
			}
			data, _ := json.Marshal(info["utilization"])
			if send("stats", string(data)) != nil {
				return
			}
			if logs {
				lines, next, e := n.logs(ctx, id, cursor)
				if e != nil {
					return
				}
				cursor = next
				for _, line := range lines {
					if !n.valid(c) || send("console output", line) != nil {
						return
					}
				}
			}
		}
	}
}
