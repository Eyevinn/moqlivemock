package internal

import (
	"context"
	"net"
)

type clientIPKey struct{}

// ContextWithClientIP returns ctx with the IP address of a client.
// moqtransport.Connection does not tell the address of the peer, so
// RunMoQServer passes it to its SessionHandler this way.
func ContextWithClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPKey{}, ip)
}

// ClientIP returns the IP address of the client whose session ctx belongs to,
// or "" if it is not known.
func ClientIP(ctx context.Context) string {
	ip, _ := ctx.Value(clientIPKey{}).(string)
	return ip
}

// hostOf returns the IP address in addr, without its port.
func hostOf(addr net.Addr) string {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return ""
	}
	return host
}
