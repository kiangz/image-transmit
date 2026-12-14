package tlsclientconfig

import (
	"context"
	"crypto/tls"
	"io/ioutil"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/docker/go-connections/sockets"
	"github.com/docker/go-connections/tlsconfig"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

type proxyContextKey struct{}

// WithProxy attaches a proxy to ctx. Registry clients created with this
// context route all their requests (including authentication) through it.
func WithProxy(ctx context.Context, proxy *url.URL) context.Context {
	return context.WithValue(ctx, proxyContextKey{}, proxy)
}

// ProxyFromContext returns the proxy attached by WithProxy, or nil.
func ProxyFromContext(ctx context.Context) *url.URL {
	if ctx == nil {
		return nil
	}
	proxy, _ := ctx.Value(proxyContextKey{}).(*url.URL)
	return proxy
}

type hostsContextKey struct{}

// WithHosts attaches a hosts mapping to ctx. Registry clients created with this
// context connect to the mapped address for the mapped hosts, the Host header
// keeps the original name.
func WithHosts(ctx context.Context, hosts map[string]string) context.Context {
	if len(hosts) == 0 {
		return ctx
	}
	return context.WithValue(ctx, hostsContextKey{}, hosts)
}

// HostsFromContext returns the hosts mapping attached by WithHosts, or nil.
func HostsFromContext(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	hosts, _ := ctx.Value(hostsContextKey{}).(map[string]string)
	return hosts
}

// NewHostsTransport wraps base so that requests to a mapped host connect to its
// mapped address, like an entry in the hosts file does.
func NewHostsTransport(base http.RoundTripper, hosts map[string]string) http.RoundTripper {
	if len(hosts) == 0 {
		return base
	}
	return &hostsTransport{base: base, hosts: hosts}
}

type hostsTransport struct {
	base  http.RoundTripper
	hosts map[string]string
}

func (t *hostsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	addr, ok := mapHost(t.hosts, req.URL.Host)
	if !ok {
		return t.base.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	clone.URL.Host = addr
	if clone.Host == "" {
		clone.Host = req.URL.Host
	}
	return t.base.RoundTrip(clone)
}

// mapHost looks addr(host or host:port) up in hosts, a mapping without port
// keeps the port of the request.
func mapHost(hosts map[string]string, addr string) (string, bool) {
	if addr == "" {
		return "", false
	}
	host, port := addr, ""
	if h, p, err := net.SplitHostPort(addr); err == nil {
		host, port = h, p
	}
	mapped, ok := hosts[strings.ToLower(addr)]
	if !ok {
		mapped, ok = hosts[strings.ToLower(host)]
	}
	if !ok {
		return "", false
	}
	if _, _, err := net.SplitHostPort(mapped); err == nil || port == "" {
		return mapped, true
	}
	return net.JoinHostPort(mapped, port), true
}

// SetupCertificates opens all .crt, .cert, and .key files in dir and appends / loads certs and key pairs as appropriate to tlsc
func SetupCertificates(dir string, tlsc *tls.Config) error {
	logrus.Debugf("Looking for TLS certificates and private keys in %s", dir)
	fs, err := ioutil.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		if os.IsPermission(err) {
			logrus.Debugf("Skipping scan of %s due to permission error: %v", dir, err)
			return nil
		}
		return err
	}

	for _, f := range fs {
		fullPath := filepath.Join(dir, f.Name())
		if strings.HasSuffix(f.Name(), ".crt") {
			logrus.Debugf(" crt: %s", fullPath)
			data, err := ioutil.ReadFile(fullPath)
			if err != nil {
				if os.IsNotExist(err) {
					// Dangling symbolic link?
					// Race with someone who deleted the
					// file after we read the directory's
					// list of contents?
					logrus.Warnf("error reading certificate %q: %v", fullPath, err)
					continue
				}
				return err
			}
			if tlsc.RootCAs == nil {
				systemPool, err := tlsconfig.SystemCertPool()
				if err != nil {
					return errors.Wrap(err, "unable to get system cert pool")
				}
				tlsc.RootCAs = systemPool
			}
			tlsc.RootCAs.AppendCertsFromPEM(data)
		}
		if strings.HasSuffix(f.Name(), ".cert") {
			certName := f.Name()
			keyName := certName[:len(certName)-5] + ".key"
			logrus.Debugf(" cert: %s", fullPath)
			if !hasFile(fs, keyName) {
				return errors.Errorf("missing key %s for client certificate %s. Note that CA certificates should use the extension .crt", keyName, certName)
			}
			cert, err := tls.LoadX509KeyPair(filepath.Join(dir, certName), filepath.Join(dir, keyName))
			if err != nil {
				return err
			}
			tlsc.Certificates = append(tlsc.Certificates, cert)
		}
		if strings.HasSuffix(f.Name(), ".key") {
			keyName := f.Name()
			certName := keyName[:len(keyName)-4] + ".cert"
			logrus.Debugf(" key: %s", fullPath)
			if !hasFile(fs, certName) {
				return errors.Errorf("missing client certificate %s for key %s", certName, keyName)
			}
		}
	}
	return nil
}

func hasFile(files []os.FileInfo, name string) bool {
	for _, f := range files {
		if f.Name() == name {
			return true
		}
	}
	return false
}

// NewTransport Creates a default transport
func NewTransport() *http.Transport {
	direct := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		DualStack: true,
	}
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         direct.DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		// TODO(dmcgowan): Call close idle connections when complete and use keep alive
		DisableKeepAlives: true,
	}
	if _, err := sockets.DialerFromEnvironment(direct); err != nil {
		logrus.Debugf("Can't execute DialerFromEnvironment: %v", err)
	}
	return tr
}
