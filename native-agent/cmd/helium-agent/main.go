package main

import (
	"context"
	"errors"
	"fmt"
	"helium.local/native-agent/internal/relay"
	"helium.local/native-agent/internal/supervisor"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 4 && os.Args[1] == "archive-worker":
		err = supervisor.ArchiveWorker(os.Args[2], os.Args[3])
	case len(os.Args) == 3 && os.Args[1] == "relay":
		var port int
		port, err = strconv.Atoi(os.Args[2])
		if err == nil {
			err = relay.Run(port)
		}
	case len(os.Args) == 3 && os.Args[1] == "file-worker":
		err = supervisor.FileWorker(os.Args[2])
	case len(os.Args) >= 4 && os.Args[1] == "workload":
		err = supervisor.ExecWorkload(os.Args[2], os.Args[3:])
	case len(os.Args) == 2 && os.Args[1] == "serve":
		err = serve()
	default:
		err = errors.New("usage: helium-agent serve")
	}
	if err != nil {
		log.Fatal(err)
	}
}
func serve() error {
	if os.Geteuid() != 0 {
		return errors.New("the system supervisor requires root")
	}
	file, err := os.Open("/etc/helium-agent/servers.json")
	if err != nil {
		return err
	}
	defer file.Close()
	reg, err := supervisor.Load(file)
	if err != nil {
		return err
	}
	dir := supervisor.RunDir
	if err = os.MkdirAll(dir, 0711); err != nil {
		return err
	}
	lock, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("lock runtime directory: %w", err)
	}
	path := filepath.Join(dir, "control.sock")
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	syscall.Umask(0077)
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer l.Close()
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	handler, err := supervisor.ManagedHandler(reg)
	if err != nil {
		return err
	}
	if os.Getenv("HELIUM_GATEWAY_SOCKET") == "1" {
		if len(reg) != 0 {
			return errors.New("gateway requires an exclusive pool and empty static registry")
		}
		if os.Getegid() == 0 {
			return errors.New("non-root service group required for gateway socket")
		}
		if err = os.Chmod(path, 0660); err != nil {
			return err
		}
	}
	api := http.Server{Handler: handler, ReadTimeout: 10 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	done := make(chan error, 1)
	go func() { done <- api.Serve(l) }()
	select {
	case err = <-done:
		return err
	case <-ctx.Done():
		shutdown, finish := context.WithTimeout(context.Background(), 35*time.Second)
		defer finish()
		return api.Shutdown(shutdown)
	}
}
