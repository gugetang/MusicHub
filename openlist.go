package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

// OpenList 是用户自配地址，可能在局域网，因此不做公网 IP 校验（与任意 URL
// 出站的 SSRF 防护区分）；但路径必须限制在 openlist_root 内，响应大小受限。
type OpenListClient struct {
	mu       sync.Mutex
	baseURL  string
	username string
	password string
	root     string
	token    string
	http     *http.Client
}

func newOpenListClient() *OpenListClient {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &OpenListClient{http: &http.Client{
		Transport: transport,
		Timeout:   60 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("重定向次数过多")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("重定向到不允许的协议")
			}
			if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}}
}

func (c *OpenListClient) configure(baseURL, username, password, root string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if c.baseURL != baseURL || c.username != username || c.password != password {
		c.token = ""
	}
	c.baseURL, c.username, c.password = baseURL, username, password
	c.root = normalizeOpenListRoot(root)
}

func normalizeOpenListRoot(root string) string {
	root = strings.TrimSpace(root)
	if root == "" {
		return "/"
	}
	if !strings.HasPrefix(root, "/") {
		root = "/" + root
	}
	return path.Clean(root)
}

// confineOpenListPath 把 p 清理为绝对路径并校验在 root 内；root="/" 时任意绝对路径可用。
// ".." 逃逸在 Clean 后会被前缀校验挡住。
func confineOpenListPath(root, p string) (string, error) {
	root = normalizeOpenListRoot(root)
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("路径无效")
	}
	p = strings.TrimSpace(p)
	if p == "" {
		p = root
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = path.Clean(p)
	if root == "/" || p == root || strings.HasPrefix(p, root+"/") {
		return p, nil
	}
	return "", fmt.Errorf("路径超出 OpenList 根目录 %s", root)
}

// listPathForRequest 列表专用：前端初始路径是 "/"，请求 root 的祖先路径时映射到
// root（不泄露 root 外内容，又不锁死现有前端）；其它 root 外路径仍拒绝。
func listPathForRequest(root, p string) (string, error) {
	root = normalizeOpenListRoot(root)
	cleaned, err := confineOpenListPath("/", p) // 只清理不限制
	if err != nil {
		return "", err
	}
	if root == "/" || cleaned == root || strings.HasPrefix(cleaned, root+"/") {
		return cleaned, nil
	}
	if cleaned == "/" || strings.HasPrefix(root, cleaned+"/") {
		return root, nil
	}
	return "", fmt.Errorf("路径超出 OpenList 根目录 %s", root)
}

func (c *OpenListClient) loginLocked() error {
	if c.baseURL == "" {
		return fmt.Errorf("未配置 OpenList 地址")
	}
	if _, err := validateOutboundURL(c.baseURL); err != nil {
		return fmt.Errorf("OpenList 地址无效: %v", err)
	}
	body, _ := json.Marshal(map[string]string{"username": c.username, "password": c.password})
	resp, err := c.http.Post(c.baseURL+"/api/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := readAllLimited(resp.Body, 1<<20)
	if err != nil {
		return err
	}
	var out struct {
		Code int `json:"code"`
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return err
	}
	if out.Code != 200 || out.Data.Token == "" {
		return fmt.Errorf("OpenList 登录失败: %s", out.Message)
	}
	c.token = out.Data.Token
	return nil
}

func (c *OpenListClient) post(path string, payload any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if c.token == "" {
			if err := c.loginLocked(); err != nil {
				return nil, err
			}
		}
		body, _ := json.Marshal(payload)
		req, err := http.NewRequest(http.MethodPost, c.baseURL+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", c.token)
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		data, err := readAllLimited(resp.Body, 8<<20)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var out struct {
			Code    int             `json:"code"`
			Data    json.RawMessage `json:"data"`
			Message string          `json:"message"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, fmt.Errorf("OpenList 响应解析失败")
		}
		if out.Code == 401 && attempt == 0 {
			c.token = ""
			continue
		}
		if out.Code != 200 {
			return nil, fmt.Errorf("OpenList: %s", out.Message)
		}
		return out.Data, nil
	}
	return nil, fmt.Errorf("OpenList 鉴权失败")
}

type OLItem struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

func (c *OpenListClient) list(p string) ([]OLItem, error) {
	c.mu.Lock()
	root := c.root
	c.mu.Unlock()
	cleaned, err := listPathForRequest(root, p)
	if err != nil {
		return nil, err
	}
	data, err := c.post("/api/fs/list", map[string]any{"path": cleaned, "page": 1, "per_page": 0, "refresh": false})
	if err != nil {
		return nil, err
	}
	var out struct {
		Content []struct {
			Name  string `json:"name"`
			Size  int64  `json:"size"`
			IsDir bool   `json:"is_dir"`
		} `json:"content"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	items := []OLItem{}
	for _, it := range out.Content {
		// 条目名来自服务端，拼路径后仍须在 root 内（防恶意/异常条目名带 ..）
		child, err := confineOpenListPath(root, strings.TrimRight(cleaned, "/")+"/"+it.Name)
		if err != nil {
			continue
		}
		items = append(items, OLItem{Name: it.Name, Path: child, IsDir: it.IsDir, Size: it.Size})
	}
	return items, nil
}

func (c *OpenListClient) rawURL(p string) (string, error) {
	c.mu.Lock()
	root := c.root
	c.mu.Unlock()
	cleaned, err := confineOpenListPath(root, p)
	if err != nil {
		return "", err
	}
	data, err := c.post("/api/fs/get", map[string]any{"path": cleaned})
	if err != nil {
		return "", err
	}
	var out struct {
		RawURL string `json:"raw_url"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", err
	}
	if out.RawURL == "" {
		return "", fmt.Errorf("OpenList 未返回直链")
	}
	if _, err := validateOutboundURL(out.RawURL); err != nil {
		return "", fmt.Errorf("OpenList 直链无效: %v", err)
	}
	return out.RawURL, nil
}

// stream 代理直链，转发 Range。直链由用户自己的 OpenList 返回，可能指向
// 局域网存储，故不做公网校验；但协议限 http/https、转发字节有上限。
func (c *OpenListClient) stream(w http.ResponseWriter, r *http.Request, p string) {
	raw, err := c.rawURL(p)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, raw, nil)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	for _, h := range []string{"Range", "If-Range"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
				return fmt.Errorf("重定向不允许")
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		writeJSON(w, 502, map[string]string{"error": fmt.Sprintf("OpenList 直链 HTTP %d", resp.StatusCode)})
		return
	}
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", contentTypeFor(pathExt(p)))
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, maxProxyBytes))
}

func pathExt(p string) string {
	if i := strings.LastIndex(p, "."); i >= 0 {
		return p[i:]
	}
	return ""
}

// upload 上传文件到 OpenList（PUT /api/fs/put，File-Path 头），目标须在 root 内
func (c *OpenListClient) upload(destPath string, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cleaned, err := confineOpenListPath(c.root, destPath)
	if err != nil {
		return err
	}
	for attempt := 0; attempt < 2; attempt++ {
		if c.token == "" {
			if err := c.loginLocked(); err != nil {
				return err
			}
		}
		req, err := http.NewRequest(http.MethodPut, c.baseURL+"/api/fs/put", bytes.NewReader(data))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", c.token)
		req.Header.Set("File-Path", cleaned)
		req.Header.Set("Content-Length", fmt.Sprint(len(data)))
		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		body, err := readAllLimited(resp.Body, 1<<20)
		resp.Body.Close()
		if err != nil {
			return err
		}
		var out struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return fmt.Errorf("OpenList 上传响应解析失败")
		}
		if out.Code == 401 && attempt == 0 {
			c.token = ""
			continue
		}
		if out.Code != 200 {
			return fmt.Errorf("OpenList 上传失败: %s", out.Message)
		}
		return nil
	}
	return fmt.Errorf("OpenList 鉴权失败")
}
