package server

import (
	"net/http"
	"net/url"
	"strings"
)

// 本地页面跨域读取。
//
// 只对「本机页面」回发 Access-Control-*：file:// / app:// / null（Electron /
// 文件页）与 localhost / 127.0.0.1 / ::1。远端网页拿不到 CORS 头，浏览器就读
// 不到响应体；非浏览器客户端（curl / SDK / 后端）不带 Origin，本来不需要 CORS。
//
// 不引入 Access-Control-Allow-Origin: *：本网关只有一把管理员 API Key，通配
// 等于让任意网页借浏览器读到带密钥请求的响应。
//
// 浏览器无法区分「本机文件页」与别人的沙箱 iframe——两者的 Origin 都是 "null"，
// file:// / app:// 同理。而网关默认 api_key 为空 = 不鉴权，所以这三种来源只在
// 启用 API Key 后放行；三个 localhost 主机名不受影响（它们必须真在本机才会被
// 浏览器认成 localhost）。

// localOriginHosts 只认这三个主机名（含 https://localhost）。
var localOriginHosts = map[string]struct{}{
	"127.0.0.1": {},
	"localhost": {},
	"::1":       {},
}

// isLocalOrigin 判断 Origin 是否来自本机页面。
//
// authRequired = 网关配了 API Key。没配时（默认配置就是空）null/file:///app://
// 不放行，避免任意网页用沙箱 iframe 读一个不鉴权的网关。
func isLocalOrigin(origin string, authRequired bool) bool {
	if origin == "" {
		return false
	}
	// 浏览器对 file:// 页面发 Origin: null；Electron 渲染进程用 file:// / app://。
	if origin == "null" || strings.HasPrefix(origin, "file://") || strings.HasPrefix(origin, "app://") {
		return authRequired
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	_, ok := localOriginHosts[u.Hostname()] // Hostname() 会去掉 IPv6 的方括号
	return ok
}

// applyCORS 在响应头上写跨域许可；非本地来源不写任何头并返回 false。
// 必须在 WriteHeader 之前调用（ServeHTTP 里就是第一件事）。
//
// Allow-Headers 在 Authorization / Content-Type / X-Api-Key 之外带上
// Anthropic-Version / Anthropic-Beta：客户端正是靠 anthropic-version 头识别
// Anthropic 客户端，预检不放行它会在预检阶段就被挡掉；
// anthropic-dangerous-direct-browser-access 是 Anthropic 浏览器 SDK 的开关头，
// 不放行它 SDK 自己就拒绝发请求。
func applyCORS(h http.Header, origin string, authRequired bool) bool {
	if !isLocalOrigin(origin, authRequired) {
		return false
	}
	h.Set("Access-Control-Allow-Origin", origin)
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Api-Key, Anthropic-Version, Anthropic-Beta, anthropic-dangerous-direct-browser-access")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Max-Age", "600")
	h.Add("Vary", "Origin") // 响应随 Origin 变化，避免被共享缓存串用
	return true
}
