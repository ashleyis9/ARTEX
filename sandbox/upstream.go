package sandbox

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	xproxy "golang.org/x/net/proxy"
)

// ParseUpstreamProxy parses an upstream egress proxy address: http://, https://
// or socks5:// with optional user:pass. It is used for ARTEX_EGRESS_UPSTREAM.
func ParseUpstreamProxy(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errors.New("upstream proxy is not a valid URL")
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	default:
		return nil, errors.New("upstream proxy must use http://, https:// or socks5://")
	}
	return u, nil
}

// DialViaUpstreamProxy opens a connection to addr (host:port) through the
// upstream proxy u: HTTP/HTTPS proxies get a CONNECT tunnel, SOCKS5 proxies a
// SOCKS5 CONNECT.
func DialViaUpstreamProxy(ctx context.Context, u *url.URL, network, addr string) (net.Conn, error) {
	if u == nil {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	switch u.Scheme {
	case "socks5", "socks5h":
		var auth *xproxy.Auth
		if u.User != nil {
			pass, _ := u.User.Password()
			auth = &xproxy.Auth{User: u.User.Username(), Password: pass}
		}
		d, err := xproxy.SOCKS5("tcp", u.Host, auth, xproxy.Direct)
		if err != nil {
			return nil, errors.New("upstream egress proxy: " + err.Error())
		}
		if cd, ok := d.(xproxy.ContextDialer); ok {
			return cd.DialContext(ctx, network, addr)
		}
		return d.Dial(network, addr)
	case "http", "https":
		d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", u.Host)
		if err != nil {
			return nil, errors.New("upstream egress proxy: cannot connect")
		}
		req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{}}
		if u.User != nil {
			pass, _ := u.User.Password()
			req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+pass)))
		}
		if err := req.Write(conn); err != nil {
			conn.Close()
			return nil, errors.New("upstream egress proxy: CONNECT failed")
		}
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, req)
		if err != nil {
			conn.Close()
			return nil, errors.New("upstream egress proxy: CONNECT failed")
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			conn.Close()
			return nil, errors.New("upstream egress proxy: CONNECT refused with status " + strconv.Itoa(resp.StatusCode))
		}
		_ = conn.SetDeadline(time.Time{})
		if br.Buffered() > 0 {
			return &upstreamBufferedConn{Conn: conn, r: br}, nil
		}
		return conn, nil
	default:
		return nil, errors.New("unsupported upstream proxy scheme")
	}
}

// upstreamBufferedConn returns bytes a bufio.Reader read past the CONNECT response first.
type upstreamBufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *upstreamBufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
