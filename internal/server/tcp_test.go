package server_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tunnel/internal/agent"
	"tunnel/internal/proto"
	"tunnel/internal/server"
)

// tcpHarness runs a server, a TCP agent and a local echo service over loopback.
type tcpHarness struct {
	ctlAddr  string
	dataAddr string
	label    string
	url      string
}

// echoServer accepts connections and writes every byte straight back, which is
// enough to prove a byte-exact, bidirectional pipe.
func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

func newTCPHarness(t *testing.T, subdomain string) *tcpHarness {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := server.New(server.Config{
		Domain:       testDomain,
		Auth:         server.OpenAuth{},
		PublicScheme: "http",
		Logger:       logger,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	ctlLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen control: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.ServeControl(ctx, ctlLn)

	dataSrv := httptest.NewServer(srv.Handler())
	t.Cleanup(dataSrv.Close)

	ag, err := agent.New(agent.Config{
		ServerAddr:  ctlLn.Addr().String(),
		LocalAddr:   echoServer(t),
		Proto:       proto.ProtoTCP,
		Subdomain:   subdomain,
		TLSDisabled: true,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	agentDone := make(chan error, 1)
	go func() { agentDone <- ag.Run(ctx) }()

	deadline := time.After(10 * time.Second)
	for ag.URL() == "" {
		select {
		case err := <-agentDone:
			t.Fatalf("agent stopped before the tunnel opened: %v", err)
		case <-deadline:
			t.Fatal("tunnel did not open within 10s")
		case <-time.After(10 * time.Millisecond):
		}
	}
	u := ag.URL()
	label, _, _ := strings.Cut(strings.TrimPrefix(u, "tcp://"), ".")
	return &tcpHarness{
		ctlAddr:  ctlLn.Addr().String(),
		dataAddr: strings.TrimPrefix(dataSrv.URL, "http://"),
		label:    label,
		url:      u,
	}
}

func (h *tcpHarness) connect(t *testing.T, host string) (net.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return agent.Connect(ctx, agent.ConnectConfig{ServerAddr: h.ctlAddr, TLSDisabled: true}, host)
}

func TestTCPTunnelURL(t *testing.T) {
	h := newTCPHarness(t, "my-box")
	if want := "tcp://my-box." + testDomain; h.url != want {
		t.Fatalf("URL = %q, want %q", h.url, want)
	}
}

func TestTCPTunnelEcho(t *testing.T) {
	h := newTCPHarness(t, "")

	// Both a bare label and the full hostname must resolve.
	for _, host := range []string{h.label, h.label + "." + testDomain, h.label + "." + testDomain + ":22"} {
		t.Run(host, func(t *testing.T) {
			conn, err := h.connect(t, host)
			if err != nil {
				t.Fatalf("Connect(%q): %v", host, err)
			}
			defer conn.Close()

			// Large enough to span many yamux frames and flow-control windows.
			payload := make([]byte, 1<<20)
			rand.Read(payload)

			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				conn.Write(payload)
			}()
			got := make([]byte, len(payload))
			conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			if _, err := io.ReadFull(conn, got); err != nil {
				t.Fatalf("read echo: %v", err)
			}
			wg.Wait()
			if !bytes.Equal(got, payload) {
				t.Fatal("echoed bytes differ from what was sent")
			}
		})
	}
}

func TestTCPTunnelConcurrentConnections(t *testing.T) {
	h := newTCPHarness(t, "")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			conn, err := h.connect(t, h.label)
			if err != nil {
				t.Errorf("connect %d: %v", i, err)
				return
			}
			defer conn.Close()
			msg := []byte(strings.Repeat(string(rune('a'+i)), 4096))
			conn.Write(msg)
			got := make([]byte, len(msg))
			conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			if _, err := io.ReadFull(conn, got); err != nil {
				t.Errorf("read %d: %v", i, err)
				return
			}
			if !bytes.Equal(got, msg) {
				t.Errorf("connection %d got another connection's bytes", i)
			}
		}(i)
	}
	wg.Wait()
}

func TestConnectUnknownTunnel(t *testing.T) {
	h := newTCPHarness(t, "")
	_, err := h.connect(t, "no-such-box")
	if err == nil || !strings.Contains(err.Error(), "no tunnel") {
		t.Fatalf("err = %v, want a no-tunnel error", err)
	}
}

func TestTCPTunnelNotServedOverHTTP(t *testing.T) {
	h := newTCPHarness(t, "")
	req, _ := http.NewRequest("GET", "http://"+h.dataAddr+"/", nil)
	req.Host = h.label + "." + testDomain
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for a TCP tunnel on the HTTP data plane", resp.StatusCode)
	}
}

func TestConnectToHTTPTunnelRejected(t *testing.T) {
	h := newTCPHarness(t, "")

	// Open an HTTP tunnel on the same server alongside the TCP one.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ag, err := agent.New(agent.Config{
		ServerAddr:  h.ctlAddr,
		LocalAddr:   "127.0.0.1:1",
		Subdomain:   "web-app",
		TLSDisabled: true,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	go ag.Run(ctx)
	deadline := time.Now().Add(10 * time.Second)
	for ag.URL() == "" {
		if time.Now().After(deadline) {
			t.Fatal("HTTP tunnel did not open")
		}
		time.Sleep(10 * time.Millisecond)
	}

	_, err = h.connect(t, "web-app")
	if err == nil || !strings.Contains(err.Error(), "HTTP tunnel") {
		t.Fatalf("err = %v, want an HTTP-tunnel rejection", err)
	}
}
