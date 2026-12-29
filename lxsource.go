package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/eventloop"
)

// LX 自定义源脚本运行器：兼容 lx-music 自定义源协议（globalThis.lx）
// 设置里填脚本 URL 或上传 .js 文件，聚合搜索播放时用脚本解析播放链接。
//
// 并发/超时模型：resolve 持 lx.mu 串行执行；脚本加载与调用都有 watchdog，
// 超时用 goja Interrupt 打断 JS 死循环并把 runner 标记 broken，下次调用
// 重建事件循环——不会永久持锁。若脚本卡在原生 Go 函数里（Interrupt 打不断），
// 旧 loop 只 StopNoWait 放弃、不阻塞恢复（极端情况下泄漏一个 goroutine）。

var lxSourceMap = map[string]string{
	"netease": "wy", "qq": "tx", "kugou": "kg", "kuwo": "kw", "migu": "mg",
}

const (
	lxMaxScript   = 4 << 20
	lxMaxResponse = 8 << 20
	lxMaxReqBody  = 1 << 20
)

// var 而非常量：仅供测试缩短等待，生产不改
var (
	lxLoadTimeout = 10 * time.Second
	lxCallTimeout = 30 * time.Second
)

type lxRunner struct {
	mu      sync.Mutex
	script  string
	loop    *eventloop.EventLoop
	vm      atomic.Pointer[goja.Runtime]
	broken  bool
	stateMu sync.Mutex // 保护 handler/sources（事件循环线程写、调用线程读）
	handler goja.Callable
	sources map[string]bool
}

var lx = &lxRunner{}

func fetchLXScript(scriptURL string) (string, error) {
	if _, err := validateOutboundURL(scriptURL); err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodGet, scriptURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := safeHTTPClient(15 * time.Second).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("音源脚本下载失败 HTTP %d", resp.StatusCode)
	}
	data, err := readAllLimited(resp.Body, lxMaxScript)
	if err != nil {
		return "", fmt.Errorf("音源脚本过大: %v", err)
	}
	return string(data), nil
}

func (r *lxRunner) load(scriptURL string) error {
	script, err := fetchLXScript(scriptURL)
	if err != nil {
		return err
	}
	return r.loadScript(script)
}

func (r *lxRunner) getHandler() goja.Callable {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return r.handler
}

func (r *lxRunner) sourceCount() int {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return len(r.sources)
}

// invalidate 标记 runner 不可用，下次 loadScript 重建；不阻塞等待旧 loop
func (r *lxRunner) invalidate() {
	r.broken = true
	r.script = ""
	r.stateMu.Lock()
	r.handler = nil
	r.sources = nil
	r.stateMu.Unlock()
	if r.loop != nil {
		r.loop.StopNoWait()
		r.loop = nil
	}
}

func (r *lxRunner) loadScript(script string) error {
	if len(script) > lxMaxScript {
		return fmt.Errorf("音源脚本过大")
	}
	if script == r.script && !r.broken && r.getHandler() != nil {
		return nil
	}
	r.invalidate()
	r.broken = false
	loop := eventloop.NewEventLoop()
	r.loop = loop
	loop.Start()
	done := make(chan error, 1)
	loop.RunOnLoop(func(vm *goja.Runtime) {
		r.vm.Store(vm)
		lxObj := vm.NewObject()
		eventNames := vm.NewObject()
		_ = eventNames.Set("inited", "inited")
		_ = eventNames.Set("request", "request")
		_ = eventNames.Set("updateAlert", "updateAlert")
		_ = lxObj.Set("EVENT_NAMES", eventNames)
		_ = lxObj.Set("request", r.lxRequest(loop, vm))
		_ = lxObj.Set("on", func(call goja.FunctionCall) goja.Value {
			if call.Argument(0).String() == "request" {
				if fn, ok := goja.AssertFunction(call.Argument(1)); ok {
					r.stateMu.Lock()
					r.handler = fn
					r.stateMu.Unlock()
				}
			}
			return goja.Undefined()
		})
		_ = lxObj.Set("send", func(call goja.FunctionCall) goja.Value {
			if call.Argument(0).String() == "inited" {
				var info map[string]any
				_ = vm.ExportTo(call.Argument(1), &info)
				srcs := map[string]bool{}
				if m, ok := info["sources"].(map[string]any); ok {
					for k := range m {
						srcs[k] = true
					}
				}
				r.stateMu.Lock()
				r.sources = srcs
				r.stateMu.Unlock()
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
			out, err := lxAESEncrypt(vm, call)
			if err != nil {
				panic(vm.NewGoError(err))
			}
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
	// watchdog：脚本顶层死循环时 Interrupt 打断
	timer := time.NewTimer(lxLoadTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			r.invalidate()
			return fmt.Errorf("音源脚本运行失败: %v", err)
		}
	case <-timer.C:
		if vm := r.vm.Load(); vm != nil {
			vm.Interrupt("lx script load timeout")
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		r.invalidate()
		return fmt.Errorf("音源脚本加载超时")
	}
	// 等脚本异步 send('inited')（至多 5s，沿用旧行为）
	for i := 0; i < 50 && r.sourceCount() == 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if r.getHandler() == nil {
		r.invalidate()
		return fmt.Errorf("音源脚本未注册 request 处理器")
	}
	r.script = script
	return nil
}

// lxAESEncrypt 校验 key/IV/mode，非法参数返回 error（转 JS 异常），绝不 panic
func lxAESEncrypt(vm *goja.Runtime, call goja.FunctionCall) ([]byte, error) {
	argStr := func(i int) (string, bool) {
		v := call.Argument(i)
		if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
			return "", false
		}
		return v.String(), true
	}
	dataStr, _ := argStr(0)
	mode, ok := argStr(1)
	if !ok {
		return nil, fmt.Errorf("aesEncrypt 缺少 mode")
	}
	keyStr, ok := argStr(2)
	if !ok {
		return nil, fmt.Errorf("aesEncrypt 缺少 key")
	}
	key := []byte(keyStr)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aesEncrypt key 长度须为 16/24/32 字节")
	}
	mode = strings.ToLower(mode)
	isECB := strings.Contains(mode, "ecb")
	isCBC := strings.Contains(mode, "cbc")
	if isECB == isCBC {
		return nil, fmt.Errorf("aesEncrypt 不支持的 mode: %s", mode)
	}
	var iv []byte
	if isCBC {
		ivStr, ok := argStr(3)
		if !ok || len(ivStr) != aes.BlockSize {
			return nil, fmt.Errorf("aesEncrypt CBC 的 iv 须为 16 字节")
		}
		iv = []byte(ivStr)
	}
	data := []byte(dataStr)
	pad := aes.BlockSize - len(data)%aes.BlockSize
	for i := 0; i < pad; i++ {
		data = append(data, byte(pad))
	}
	out := make([]byte, len(data))
	if isECB {
		for i := 0; i < len(data); i += aes.BlockSize {
			block.Encrypt(out[i:i+aes.BlockSize], data[i:i+aes.BlockSize])
		}
	} else {
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, data)
	}
	return out, nil
}

// lxRequest 实现 lx.request(url, options, callback)，回调在事件循环线程执行。
// 出站走安全 client（脚本给的任意 URL 不得打内网）；远程 JSON 用 encoding/json
// 解析后转 JS 值，禁止 RunString eval 远程内容。
func (r *lxRunner) lxRequest(loop *eventloop.EventLoop, vm *goja.Runtime) func(goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		cb, ok := goja.AssertFunction(call.Argument(2))
		if !ok || cb == nil {
			return goja.Undefined() // 无回调直接忽略，不发请求、不 panic
		}
		urlStr := call.Argument(0).String()
		var opts map[string]any
		_ = vm.ExportTo(call.Argument(1), &opts)
		fail := func(msg string) {
			loop.RunOnLoop(func(vm *goja.Runtime) {
				_, _ = cb(goja.Undefined(), vm.ToValue(msg), goja.Undefined())
			})
		}
		go func() {
			if _, err := validateOutboundURL(urlStr); err != nil {
				fail(err.Error())
				return
			}
			method := "GET"
			if m, ok := opts["method"].(string); ok && m != "" {
				method = strings.ToUpper(m)
			}
			switch method {
			case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodHead, http.MethodPatch, http.MethodOptions:
			default:
				fail("不支持的请求方法: " + method)
				return
			}
			var body io.Reader
			if b, ok := opts["body"].(string); ok && b != "" {
				if len(b) > lxMaxReqBody {
					fail("请求体过大")
					return
				}
				body = strings.NewReader(b)
			} else if form, ok := opts["form"].(map[string]any); ok {
				vals := url.Values{}
				for k, v := range form {
					vals.Set(k, fmt.Sprint(v))
				}
				encoded := vals.Encode()
				if len(encoded) > lxMaxReqBody {
					fail("请求体过大")
					return
				}
				body = strings.NewReader(encoded)
				if method == "GET" {
					method = "POST"
				}
			}
			req, err := http.NewRequest(method, urlStr, body)
			if err != nil {
				fail(err.Error())
				return
			}
			req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120 Safari/537.36")
			if headers, ok := opts["headers"].(map[string]any); ok {
				for k, v := range headers {
					if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Content-Length") {
						continue
					}
					req.Header.Set(k, fmt.Sprint(v))
				}
			}
			resp, err := safeHTTPClient(15 * time.Second).Do(req)
			if err != nil {
				fail(err.Error())
				return
			}
			defer resp.Body.Close()
			data, err := readAllLimited(resp.Body, lxMaxResponse)
			if err != nil {
				fail(err.Error())
				return
			}
			text := string(data)
			status := resp.StatusCode
			statusText := resp.Status
			loop.RunOnLoop(func(vm *goja.Runtime) {
				var bodyVal goja.Value
				trimmed := strings.TrimSpace(text)
				if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
					var parsed any
					if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
						bodyVal = vm.ToValue(parsed)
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

// lxQualityType 把用户音质档映射为 LX 协议 type；未知值按高品 320k（旧行为）
func lxQualityType(quality string) string {
	switch strings.ToLower(strings.TrimSpace(quality)) {
	case "standard", "128k", "low":
		return "128k"
	case "lossless", "flac", "hires":
		return "flac"
	default:
		return "320k"
	}
}

func (r *lxRunner) callMusicURL(lxSrc, id, name, singer, quality string) (string, error) {
	handler := r.getHandler()
	if handler == nil || r.loop == nil {
		return "", fmt.Errorf("音源脚本未加载")
	}
	loop := r.loop
	done := make(chan string, 1)
	errCh := make(chan error, 1)
	sendDone := func(u string) {
		select {
		case done <- u:
		default:
		}
	}
	sendErr := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}
	loop.RunOnLoop(func(vm *goja.Runtime) {
		musicInfo := vm.NewObject()
		_ = musicInfo.Set("songmid", id)
		_ = musicInfo.Set("hash", id)
		_ = musicInfo.Set("id", id)
		_ = musicInfo.Set("name", name)
		_ = musicInfo.Set("singer", singer)
		_ = musicInfo.Set("albumName", "")
		_ = musicInfo.Set("interval", "")
		_ = musicInfo.Set("img", "")
		lxType := lxQualityType(quality)
		types := vm.NewArray()
		typeObj := vm.NewObject()
		_ = typeObj.Set("type", lxType)
		_ = types.Set("0", typeObj)
		_ = musicInfo.Set("types", types)
		_ = musicInfo.Set("_types", vm.NewObject())
		info := vm.NewObject()
		_ = info.Set("musicInfo", musicInfo)
		_ = info.Set("type", lxType)
		arg := vm.NewObject()
		_ = arg.Set("source", lxSrc)
		_ = arg.Set("action", "musicUrl")
		_ = arg.Set("info", info)
		val, err := handler(goja.Undefined(), arg)
		if err != nil {
			sendErr(fmt.Errorf("音源解析失败: %v", err))
			return
		}
		if val != nil {
			if obj := val.ToObject(vm); obj != nil {
				if then, ok := goja.AssertFunction(obj.Get("then")); ok {
					onOK := vm.ToValue(func(call goja.FunctionCall) goja.Value {
						sendDone(call.Argument(0).String())
						return goja.Undefined()
					})
					onErr := vm.ToValue(func(call goja.FunctionCall) goja.Value {
						sendErr(fmt.Errorf("%v", call.Argument(0)))
						return goja.Undefined()
					})
					if _, err := then(obj, onOK, onErr); err != nil {
						sendErr(err)
					}
					return
				}
			}
			sendDone(val.String())
			return
		}
		sendErr(fmt.Errorf("音源未返回播放链接"))
	})
	timer := time.NewTimer(lxCallTimeout)
	defer timer.Stop()
	select {
	case u := <-done:
		if _, err := validateOutboundURL(u); err != nil {
			return "", fmt.Errorf("音源未返回有效播放链接: %v", err)
		}
		return u, nil
	case err := <-errCh:
		return "", err
	case <-timer.C:
		// 打断可能死循环的 JS 并废弃该 runner，下次调用重建，不永久持锁
		if vm := r.vm.Load(); vm != nil {
			vm.Interrupt("lx call timeout")
		}
		r.invalidate()
		return "", fmt.Errorf("音源解析超时")
	}
}

func lxSourceName(source string) string {
	if s, ok := lxSourceMap[source]; ok {
		return s
	}
	return source
}

// resolveLX 用 LX 音源脚本 URL 解析播放链接（name/singer 参数传递，无全局竞态）
func resolveLX(scriptURL, source, id, name, singer string) (string, error) {
	return resolveLXQuality(scriptURL, source, id, name, singer, "")
}

func resolveLXQuality(scriptURL, source, id, name, singer, quality string) (string, error) {
	lx.mu.Lock()
	defer lx.mu.Unlock()
	if err := lx.load(scriptURL); err != nil {
		return "", err
	}
	return lx.callMusicURL(lxSourceName(source), id, name, singer, quality)
}

// resolveLXScript 用已保存的音源脚本内容解析
func resolveLXScript(script, source, id, name, singer string) (string, error) {
	return resolveLXScriptQuality(script, source, id, name, singer, "")
}

func resolveLXScriptQuality(script, source, id, name, singer, quality string) (string, error) {
	lx.mu.Lock()
	defer lx.mu.Unlock()
	if err := lx.loadScript(script); err != nil {
		return "", err
	}
	return lx.callMusicURL(lxSourceName(source), id, name, singer, quality)
}
