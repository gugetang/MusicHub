package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type OpenListClient struct {
	mu       sync.Mutex
	baseURL  string
	username string
	password string
	token    string
	http     *http.Client
}

func newOpenListClient() *OpenListClient {
	return &OpenListClient{http: &http.Client{Timeout: 30 * time.Second}}
}

func (c *OpenListClient) configure(baseURL, username, password string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	baseURL = strings.TrimRight(baseURL, "/")
	if c.baseURL != baseURL || c.username != username || c.password != password {
		c.token = ""
	}
	c.baseURL, c.username, c.password = baseURL, username, password
}

func (c *OpenListClient) loginLocked() error {
	if c.baseURL == "" {
		return fmt.Errorf("未配置 OpenList 地址")
	}
	body, _ := json.Marshal(map[string]string{"username": c.username, "password": c.password})
	resp, err := c.http.Post(c.baseURL+"/api/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out struct {
		Code int `json:"code"`
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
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
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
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

func (c *OpenListClient) list(path string) ([]OLItem, error) {
	if path == "" {
		path = "/"
	}
	data, err := c.post("/api/fs/list", map[string]any{"path": path, "page": 1, "per_page": 0, "refresh": false})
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
		p := strings.TrimRight(path, "/") + "/" + it.Name
		items = append(items, OLItem{Name: it.Name, Path: p, IsDir: it.IsDir, Size: it.Size})
	}
	return items, nil
}

func (c *OpenListClient) rawURL(path string) (string, error) {
	data, err := c.post("/api/fs/get", map[string]any{"path": path})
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
	return out.RawURL, nil
}

// stream 代理直链，转发 Range
func (c *OpenListClient) stream(w http.ResponseWriter, r *http.Request, path string) {
	raw, err := c.rawURL(path)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, raw, nil)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", contentTypeFor(pathExt(path)))
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func pathExt(p string) string {
	if i := strings.LastIndex(p, "."); i >= 0 {
		return p[i:]
	}
	return ""
}

// upload 上传文件到 OpenList（PUT /api/fs/put，File-Path 头）
func (c *OpenListClient) upload(destPath string, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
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
		req.Header.Set("File-Path", destPath)
		req.Header.Set("Content-Length", fmt.Sprint(len(data)))
		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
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
