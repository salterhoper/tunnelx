package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"

	"tunnel/internal/proto"
)

// MethodTCP marks an Exchange that describes a raw TCP connection rather than
// an HTTP request. Path carries the client address, ReqBodySize the bytes the
// client sent and RespBodySize the bytes the local service sent back.
const MethodTCP = "TCP"

// forwardTCP splices one inbound connection on a TCP tunnel to the local
// service. Unlike forward it never parses the bytes, so it carries SSH,
// database protocols or anything else that runs over TCP.
func (s *session) forwardTCP(stream net.Conn, br *bufio.Reader, hdr *proto.StreamHeader) error {
	ex := &Exchange{
		ID:         hdr.RequestID,
		StartedAt:  time.Now(),
		RemoteAddr: hdr.RemoteAddr,
		Method:     MethodTCP,
		Path:       hdr.RemoteAddr,
		Proto:      "tcp",
	}

	local, err := s.dialLocal()
	if err != nil {
		ex.Err = err.Error()
		ex.Complete = true
		s.emit(ex)
		return err
	}
	defer local.Close()
	s.emit(ex) // connection opened

	var in, out atomic.Int64
	err = splice(stream, br, local, &in, &out)

	ex.ReqBodySize = in.Load()
	ex.RespBodySize = out.Load()
	ex.Duration = time.Since(ex.StartedAt)
	ex.Complete = true
	if err != nil && !isBenignClose(err) {
		ex.Err = err.Error()
	}
	s.emit(ex)
	return err
}

// splice copies both directions between a tunnel stream (read through r, which
// may hold buffered bytes) and a local connection, returning when either side
// finishes. Closing both ends then unblocks the other copy.
func splice(stream net.Conn, r io.Reader, local net.Conn, in, out *atomic.Int64) error {
	errc := make(chan error, 2)
	go func() {
		n, err := io.Copy(local, r)
		in.Add(n)
		errc <- err
	}()
	go func() {
		n, err := io.Copy(stream, local)
		out.Add(n)
		errc <- err
	}()
	err := <-errc
	stream.Close()
	local.Close()
	<-errc
	return err
}

// ConnectConfig configures Connect.
type ConnectConfig struct {
	// ServerAddr is the control endpoint, host:port.
	ServerAddr string

	// Insecure skips server certificate verification. Development only.
	Insecure bool

	CACert string

	// TLSDisabled connects in plaintext. Local development and tests only.
	TLSDisabled bool
}

// Connect opens a raw byte stream to the TCP tunnel named host, which may be a
// bare label or a full hostname under the server's domain. Reading and writing
// the returned conn talks directly to the service behind the tunnel; closing it
// tears down the whole connection.
func Connect(ctx context.Context, cfg ConnectConfig, host string) (net.Conn, error) {
	if cfg.ServerAddr == "" {
		return nil, errors.New("connect: ServerAddr is required")
	}
	conn, err := dialServer(ctx, cfg.ServerAddr, cfg.TLSDisabled, cfg.Insecure, cfg.CACert)
	if err != nil {
		return nil, err
	}

	ycfg := yamux.DefaultConfig()
	ycfg.EnableKeepAlive = true
	ycfg.KeepAliveInterval = 20 * time.Second
	ycfg.ConnectionWriteTimeout = 20 * time.Second
	ycfg.LogOutput = io.Discard

	mux, err := yamux.Client(conn, ycfg)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("start session: %w", err)
	}
	stream, err := mux.Open()
	if err != nil {
		mux.Close()
		conn.Close()
		return nil, fmt.Errorf("open stream: %w", err)
	}

	fail := func(err error) (net.Conn, error) {
		stream.Close()
		mux.Close()
		conn.Close()
		return nil, err
	}

	// Bound the handshake; a server that never answers should not hang an SSH
	// client forever.
	if dl, ok := ctx.Deadline(); ok {
		stream.SetDeadline(dl)
	} else {
		stream.SetDeadline(time.Now().Add(30 * time.Second))
	}

	pc := proto.NewConn(stream)
	if err := pc.WriteEnvelope(proto.TypeConnect, newID(), &proto.Connect{
		Protocol: proto.Version,
		Host:     host,
		Version:  agentVersion,
	}); err != nil {
		return fail(err)
	}
	env, err := pc.ReadEnvelope()
	if err != nil {
		if errors.Is(err, io.EOF) {
			// An older server reads connect as a bad auth and hangs up.
			return fail(errors.New("the server closed the connection; it may be running a tunnelxd version without TCP tunnel support"))
		}
		return fail(fmt.Errorf("read connect reply: %w", err))
	}
	switch env.Type {
	case proto.TypeConnected:
	case proto.TypeError:
		var e proto.ErrorMsg
		if err := env.Decode(&e); err != nil {
			return fail(err)
		}
		return fail(errors.New(e.Message))
	default:
		return fail(fmt.Errorf("unexpected reply %s to connect", env.Type))
	}
	stream.SetDeadline(time.Time{})

	return &connectConn{
		Conn:   stream,
		r:      pc.Reader(),
		closer: func() { mux.Close(); conn.Close() },
	}, nil
}

// connectConn is the stream returned by Connect. Reads go through the buffered
// reader that decoded the handshake, so no tunnelled bytes are lost, and Close
// releases the session and transport as well as the stream.
type connectConn struct {
	net.Conn
	r      io.Reader
	once   sync.Once
	closer func()
}

func (c *connectConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *connectConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.closer)
	return err
}
