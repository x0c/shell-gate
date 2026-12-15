package winpty

import (
	"context"
	"net"
)

// TunnelListener connects the embedded HTTP server to the agent's authenticated
// tunnel streams without publishing an operating-system socket.
type TunnelListener struct {
	ctx    context.Context
	cancel context.CancelFunc
	conns  chan net.Conn
}

func NewTunnelListener(ctx context.Context) *TunnelListener {
	ctx, cancel := context.WithCancel(ctx)
	return &TunnelListener{ctx: ctx, cancel: cancel, conns: make(chan net.Conn)}
}

func (l *TunnelListener) DialContext(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	var err error
	select {
	case l.conns <- server:
		return client, nil
	case <-l.ctx.Done():
		err = net.ErrClosed
	case <-ctx.Done():
		err = ctx.Err()
	}
	_ = client.Close()
	_ = server.Close()
	return nil, err
}

func (l *TunnelListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	}
}

func (l *TunnelListener) Close() error {
	l.cancel()
	return nil
}

func (l *TunnelListener) Addr() net.Addr { return tunnelAddr{} }

type tunnelAddr struct{}

func (tunnelAddr) Network() string { return "pipe" }
func (tunnelAddr) String() string  { return "builtin-terminal" }
