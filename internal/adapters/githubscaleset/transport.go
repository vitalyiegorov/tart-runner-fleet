package githubscaleset

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/hashicorp/go-retryablehttp"
)

// githubDialer is how this node reaches GitHub. It asks the operating system for
// an address first, as every program does, and asks the network's own name server
// only when that fails.
//
// macOS remembers a failed lookup. After a short outage on 2026-11-10 both Macs
// went on failing to resolve api.github.com for half an hour while the name server
// answered (issue #503). Only root can clear that memory, and the controller is
// not root. The system comes first because it alone knows a VPN's private names.
var githubDialer = fallbackDialer{
	system: net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second},
	direct: net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Resolver: &net.Resolver{PreferGo: true}},
}

type fallbackDialer struct{ system, direct net.Dialer }

func (d *fallbackDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.system.DialContext(ctx, network, address)
	var lookup *net.DNSError
	if !errors.As(err, &lookup) {
		return conn, err
	}
	if direct, directErr := d.direct.DialContext(ctx, network, address); directErr == nil {
		return direct, nil
	}
	return nil, err
}

// HTTPClient is http.DefaultClient with githubDialer under it.
var HTTPClient = &http.Client{Transport: githubTransport(http.DefaultTransport.(*http.Transport).Clone())}

// sessionHTTPClient is the official client's own default with githubDialer under
// it. That client takes no dialer, only a whole HTTP client.
func sessionHTTPClient() *retryablehttp.Client {
	client := retryablehttp.NewClient()
	githubTransport(client.HTTPClient.Transport.(*http.Transport))
	return client
}

func githubTransport(transport *http.Transport) *http.Transport {
	transport.DialContext = githubDialer.DialContext
	return transport
}
