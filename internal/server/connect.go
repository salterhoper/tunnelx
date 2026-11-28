package server

import (
	"context"
	"io"
	"net"
	"strings"
	"time"

	"tunnel/internal/names"
	"tunnel/internal/proto"
)

// handleConnect serves a client that wants to reach a TCP tunnel, such as an
// SSH client running `tunnelx connect` as its ProxyCommand.
//
// SSH carries no hostname the way TLS carries SNI, so TCP tunnels cannot share
// the public HTTPS port. Instead the client dials the control port, which is
// already TLS-protected and reachable, names the tunnel in a connect message,
// and after the reply its stream is spliced byte for byte to a fresh stream on
// the agent that owns the tunnel.
//
// handleConnect owns sess.conn and closes it before returning.
func (s *Server) handleConnect(ctx context.Context, sess *Session, env *proto.Envelope) {
	defer sess.conn.Close()
	defer sess.mux.Close()

	log := sess.log
	reject := func(code, msg string) {
		log.Info("connect rejected", "code", code, "reason", msg)
		_ = sess.writeError(env.ID, code, msg)
	}

	var req proto.Connect
	if err := env.Decode(&req); err != nil {
		reject(proto.CodeUnsupported, "malformed connect request")
		return
	}
	if req.Protocol != proto.Version {
		reject(proto.CodeUnsupported, "protocol version mismatch; please update tunnelx")
		return
	}

	label, ok := s.labelForHost(req.Host)
	if !ok {
		reject(proto.CodeTunnelNotFound, "no tunnel named "+req.Host)
		return
	}
	t, ok := s.registry.Lookup(label)
	if !ok {
		reject(proto.CodeTunnelNotFound, "no tunnel named "+label+" is online")
		return
	}
	if t.Proto != proto.ProtoTCP {
		reject(proto.CodeUnsupported, label+" is an HTTP tunnel; open "+t.URL+" in a browser instead")
		return
	}

	agentStream, err := t.sess.OpenStream()
	if err != nil {
		reject(proto.CodeInternal, "the agent serving "+label+" is unreachable")
		return
	}
	defer agentStream.Close()

	remote := sess.conn.RemoteAddr().String()
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	if err := proto.WriteStreamHeader(agentStream, &proto.StreamHeader{
		TunnelID:   t.ID,
		RequestID:  newID(),
		RemoteAddr: remote,
	}); err != nil {
		reject(proto.CodeInternal, "the agent serving "+label+" is unreachable")
		return
	}

	if err := sess.writeEnvelope(proto.TypeConnected, env.ID, &proto.Connected{
		TunnelID:  t.ID,
		Subdomain: t.Label,
	}); err != nil {
		return
	}
	// The auth deadline guarded the handshake; an SSH session can idle for
	// hours, and yamux keepalives already detect a dead peer.
	_ = sess.conn.SetReadDeadline(time.Time{})

	log.Info("tcp connection opened", "label", label, "client", remote)
	start := time.Now()

	// sess.ctl buffers reads, so pending client bytes live in its reader.
	client := sess.ctl.Reader()

	done := make(chan struct{}, 2)
	go func() {
		io.Copy(agentStream, client)
		done <- struct{}{}
	}()
	go func() {
		io.Copy(sess.ctl.Writer(), agentStream)
		done <- struct{}{}
	}()

	select {
	case <-done:
	case <-ctx.Done():
	case <-t.sess.Closed():
	}
	log.Info("tcp connection closed", "label", label, "client", remote,
		"duration", time.Since(start).Round(time.Second))
}

// labelForHost turns what a client typed into a tunnel label. It accepts a bare
// label or a full hostname under the server's domain, with or without a port.
func (s *Server) labelForHost(host string) (string, bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return "", false
	}
	if label, ok := names.LabelFor(host, s.cfg.Domain); ok {
		return label, true
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if strings.Contains(host, ".") {
		return "", false
	}
	label, err := names.Validate(host)
	if err != nil {
		return "", false
	}
	return label, true
}
