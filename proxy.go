package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// ---- 安全出站 HTTP（SSRF 防护）----
//
// 任意 URL 出站（/api/proxy、下载 stream、LX lx.request、LX 脚本 URL、
// resolve 模板及其返回 URL）统一走这里：
//   - 只允许 http/https，拒绝 userinfo 与空 host；
//   - 拨号前解析域名，只拨校验过的公网 IP（防 DNS rebinding：解析与拨号
//     用同一批 IP，不再二次解析）；TLS ServerName 仍为原域名（Transport 按
//     URL host 做证书校验，DialContext 内部换 IP 不影响）；
//   - 重定向逐跳走同一 DialContext 校验，跨 host 时剥离 Authorization/Cookie；
//   - 连接/TLS/响应头超时齐全，不用环境代理（Proxy=nil，避免绕过校验）。
//
// 例外：OpenList 是用户自配地址、可能在局域网，不走公网校验（见 openlist.go）；
// 固定官方 API（搜索/歌词/MV/发现）host 写死在代码里，但同样走安全拨号，
// 官方域名本就是公网，不受影响。
//
// 注意：若服务器 DNS 是 fake-IP 类代理（把域名解析成 198.18.x.x 等假 IP），
// IP 校验看到的是假 IP，SSRF 防护会被代理层绕过——这是部署层问题，代码无法区分。
// 因此这里不封 198.18.0.0/15（benchmarking 段，fake-IP 常用），只封任务要求
// 的 loopback/private/link-local/multicast/unspecified 及明显非公网段。

var errBlockedOutbound = errors.New("目标地址不允许访问（内网/保留地址）")

// 非公网前缀（netip 的 IsPrivate 只含 RFC1918+ULA，这里补齐其余保留段）
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // 本网络
	netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT 共享地址
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF 协议分配
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // 保留（含广播）
	netip.MustParsePrefix("2001:db8::/32"),   // 文档
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64（可内嵌私网 v4）
	netip.MustParsePrefix("64:ff9b:1::/48"),  // 本地 NAT64
}

func isPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap() // ::ffff:127.0.0.1 归一化后再判
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// validateOutboundURL 校验任意 URL 的基本形态（不做 DNS，IP 在拨号时校验）
func validateOutboundURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("URL 无效: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("只允许 http/https URL")
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("URL 缺少主机名")
	}
	if u.User != nil {
		return nil, fmt.Errorf("URL 不允许包含用户信息")
	}
	return u, nil
}

type ipResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

type outboundOptions struct {
	timeout time.Duration // 整体超时，0=不限（流式代理用）
	// 以下仅供测试注入，生产路径恒为 nil/默认解析器
	resolver ipResolver
	dialTCP  func(ctx context.Context, network, addr string) (net.Conn, error)
}

func newOutboundClient(opts outboundOptions) *http.Client {
	resolver := opts.resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	dialTCP := opts.dialTCP
	if dialTCP == nil {
		dialTCP = dialer.DialContext
	}
	transport := &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			var ips []netip.Addr
			if ip, err := netip.ParseAddr(host); err == nil {
				ips = []netip.Addr{ip}
			} else {
				lookupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				addrs, err := resolver.LookupIPAddr(lookupCtx, host)
				cancel()
				if err != nil {
					return nil, err
				}
				for _, a := range addrs {
					if ip, ok := netip.AddrFromSlice(a.IP); ok {
						ips = append(ips, ip)
					}
				}
			}
			var lastErr error
			tried := 0
			for _, ip := range ips {
				if !isPublicIP(ip) {
					continue
				}
				tried++
				conn, err := dialTCP(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
			}
			if tried == 0 {
				return nil, fmt.Errorf("%w: %s", errBlockedOutbound, host)
			}
			return nil, lastErr
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   opts.timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("重定向次数过多")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("重定向到不允许的协议: %s", req.URL.Scheme)
			}
			if req.URL.Hostname() == "" || req.URL.User != nil {
				return fmt.Errorf("重定向 URL 无效")
			}
			// 跨 host 不带凭据类请求头（Go 只自动剥 Authorization，Cookie/自定义需手动）
			if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}
}

// safeHTTPClient 任意 URL 出站用；timeout=0 表示流式不限整体时长（靠响应头超时+字节上限兜底）
func safeHTTPClient(timeout time.Duration) *http.Client {
	return newOutboundClient(outboundOptions{timeout: timeout})
}

// readAllLimited 读至多 limit 字节，超限明确报错而不是静默截断
func readAllLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("响应超过大小上限 %d 字节", limit)
	}
	return data, nil
}

const maxProxyBytes = 1 << 30 // 单次代理转发上限 1GB，超限断开（客户端可 Range 续传）

// 音频代理：解析出的 http 直链在 https 页面会被浏览器拦截，统一走服务端转发
func registerProxyHandlers(mux *http.ServeMux, app *App) {
	mux.HandleFunc("/api/proxy", app.requireUser(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		target := r.URL.Query().Get("url")
		if _, err := validateOutboundURL(target); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, target, nil)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120 Safari/537.36")
		for _, h := range []string{"Range", "If-Range"} {
			if v := r.Header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}
		resp, err := safeHTTPClient(0).Do(req)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			writeJSON(w, 502, map[string]string{"error": fmt.Sprintf("上游 HTTP %d", resp.StatusCode)})
			return
		}
		for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
			if v := resp.Header.Get(h); v != "" {
				w.Header().Set(h, v)
			}
		}
		if ct := w.Header().Get("Content-Type"); ct == "" || strings.Contains(ct, "text/html") {
			w.Header().Set("Content-Type", "audio/mpeg")
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, maxProxyBytes))
	}))
}
