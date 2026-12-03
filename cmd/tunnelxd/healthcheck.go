package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"
)

// healthcheckCmd probes a running tunnelxd from inside its own container. The
// runtime image is distroless (no shell, no curl), so Docker's HEALTHCHECK
// calls the binary itself. It checks both things users depend on:
//   - the agent control port completes a TLS handshake, and
//   - the data plane answers GET /healthz with 200.
//
// Certificates are not verified: the probe targets 127.0.0.1, and it only
// needs to know the listeners are alive and serving.
func healthcheckCmd() *cobra.Command {
	var (
		controlAddr string
		controlTLS  bool
		dataURL     string
		serverName  string
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "healthcheck",
		Short: "Exit 0 if the local tunnelxd is healthy (for Docker HEALTHCHECK)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			tlsCfg := &tls.Config{ServerName: serverName, InsecureSkipVerify: true} //nolint:gosec // local liveness probe

			if controlAddr != "" {
				if err := probeControl(ctx, controlAddr, controlTLS, tlsCfg); err != nil {
					return fmt.Errorf("control %s: %w", controlAddr, err)
				}
			}
			if dataURL != "" {
				if err := probeData(ctx, dataURL, serverName, tlsCfg); err != nil {
					return fmt.Errorf("data %s: %w", dataURL, err)
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), "ok")
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&controlAddr, "control-addr", "127.0.0.1:7835", "agent control address to probe (empty to skip)")
	f.BoolVar(&controlTLS, "control-tls", true, "complete a TLS handshake on the control port")
	f.StringVar(&dataURL, "url", "https://127.0.0.1:8443/healthz", "data-plane health URL (empty to skip)")
	f.StringVar(&serverName, "server-name", os.Getenv("TUNNEL_DOMAIN"), "TLS SNI / Host to send (defaults to $TUNNEL_DOMAIN)")
	f.DurationVar(&timeout, "timeout", 4*time.Second, "overall probe timeout")
	return cmd
}

func probeControl(ctx context.Context, addr string, useTLS bool, cfg *tls.Config) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if !useTLS {
		return nil
	}
	tc := tls.Client(conn, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("tls handshake: %w", err)
	}
	return tc.Close()
}

func probeData(ctx context.Context, url, host string, cfg *tls.Config) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if host != "" {
		req.Host = host
	}
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}
