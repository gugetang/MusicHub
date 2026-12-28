package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/eventloop"
)

// LX 自定义源脚本运行器：兼容 lx-music 自定义源协议（globalThis.lx）
// 设置里填脚本 URL 或上传 .js 文件，聚合搜索播放时用脚本解析播放链接。

var lxSourceMap = map[string]string{
	"netease": "wy", "qq": "tx", "kugou": "kg", "kuwo": "kw", "migu": "mg",
}

type lxRunner struct {
	mu      sync.Mutex
	script  string
	loop    *eventloop.EventLoop
	vm      *goja.Runtime
	handler goja.Callable
	sources map[string]bool
}

var lx = &lxRunner{}

var lxSongName, lxSongSinger string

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
	if r.loop != nil {
		r.loop.Stop()
	}
	r.handler = nil
	r.sources = nil
	loop := eventloop.NewEventLoop()
	r.loop = loop
	loop.Start()
	done := make(chan error, 1)
	loop.RunOnLoop(func(vm *goja.Runtime) {
		r.vm = vm
		lxObj := vm.NewObject()
		eventNames := vm.NewObject()
		_ = eventNames.Set("inited", "inited")
		_ = eventNames.Set("request", "request")
		_ = eventNames.Set("updateAlert", "updateAlert")
		_ = lxObj.Set("EVENT_NAMES", eventNames)
		_ = lxObj.Set("request", r.lxRequest())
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
		// lx.utils: crypto / buffer（lx-music 自定义源协议）
		utils := vm.NewObject()
		cryptoObj := vm.NewObject()
		_ = cryptoObj.Set("md5", func(call goja.FunctionCall) goja.Value {
			h := md5.Sum([]byte(call.Argument(0).String()))
			return vm.ToValue(hex.EncodeToString(h[:]))
		})
		_ = cryptoObj.Set("aesEncrypt", func(call goja.FunctionCall) goja.Value {
			data := []byte(call.Argument(0).String())
			mode := call.Argument(1).String()
			key := []byte(call.Argument(2).String())
			iv := []byte(call.Argument(3).String())
			block, err := aes.NewCipher(key)
			if err != nil {
				panic(vm.NewGoError(err))
			}
			pad := aes.BlockSize - len(data)%aes.BlockSize
			for i := 0; i < pad; i++ {
				data = append(data, byte(pad))
			}
			out := make([]byte, len(data))
			if strings.Contains(mode, "ecb") {
				for i := 0; i < len(data); i += aes.BlockSize {
					block.Encrypt(out[i:i+aes.BlockSize], data[i:i+aes.BlockSize])
				}
			} else {
				cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, data)
			}
			// 返回 Buffer 兼容对象：toString('base64'|'hex')
			obj := vm.NewObject()
			_ = obj.Set("toString", func(c goja.FunctionCall) goja.Value {
				if c.Argument(0).String() == "hex" {
					return vm.ToValue(hex.EncodeToString(out))
				}
				return vm.ToValue(base64.StdEncoding.EncodeToString(out))
			})
			return obj
		})
		_ = utils.Set("crypto", cryptoObj)
		bufferObj := vm.NewObject()
		_ = bufferObj.Set("bufToString", func(call goja.FunctionCall) goja.Value {
			return vm.ToValue(call.Argument(0).String())
		})
		_ = bufferObj.Set("from", func(call goja.FunctionCall) goja.Value {
			obj := vm.NewObject()
			str := call.Argument(0).String()
			_ = obj.Set("toString", func(c goja.FunctionCall) goja.Value { return vm.ToValue(str) })
			return obj
		})
		_ = utils.Set("buffer", bufferObj)
		_ = lxObj.Set("utils", utils)
		_ = vm.Set("lx", lxObj)
		_, _ = vm.RunString("globalThis.lx = lx; var console = {log: function(){}, error: function(){}, warn: function(){}};")
		_, err := vm.RunString(script)
		done <- err
	})
	if err := <-done; err != nil {
		return fmt.Errorf("音源脚本运行失败: %v", err)
	}
	for i := 0; i < 50 && len(r.sources) == 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if r.handler == nil {
		return fmt.Errorf("音源脚本未注册 request 处理器")
	}
	r.script = script
	return nil
}

// lxRequest 实现 lx.request(url, options, callback)，回调在事件循环线程执行
func (r *lxRunner) lxRequest() func(goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		urlStr := call.Argument(0).String()
		var opts map[string]any
		_ = r.vm.ExportTo(call.Argument(1), &opts)
		cb, _ := goja.AssertFunction(call.Argument(2))
		go func() {
			method := "GET"
			if m, ok := opts["method"].(string); ok && m != "" {
				method = strings.ToUpper(m)
			}
			var body io.Reader
			if b, ok := opts["body"].(string); ok && b != "" {
				body = strings.NewReader(b)
			} else if form, ok := opts["form"].(map[string]any); ok {
				vals := url.Values{}
				for k, v := range form {
					vals.Set(k, fmt.Sprint(v))
				}
				body = strings.NewReader(vals.Encode())
				if method == "GET" {
					method = "POST"
				}
			}
			req, err := http.NewRequest(method, urlStr, body)
			if err != nil {
				r.loop.RunOnLoop(func(vm *goja.Runtime) {
					_, _ = cb(goja.Undefined(), vm.ToValue(err.Error()), goja.Undefined())
				})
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
				r.loop.RunOnLoop(func(vm *goja.Runtime) {
					_, _ = cb(goja.Undefined(), vm.ToValue(err.Error()), goja.Undefined())
				})
				return
			}
			defer resp.Body.Close()
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			text := string(data)
			status := resp.StatusCode
			statusText := resp.Status
			r.loop.RunOnLoop(func(vm *goja.Runtime) {
				var bodyVal goja.Value
				trimmed := strings.TrimSpace(text)
				if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
					if v, err := vm.RunString("(" + text + ")"); err == nil {
						bodyVal = v
					}
				}
				if bodyVal == nil {
					bodyVal = vm.ToValue(text)
				}
				res := vm.NewObject()
				_ = res.Set("statusCode", status)
				_ = res.Set("statusMessage", statusText)
				_ = res.Set("body", bodyVal)
				_, _ = cb(goja.Undefined(), goja.Null(), res)
			})
		}()
		return goja.Undefined()
	}
}

func (r *lxRunner) callMusicURL(lxSrc, id string) (string, error) {
	done := make(chan string, 1)
	errCh := make(chan error, 1)
	r.loop.RunOnLoop(func(vm *goja.Runtime) {
		musicInfo := vm.NewObject()
		_ = musicInfo.Set("songmid", id)
		_ = musicInfo.Set("hash", id)
		_ = musicInfo.Set("id", id)
		_ = musicInfo.Set("name", lxSongName)
		_ = musicInfo.Set("singer", lxSongSinger)
		_ = musicInfo.Set("albumName", "")
		_ = musicInfo.Set("interval", "")
		_ = musicInfo.Set("img", "")
		types := vm.NewArray()
		_ = musicInfo.Set("types", types)
		_ = musicInfo.Set("_types", vm.NewObject())
		info := vm.NewObject()
		_ = info.Set("musicInfo", musicInfo)
		_ = info.Set("type", "320k")
		arg := vm.NewObject()
		_ = arg.Set("source", lxSrc)
		_ = arg.Set("action", "musicUrl")
		_ = arg.Set("info", info)
		val, err := r.handler(goja.Undefined(), arg)
		if err != nil {
			errCh <- fmt.Errorf("音源解析失败: %v", err)
			return
		}
		if obj := val.ToObject(vm); obj != nil {
			if then, ok := goja.AssertFunction(obj.Get("then")); ok {
				onOK := vm.ToValue(func(call goja.FunctionCall) goja.Value {
					done <- call.Argument(0).String()
					return goja.Undefined()
				})
				onErr := vm.ToValue(func(call goja.FunctionCall) goja.Value {
					errCh <- fmt.Errorf("%v", call.Argument(0))
					return goja.Undefined()
				})
				if _, err := then(obj, onOK, onErr); err != nil {
					errCh <- err
				}
				return
			}
		}
		done <- val.String()
	})
	select {
	case u := <-done:
		if strings.HasPrefix(u, "http") {
			return u, nil
		}
		return "", fmt.Errorf("音源未返回播放链接: %s", u)
	case err := <-errCh:
		return "", err
	case <-time.After(30 * time.Second):
		return "", fmt.Errorf("音源解析超时")
	}
}

// resolveLX 用 LX 音源脚本 URL 解析播放链接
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
