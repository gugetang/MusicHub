package main

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

// LX 自定义源脚本运行器：兼容 lx-music 自定义源协议（globalThis.lx）
// 设置里填脚本 URL（如 https://raw.githubusercontent.com/pdone/lx-music-source/main/changqing/latest.js），
// 聚合搜索播放时用脚本解析播放链接。

var lxSourceMap = map[string]string{
	"netease": "wy", "qq": "tx", "kugou": "kg", "kuwo": "kw", "migu": "mg",
}

type lxRunner struct {
	mu      sync.Mutex
	script  string
	vm      *goja.Runtime
	handler goja.Callable
	sources map[string]bool
}

var lx = &lxRunner{}

func fetchLXScript(scriptURL string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, scriptURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("音源脚本下载失败 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return string(data), err
}

// lxRequest 实现 lx.request(url, options, callback)
func lxRequest(vm *goja.Runtime) func(goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		urlStr := call.Argument(0).String()
		var opts map[string]any
		_ = vm.ExportTo(call.Argument(1), &opts)
		cb, _ := goja.AssertFunction(call.Argument(2))
		go func() {
			method := "GET"
			if m, ok := opts["method"].(string); ok && m != "" {
				method = strings.ToUpper(m)
			}
			var body io.Reader
			if b, ok := opts["body"].(string); ok && b != "" {
				body = strings.NewReader(b)
			}
			req, err := http.NewRequest(method, urlStr, body)
			if err != nil {
				_, _ = cb(goja.Undefined(), vm.ToValue(err.Error()), goja.Undefined())
				return
			}
			req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120 Safari/537.36")
			if headers, ok := opts["headers"].(map[string]any); ok {
				for k, v := range headers {
					req.Header.Set(k, fmt.Sprint(v))
				}
			}
			client := &http.Client{Timeout: 15 * time.Second}
			resp, err := client.Do(req)
			if err != nil {
				_, _ = cb(goja.Undefined(), vm.ToValue(err.Error()), goja.Undefined())
				return
			}
			defer resp.Body.Close()
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			text := string(data)
			var bodyVal goja.Value
			if v, err := vm.RunString("(" + text + ")"); err == nil && strings.HasPrefix(strings.TrimSpace(text), "{") {
				bodyVal = v
			} else {
				bodyVal = vm.ToValue(text)
			}
			res := vm.NewObject()
			_ = res.Set("statusCode", resp.StatusCode)
			_ = res.Set("statusMessage", resp.Status)
			_ = res.Set("body", bodyVal)
			_, _ = cb(goja.Undefined(), goja.Null(), res)
		}()
		return goja.Undefined()
	}
}

func (r *lxRunner) load(scriptURL string) error {
	script, err := fetchLXScript(scriptURL)
	if err != nil {
		return err
	}
	return r.loadScript(script)
}

func (r *lxRunner) loadScript(script string) error {
	if script == r.script && r.handler != nil {
		return nil
	}
	vm := goja.New()
	// Promise 需要事件循环：用 goja 的 Promise + 手动等待（脚本 musicUrl 多为同步返回 Promise.resolve）
	lxObj := vm.NewObject()
	eventNames := vm.NewObject()
	_ = eventNames.Set("inited", "inited")
	_ = eventNames.Set("request", "request")
	_ = eventNames.Set("updateAlert", "updateAlert")
	_ = lxObj.Set("EVENT_NAMES", eventNames)
	_ = lxObj.Set("request", lxRequest(vm))
	_ = lxObj.Set("on", func(call goja.FunctionCall) goja.Value {
		if call.Argument(0).String() == "request" {
			if fn, ok := goja.AssertFunction(call.Argument(1)); ok {
				r.handler = fn
			}
		}
		return goja.Undefined()
	})
	_ = lxObj.Set("send", func(call goja.FunctionCall) goja.Value {
		if call.Argument(0).String() == "inited" {
			var info map[string]any
			_ = vm.ExportTo(call.Argument(1), &info)
			r.sources = map[string]bool{}
			if srcs, ok := info["sources"].(map[string]any); ok {
				for k := range srcs {
					r.sources[k] = true
				}
			}
		}
		return goja.Undefined()
	})
	_ = vm.Set("lx", lxObj)
	_, _ = vm.RunString("globalThis.lx = lx; var console = {log: function(){}, error: function(){}, warn: function(){}};")
	if _, err := vm.RunString(script); err != nil {
		return fmt.Errorf("音源脚本运行失败: %v", err)
	}
	// 等待 inited（脚本可能异步检查更新）
	for i := 0; i < 50 && len(r.sources) == 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if r.handler == nil {
		return fmt.Errorf("音源脚本未注册 request 处理器")
	}
	r.script = script
	r.vm = vm
	return nil
}

// resolveLX 用 LX 音源脚本解析播放链接
func resolveLX(scriptURL, source, id string) (string, error) {
	lxSrc, ok := lxSourceMap[source]
	if !ok {
		lxSrc = source
	}
	lx.mu.Lock()
	defer lx.mu.Unlock()
	if err := lx.load(scriptURL); err != nil {
		return "", err
	}
	return lx.callMusicURL(lxSrc, id)
}

func (r *lxRunner) callMusicURL(lxSrc, id string) (string, error) {
	vm := r.vm
	musicInfo := vm.NewObject()
	_ = musicInfo.Set("songmid", id)
	_ = musicInfo.Set("hash", id)
	_ = musicInfo.Set("id", id)
	info := vm.NewObject()
	_ = info.Set("musicInfo", musicInfo)
	_ = info.Set("type", "320k")
	arg := vm.NewObject()
	_ = arg.Set("source", lxSrc)
	_ = arg.Set("action", "musicUrl")
	_ = arg.Set("info", info)
	val, err := r.handler(goja.Undefined(), arg)
	if err != nil {
		return "", fmt.Errorf("音源解析失败: %v", err)
	}
	// Promise: 等待 then
	if obj := val.ToObject(vm); obj != nil {
		if then, ok := goja.AssertFunction(obj.Get("then")); ok {
			done := make(chan string, 1)
			errCh := make(chan error, 1)
			onOK := vm.ToValue(func(call goja.FunctionCall) goja.Value {
				done <- call.Argument(0).String()
				return goja.Undefined()
			})
			onErr := vm.ToValue(func(call goja.FunctionCall) goja.Value {
				errCh <- fmt.Errorf("%v", call.Argument(0))
				return goja.Undefined()
			})
			if _, err := then(obj, onOK, onErr); err != nil {
				return "", err
			}
			select {
			case u := <-done:
				if strings.HasPrefix(u, "http") {
					return u, nil
				}
				return "", fmt.Errorf("音源未返回播放链接: %s", u)
			case err := <-errCh:
				return "", err
			case <-time.After(15 * time.Second):
				return "", fmt.Errorf("音源解析超时")
			}
		}
	}
	u := val.String()
	if strings.HasPrefix(u, "http") {
		return u, nil
	}
	return "", fmt.Errorf("音源未返回播放链接")
}

// resolveLXScript 用已保存的音源脚本内容解析
func resolveLXScript(script, source, id string) (string, error) {
	lxSrc, ok := lxSourceMap[source]
	if !ok {
		lxSrc = source
	}
	lx.mu.Lock()
	defer lx.mu.Unlock()
	if err := lx.loadScript(script); err != nil {
		return "", err
	}
	return lx.callMusicURL(lxSrc, id)
}
