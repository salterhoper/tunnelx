// Package netfix makes the pure-Go resolver and TLS stack work on systems
// that lack the usual /etc files, most notably Android/Termux.
//
// A CGO_ENABLED=0 binary resolves names with Go's own resolver, which reads
// nameservers from /etc/resolv.conf. Termux keeps that file under
// $PREFIX/etc instead, so Go falls back to localhost:53, where nothing is
// listening, and every lookup fails with "connection refused". Importing this
// package (for side effects) installs a resolver that uses the nameservers
// Termux knows about, or public resolvers as a last resort.
package netfix

import (
	"bufio"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const systemResolvConf = "/etc/resolv.conf"

// fallbackServers are used when no nameserver can be found anywhere.
var fallbackServers = []string{"1.1.1.1:53", "8.8.8.8:53", "9.9.9.9:53"}

// termuxPrefix is Termux's install prefix when $PREFIX is unset.
const termuxPrefix = "/data/data/com.termux/files/usr"

func init() { Install() }

// Install replaces net.DefaultResolver when the system resolver
// configuration is unusable. It is safe to call more than once. Setting
// TUNNELX_DNS (comma-separated host[:port] list) forces those servers.
func Install() {
	fixCACerts()

	servers := parseServerList(os.Getenv("TUNNELX_DNS"))
	if len(servers) == 0 {
		if len(readNameservers(systemResolvConf)) > 0 {
			return // the normal path works; leave it alone
		}
		for _, p := range candidateResolvConfs() {
			if servers = readNameservers(p); len(servers) > 0 {
				break
			}
		}
	}
	if len(servers) == 0 {
		servers = fallbackServers
	}
	net.DefaultResolver = newResolver(servers)
}

func newResolver(servers []string) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 3 * time.Second}
			var lastErr error
			for _, s := range servers {
				conn, err := d.DialContext(ctx, network, s)
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
}

func candidateResolvConfs() []string {
	var out []string
	if p := os.Getenv("PREFIX"); p != "" {
		out = append(out, filepath.Join(p, "etc", "resolv.conf"))
	}
	return append(out, filepath.Join(termuxPrefix, "etc", "resolv.conf"))
}

// readNameservers returns the nameserver entries of a resolv.conf-style
// file as host:port strings, or nil if the file is missing or has none.
func readNameservers(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "nameserver" {
			if s := withPort(fields[1]); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func parseServerList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = withPort(strings.TrimSpace(s)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// withPort normalises "1.1.1.1", "1.1.1.1:53", "::1" and "[::1]:53".
func withPort(s string) string {
	if s == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s
	}
	s = strings.Trim(s, "[]")
	if i := strings.IndexByte(s, '%'); i >= 0 { // drop IPv6 zone
		s = s[:i]
	}
	if net.ParseIP(s) == nil {
		return ""
	}
	return net.JoinHostPort(s, "53")
}

// standardCABundles are the files Go's Linux loader looks for. If any exists
// the platform is set up normally and nothing needs fixing.
var standardCABundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/pki/tls/cacert.pem",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	"/etc/ssl/cert.pem",
}

// androidCADirs hold Android's system trust store. Go's linux/arm64 build
// does not look here, so a static binary run under Termux sees no roots.
// The APEX path is where Android 14+ keeps the updatable store.
var androidCADirs = []string{
	"/apex/com.android.conscrypt/cacerts",
	"/system/etc/security/cacerts",
}

// fixCACerts points Go at the CA roots that exist on Termux/Android when the
// standard Linux bundle is missing. Go reads SSL_CERT_FILE and SSL_CERT_DIR
// lazily, on first TLS verification, so setting them here (from init) works.
// If nothing is found, the embedded Mozilla roots (see fallback.go) are used.
func fixCACerts() {
	if os.Getenv("SSL_CERT_FILE") != "" || os.Getenv("SSL_CERT_DIR") != "" {
		return
	}
	for _, p := range standardCABundles {
		if _, err := os.Stat(p); err == nil {
			return
		}
	}

	var prefixes []string
	if p := os.Getenv("PREFIX"); p != "" {
		prefixes = append(prefixes, p)
	}
	for _, p := range append(prefixes, termuxPrefix) {
		bundle := filepath.Join(p, "etc", "tls", "cert.pem")
		if _, err := os.Stat(bundle); err == nil {
			os.Setenv("SSL_CERT_FILE", bundle)
			break
		}
	}

	var dirs []string
	for _, d := range androidCADirs {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) > 0 {
		os.Setenv("SSL_CERT_DIR", strings.Join(dirs, ":"))
	}
}
