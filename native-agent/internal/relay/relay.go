// Package relay forwards the sockets systemd opened on a node allocation into
// the owning game's private network namespace. The host controls both FDs.
package relay

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"time"
)

func Run(port int) error {
	if os.Geteuid() == 0 || port < 1024 || port > 65535 || os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "2" {
		return errors.New("expected two socket-activated allocation descriptors")
	}
	var stream net.Listener
	var packets *net.UDPConn
	for fd := 3; fd <= 4; fd++ {
		f := os.NewFile(uintptr(fd), "allocation")
		l, e := net.FileListener(f)
		if e == nil {
			stream = l
		} else {
			p, e := net.FilePacketConn(f)
			if e != nil {
				return e
			}
			var ok bool
			packets, ok = p.(*net.UDPConn)
			if !ok {
				return errors.New("expected UDP allocation")
			}
		}
		f.Close()
	}
	if stream == nil || packets == nil {
		return errors.New("expected TCP and UDP sockets")
	}
	defer stream.Close()
	defer packets.Close()
	dest := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	done := make(chan error, 2)
	go func() { done <- tcp(stream, dest) }()
	go func() { done <- udp(packets, netip.MustParseAddrPort(dest)) }()
	return <-done
}
func tcp(l net.Listener, dest string) error {
	slots := make(chan struct{}, 256)
	for {
		client, e := l.Accept()
		if e != nil {
			return e
		}
		select {
		case slots <- struct{}{}:
		default:
			client.Close()
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer client.Close()
			backend, e := net.DialTimeout("tcp4", dest, 4*time.Second)
			if e != nil {
				return
			}
			defer backend.Close()
			var wg sync.WaitGroup
			wg.Add(1)
			go func() { defer wg.Done(); io.Copy(backend, client); backend.(*net.TCPConn).CloseWrite() }()
			io.Copy(client, backend)
			client.(*net.TCPConn).CloseWrite()
			wg.Wait()
		}()
	}
}
func udp(host *net.UDPConn, dest netip.AddrPort) error {
	peers := map[netip.AddrPort]*net.UDPConn{}
	var mu sync.Mutex
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range peers {
			c.Close()
		}
	}()
	buf := make([]byte, 65535)
	for {
		n, peer, e := host.ReadFromUDPAddrPort(buf)
		if e != nil {
			return e
		}
		mu.Lock()
		c := peers[peer]
		if c == nil && len(peers) < 256 {
			c, e = net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(dest))
			if e != nil {
				mu.Unlock()
				continue
			}
			peers[peer] = c
			go func(c *net.UDPConn, peer netip.AddrPort) {
				defer func() { mu.Lock(); delete(peers, peer); mu.Unlock(); c.Close() }()
				buf := make([]byte, 65535)
				for {
					n, e := c.Read(buf)
					if e != nil {
						return
					}
					if _, e = host.WriteToUDPAddrPort(buf[:n], peer); e != nil {
						return
					}
				}
			}(c, peer)
		}
		if c != nil {
			c.SetReadDeadline(time.Now().Add(90 * time.Second))
			_, e = c.Write(buf[:n])
			if e != nil {
				c.Close()
			}
		}
		mu.Unlock()
	}
}
