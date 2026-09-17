package agent

import (
	"bytes"
	"net"
	"net/http"
	"sync"
	"testing"
)

func TestCaptureRaceSafe(t *testing.T) {
	content := bytes.Repeat([]byte("a"), 1000)
	cap := newCapture(bytes.NewReader(content))

	var wg sync.WaitGroup
	// Reader goroutine
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 100)
			for {
				_, err := cap.Read(buf)
				if err != nil {
					break
				}
			}
		}()
	}

	// Observer goroutines
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				cap.result()
			}
		}()
	}

	wg.Wait()
}


func TestHostFor(t *testing.T) {
	tests := []struct {
		name      string
		localAddr string
		mode      HostHeaderMode
		custom    string
		orig      string
		want      string
	}{
		{
			name:      "preserve keeps original",
			localAddr: "localhost:3000",
			mode:      HostPreserve,
			orig:      "sub.example.com",
			want:      "sub.example.com",
		},
		{
			name:      "rewrite 127.0.0.1 keeps 127.0.0.1",
			localAddr: "127.0.0.1:5173",
			mode:      HostRewrite,
			orig:      "sub.example.com",
			want:      "127.0.0.1:5173",
		},
		{
			name:      "rewrite localhost keeps localhost",
			localAddr: "localhost:5173",
			mode:      HostRewrite,
			orig:      "sub.example.com",
			want:      "localhost:5173",
		},
		{
			name:      "rewrite custom external host",
			localAddr: "internal.api:8080",
			mode:      HostRewrite,
			orig:      "sub.example.com",
			want:      "internal.api:8080",
		},
		{
			name:      "custom host header takes precedence",
			localAddr: "localhost:3000",
			mode:      HostPreserve,
			custom:    "mycustom.local",
			orig:      "sub.example.com",
			want:      "mycustom.local",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &Agent{
				cfg: Config{
					LocalAddr:       tt.localAddr,
					HostHeader:      tt.mode,
					HostHeaderValue: tt.custom,
				},
			}
			got := a.hostFor(tt.orig)
			if got != tt.want {
				t.Errorf("hostFor(%q) = %q, want %q", tt.orig, got, tt.want)
			}
		})
	}
}

func TestRewriteRequestHeaders(t *testing.T) {
	a := &Agent{
		cfg: Config{
			LocalAddr:  "localhost:5173",
			HostHeader: HostRewrite,
		},
	}
	s := &session{agent: a}

	req, err := http.NewRequest("GET", "http://sub.example.com/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "sub.example.com"
	req.Header.Set("Host", "sub.example.com")
	req.Header.Set("Origin", "https://sub.example.com")
	req.Header.Set("Referer", "https://sub.example.com/app")
	req.Header.Set("X-Forwarded-Host", "sub.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")

	s.rewriteRequestHeaders(req)

	if req.Host != "localhost:5173" {
		t.Errorf("Host = %q, want %q", req.Host, "localhost:5173")
	}
	if got := req.Header.Get("Host"); got != "localhost:5173" {
		t.Errorf("Header Host = %q, want %q", got, "localhost:5173")
	}
	if got := req.Header.Get("Origin"); got != "http://localhost:5173" {
		t.Errorf("Origin = %q, want %q", got, "http://localhost:5173")
	}
	if got := req.Header.Get("Referer"); got != "http://localhost:5173/app" {
		t.Errorf("Referer = %q, want %q", got, "http://localhost:5173/app")
	}
	if got := req.Header.Get("X-Forwarded-Host"); got != "localhost:5173" {
		t.Errorf("X-Forwarded-Host = %q, want %q", got, "localhost:5173")
	}
	if got := req.Header.Get("X-Forwarded-Proto"); got != "http" {
		t.Errorf("X-Forwarded-Proto = %q, want %q", got, "http")
	}
}

func TestDialLocalLoopbackFallback(t *testing.T) {
	// Listen on 127.0.0.1
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	// Configure agent with localhost:port
	a := &Agent{
		cfg: Config{
			LocalAddr: net.JoinHostPort("localhost", port),
		},
	}
	s := &session{agent: a}

	conn, err := s.dialLocal()
	if err != nil {
		t.Fatalf("dialLocal failed: %v", err)
	}
	defer conn.Close()
}
