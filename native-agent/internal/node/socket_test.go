package node

import (
	"github.com/golang-jwt/jwt/v5"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPelicanTokenBoundaries(t *testing.T) {
	const id = "00000000-1111-4222-8333-444444444444"
	n, e := New(Config{Listen: "localhost:8081", Issuer: "http://panel.test", Panel: "http://panel.test", Audience: "http://node.test", TokenID: "test", Token: strings.Repeat("a", 64), LocalTest: true})
	if e != nil {
		t.Fatal(e)
	}
	n.boot -= 60
	now := time.Now()
	valid := claims{RegisteredClaims: jwt.RegisteredClaims{Issuer: n.cfg.Issuer, Audience: jwt.ClaimStrings{n.cfg.Audience}, IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute))}, User: id, Server: id, Scope: "websocket", Permissions: []string{"websocket.connect"}}
	sign := func(c claims) string {
		v, e := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString([]byte(n.cfg.Token))
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	c, e := n.authenticate(sign(valid), id)
	if e != nil || c.allows("control.start") {
		t.Fatal("viewer permissions")
	}
	for name, mutate := range map[string]func(*claims){
		"wrong issuer":       func(c *claims) { c.Issuer = "invalid" },
		"wrong audience":     func(c *claims) { c.Audience = []string{"elsewhere"} },
		"wrong server":       func(c *claims) { c.Server = "another" },
		"wrong scope":        func(c *claims) { c.Scope = "file-upload" },
		"expired":            func(c *claims) { c.ExpiresAt = jwt.NewNumericDate(now.Add(-time.Minute)) },
		"missing user":       func(c *claims) { c.User = "" },
		"missing permission": func(c *claims) { c.Permissions = nil },
	} {
		t.Run(name, func(t *testing.T) {
			bad := valid
			mutate(&bad)
			if _, e := n.authenticate(sign(bad), id); e == nil {
				t.Fatal("accepted invalid token")
			}
		})
	}
	_, e = n.revoke(httptest.NewRequest("POST", "/", strings.NewReader(`{"user":"`+id+`","servers":["`+id+`"]}`)))
	if e != nil || n.valid(c) {
		t.Fatal("revocation failed")
	}
}
