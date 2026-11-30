package main

import (
	"context"
	"encoding/json"
	"helium.local/native-agent/internal/node"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	f, e := os.Open("/etc/helium-node/config.json")
	if e != nil {
		log.Fatal(e)
	}
	defer f.Close()
	var c node.Config
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if e = dec.Decode(&c); e != nil {
		log.Fatal(e)
	}
	n, e := node.New(c)
	if e != nil {
		log.Fatal(e)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	s := http.Server{Addr: c.Listen, Handler: n.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	go n.Monitor(ctx)
	go func() {
		select {
		case <-ctx.Done():
			s.Close()
		case <-n.Reload:
			// The acknowledgement was flushed. systemd restarts the gateway
			// with the new credentials and terminates every old WebSocket.
			os.Exit(75)
		}
	}()
	if c.Cert != "" {
		e = s.ListenAndServeTLS(c.Cert, c.Key)
	} else {
		e = s.ListenAndServe()
	}
	if e != http.ErrServerClosed {
		log.Fatal(e)
	}
}
