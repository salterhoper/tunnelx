package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"tunnel/internal/agent"
	"tunnel/internal/config"
	"tunnel/internal/proto"
)

func tcpCmd() *cobra.Command {
	var (
		subdomain  string
		serverAddr string
		token      string
		insecure   bool
		noTLS      bool
		verbose    bool
		caCert     string
	)

	cmd := &cobra.Command{
		Use:   "tcp <port | host:port>",
		Short: "Expose a local TCP service such as SSH",
		Long: "Expose a local TCP service (SSH, a database, RDP...) through tunnelx.\n\n" +
			"TCP tunnels are not reachable from a browser. Clients connect with\n" +
			"`tunnelx ssh` or `tunnelx connect`, which carry the connection over\n" +
			"the tunnel server's TLS-protected control port, so no extra ports need\n" +
			"to be opened anywhere.",
		Example: "  tunnelx tcp 22                       # share this machine's SSH server\n" +
			"  tunnelx tcp 22 --subdomain my-laptop\n" +
			"  tunnelx tcp 192.168.1.20:5432        # a database on your LAN",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			local, err := parseTCPTarget(args[0])
			if err != nil {
				return err
			}
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			if serverAddr == "" {
				serverAddr = cfg.Server()
			}
			if token == "" {
				token = cfg.Token
			}
			if caCert == "" {
				caCert = cfg.CACert
			}

			level := slog.LevelWarn
			if verbose {
				level = slog.LevelDebug
			}
			logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

			ag, err := agent.New(agent.Config{
				ServerAddr:  serverAddr,
				Token:       token,
				LocalAddr:   local,
				Proto:       proto.ProtoTCP,
				Subdomain:   subdomain,
				Insecure:    insecure || cfg.Insecure,
				TLSDisabled: noTLS,
				CACert:      caCert,
				Observer:    newTCPConsole(cmd.OutOrStdout(), local),
				Logger:      logger,
			})
			if err != nil {
				return err
			}
			return ag.Run(cmd.Context())
		},
	}

	f := cmd.Flags()
	f.StringVar(&subdomain, "subdomain", "", "request a specific name instead of a generated one")
	f.StringVar(&serverAddr, "server", "", "tunnel server control endpoint (host:port)")
	f.StringVar(&token, "token", "", "authtoken to use instead of the saved one")
	f.BoolVar(&insecure, "insecure", false, "skip TLS certificate verification (development only)")
	f.BoolVar(&noTLS, "no-tls", false, "connect to the server without TLS (development only)")
	f.BoolVarP(&verbose, "verbose", "v", false, "log protocol detail to stderr")
	f.StringVar(&caCert, "ca-cert", "", "path to a custom CA certificate PEM file")
	return cmd
}

// parseTCPTarget reads a bare port or host:port. Unlike the http command it does
// not accept URLs, since a TCP service has no scheme to paste.
func parseTCPTarget(arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", fmt.Errorf("no local target given")
	}
	if strings.Contains(arg, "://") {
		return "", fmt.Errorf("give a port or host:port for a TCP tunnel, not a URL (%q)", arg)
	}
	return parseLocalTarget(arg)
}

// connectFlags are shared by the connect and ssh commands.
type connectFlags struct {
	serverAddr string
	insecure   bool
	noTLS      bool
	caCert     string
}

func (f *connectFlags) config() (agent.ConnectConfig, error) {
	cfg, err := config.Load()
	if err != nil {
		return agent.ConnectConfig{}, err
	}
	cc := agent.ConnectConfig{
		ServerAddr:  f.serverAddr,
		Insecure:    f.insecure || cfg.Insecure,
		TLSDisabled: f.noTLS,
		CACert:      f.caCert,
	}
	if cc.ServerAddr == "" {
		cc.ServerAddr = cfg.Server()
	}
	if cc.CACert == "" {
		cc.CACert = cfg.CACert
	}
	return cc, nil
}

func connectCmd() *cobra.Command {
	var (
		cf     connectFlags
		listen string
	)

	cmd := &cobra.Command{
		Use:   "connect <name>",
		Short: "Connect to a TCP tunnel (SSH ProxyCommand or local port)",
		Long: "Connect to a TCP tunnel opened with `tunnelx tcp`.\n\n" +
			"By default the connection is carried on stdin and stdout, which is the\n" +
			"form SSH expects from a ProxyCommand. With --listen, tunnelx instead\n" +
			"listens on a local address and forwards every connection it accepts,\n" +
			"so any client (a database tool, an RDP client) can use the tunnel.\n\n" +
			"<name> is the tunnel's name (swift-otter) or full hostname\n" +
			"(swift-otter.tl.codesky.tech).",
		Example: "  ssh -o ProxyCommand='tunnelx connect %h' user@swift-otter\n" +
			"  tunnelx connect my-db --listen 127.0.0.1:5432",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cc, err := cf.config()
			if err != nil {
				return err
			}
			if listen != "" {
				return listenAndForward(cmd.Context(), cmd.ErrOrStderr(), cc, args[0], listen)
			}
			return connectStdio(cmd.Context(), cc, args[0])
		},
	}

	f := cmd.Flags()
	f.StringVarP(&listen, "listen", "l", "", "listen on this local address (port or host:port) instead of using stdin/stdout")
	f.StringVar(&cf.serverAddr, "server", "", "tunnel server control endpoint (host:port)")
	f.BoolVar(&cf.insecure, "insecure", false, "skip TLS certificate verification (development only)")
	f.BoolVar(&cf.noTLS, "no-tls", false, "connect to the server without TLS (development only)")
	f.StringVar(&cf.caCert, "ca-cert", "", "path to a custom CA certificate PEM file")
	return cmd
}

// connectStdio pipes one tunnel connection to stdin and stdout.
func connectStdio(ctx context.Context, cc agent.ConnectConfig, host string) error {
	conn, err := agent.Connect(ctx, cc, host)
	if err != nil {
		return err
	}
	defer conn.Close()

	done := make(chan struct{}, 2)
	go func() {
		io.Copy(conn, os.Stdin)
		done <- struct{}{}
	}()
	go func() {
		io.Copy(os.Stdout, conn)
		done <- struct{}{}
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return nil
}

// listenAndForward accepts local connections and carries each over its own
// tunnel connection until ctx is cancelled.
func listenAndForward(ctx context.Context, logw io.Writer, cc agent.ConnectConfig, host, listen string) error {
	addr := listen
	if port, err := strconv.Atoi(listen); err == nil {
		addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	go func() {
		<-ctx.Done()
		ln.Close()
	}()

	fmt.Fprintf(logw, "Forwarding  %s  ->  %s (tunnel)\nPress Ctrl-C to stop\n\n", ln.Addr(), host)

	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		local, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer local.Close()
			remote, err := agent.Connect(ctx, cc, host)
			if err != nil {
				fmt.Fprintf(logw, "connection from %s failed: %v\n", local.RemoteAddr(), err)
				return
			}
			defer remote.Close()
			done := make(chan struct{}, 2)
			go func() { io.Copy(remote, local); done <- struct{}{} }()
			go func() { io.Copy(local, remote); done <- struct{}{} }()
			select {
			case <-done:
			case <-ctx.Done():
			}
		}()
	}
}

func sshCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ssh [user@]<name> [ssh options...]",
		Short: "SSH into a machine shared with `tunnelx tcp 22`",
		Long: "Run your system's ssh client against a TCP tunnel. tunnelx sets itself\n" +
			"as the ProxyCommand, so every other argument is passed to ssh unchanged\n" +
			"(-i, -p, -L, a remote command...).\n\n" +
			"The server and certificate settings come from your saved tunnelx config.\n" +
			"For a permanent setup you can add this to ~/.ssh/config instead:\n\n" +
			"  Host *.tl.codesky.tech\n" +
			"      ProxyCommand tunnelx connect %h",
		Example: "  tunnelx ssh ubuntu@swift-otter\n" +
			"  tunnelx ssh -i ~/.ssh/work root@my-laptop uptime",
		// Everything after the command belongs to ssh, including flags like -i
		// that cobra would otherwise try to parse.
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
				return cmd.Help()
			}
			return runSSH(args)
		},
	}
	return cmd
}

// runSSH execs the system ssh with tunnelx as its ProxyCommand and exits with
// ssh's own status, so scripts can rely on it.
func runSSH(args []string) error {
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		return errors.New("could not find an ssh client on your PATH; install OpenSSH and try again")
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate tunnelx executable: %w", err)
	}

	// ssh runs ProxyCommand through a shell on Unix and directly on Windows;
	// double quotes around the path work for both.
	proxy := fmt.Sprintf(`"%s" connect %%h`, self)
	full := append([]string{"-o", "ProxyCommand=" + proxy}, args...)

	c := exec.Command(sshPath, full...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		return fmt.Errorf("run ssh: %w", err)
	}
	return nil
}
