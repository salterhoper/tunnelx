package main

import (
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"tunnel/internal/agent"
)

// console is the plain-text traffic view: a banner when the tunnel opens, then
// one line per request. The full bubbletea dashboard replaces this for
// interactive terminals in a later milestone; this stays as the fallback for
// pipes, CI and non-TTY output, where a repainting UI would be unreadable.
type console struct {
	w     io.Writer
	local string
	tcp   bool

	mu   sync.Mutex
	last agent.State
}

func newConsole(w io.Writer, local string) *console {
	return &console{w: w, local: local}
}

// StateChanged announces transitions only. A long outage produces one
// StateReconnecting per retry, and reprinting the same line every few seconds
// would bury the request log underneath it.
// newTCPConsole is the console for a TCP tunnel: it prints how to connect
// instead of a browser URL, and one line per connection instead of per request.
func newTCPConsole(w io.Writer, local string) *console {
	return &console{w: w, local: local, tcp: true}
}

func (c *console) StateChanged(s agent.State) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s == c.last {
		return
	}
	c.last = s
	switch s {
	case agent.StateConnecting:
		fmt.Fprintln(c.w, "Connecting...")
	case agent.StateReconnecting:
		fmt.Fprintln(c.w, "Connection lost, reconnecting...")
	}
}

func (c *console) TunnelOpened(url string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.tcp {
		fmt.Fprintf(c.w, "\nForwarding  %s  ->  http://%s\n", url, c.local)
		fmt.Fprintf(c.w, "Press Ctrl-C to stop\n\n")
		return
	}
	host := strings.TrimPrefix(url, "tcp://")
	name, _, _ := strings.Cut(host, ".")
	fmt.Fprintf(c.w, "\nForwarding  %s  ->  %s\n\n", url, c.local)
	if _, port, _ := net.SplitHostPort(c.local); port == "22" {
		fmt.Fprintf(c.w, "Connect with:\n  tunnelx ssh <user>@%s\n\n", name)
		fmt.Fprintf(c.w, "Or with plain ssh:\n  ssh -o ProxyCommand='tunnelx connect %%h' <user>@%s\n\n", host)
	} else {
		fmt.Fprintf(c.w, "Connect with:\n  tunnelx connect %s --listen <local-port>\n\n", name)
	}
	fmt.Fprintf(c.w, "Press Ctrl-C to stop\n\n")
}

// Exchange prints one line per request. An exchange is reported twice -- once
// when the response headers arrive and once when the body finishes -- and only
// the completed form is printed, so the duration covers the whole exchange.
func (c *console) Exchange(ex *agent.Exchange) {
	if ex.Method == agent.MethodTCP {
		c.tcpConnection(ex)
		return
	}
	if !ex.Complete {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	status := fmt.Sprintf("%d", ex.Status)
	if ex.Err != "" && ex.Status == 0 {
		status = "ERR"
	}
	fmt.Fprintf(c.w, "%s  %-6s %-3s %-40s %8s\n",
		ex.StartedAt.Format("15:04:05"),
		ex.Method,
		status,
		truncatePath(ex.Path, 40),
		ex.Duration.Round(time.Millisecond),
	)
	if ex.Err != "" {
		fmt.Fprintf(c.w, "          %s\n", ex.Err)
	}
}

func truncatePath(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 3 {
		return s[:n]
	}
	return s[:n-3] + "..."
}

// tcpConnection prints a line when a TCP connection opens and another when it
// closes, since an SSH session can last hours and the open is worth seeing.
func (c *console) tcpConnection(ex *agent.Exchange) {
	c.mu.Lock()
	defer c.mu.Unlock()
	from := ex.RemoteAddr
	if from == "" {
		from = "unknown"
	}
	if !ex.Complete {
		fmt.Fprintf(c.w, "%s  TCP    open    from %s\n", ex.StartedAt.Format("15:04:05"), from)
		return
	}
	if ex.Err != "" && ex.Duration == 0 {
		fmt.Fprintf(c.w, "%s  TCP    ERR     from %s\n          %s\n", ex.StartedAt.Format("15:04:05"), from, ex.Err)
		return
	}
	fmt.Fprintf(c.w, "%s  TCP    closed  from %s  %s  in %s  out %s\n",
		time.Now().Format("15:04:05"), from,
		ex.Duration.Round(time.Second),
		humanBytes(ex.ReqBodySize), humanBytes(ex.RespBodySize))
	if ex.Err != "" {
		fmt.Fprintf(c.w, "          %s\n", ex.Err)
	}
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
