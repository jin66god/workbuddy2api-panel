#!/usr/bin/env node
'use strict';
// 外部设备令牌（X-Device-Token）供给器：调用已安装的官方桌面端自带的
// native/turing-sdk 生成 v3:... 令牌，原子写文件或推送给面板 API。
//
// 本脚本不下载、不打包官方 SDK；请从你自己已安装的官方桌面端目录拷贝
// native/turing-sdk（Windows 版还需要 Node 22；没有 Node 可用桌面端自带
// Electron 以 Node 模式运行）。
//
// 用法：
//   node generate.cjs --sdk <turing-sdk目录> --out <令牌文件>
//   node generate.cjs --sdk <...> --push http://127.0.0.1:7863 --api-key <面板api_key> [--uid <uid>] [--ttl 600]
//   node generate.cjs --sdk <...> --out <文件> --push <url> --api-key <key>   # 两者都做
//
// 安全：令牌只写入文件或发出请求，绝不打印到 stdout/stderr。
const fs = require('node:fs');
const path = require('node:path');

const MAX_LEN = 65536; // 真机 5.13.2 实测令牌约 28–38KB

function parseArgs(argv) {
  const out = {};
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (!a.startsWith('--')) continue;
    const eq = a.indexOf('=');
    const rawKey = eq > 0 ? a.slice(2, eq) : a.slice(2);
    // --api-key -> apiKey, --timeout-ms -> timeoutMs
    const key = rawKey.replace(/-([a-z])/g, (_, c) => c.toUpperCase());
    if (eq > 0) out[key] = a.slice(eq + 1);
    else out[key] = argv[i + 1] && !argv[i + 1].startsWith('--') ? argv[++i] : 'true';
  }
  return out;
}

function validToken(tok) {
  if (typeof tok !== 'string') return false;
  const t = tok.trim();
  if (!t || t.length > MAX_LEN) return false;
  for (let i = 0; i < t.length; i++) {
    const c = t.charCodeAt(i);
    if (c < 0x21 || c > 0x7e) return false;
  }
  return true;
}

async function fetchToken({ sdkDir, channel, product, version, timeoutMs }) {
  const entry = path.join(sdkDir, 'index.cjs');
  if (!fs.existsSync(entry)) throw new Error('SDK 目录缺少 index.cjs: ' + sdkDir);
  const binding = require(entry);
  if (typeof binding.isSupported === 'function' && !binding.isSupported()) {
    const why = typeof binding.getLoadError === 'function' ? binding.getLoadError() : 'unsupported';
    throw new Error('SDK 不支持当前平台: ' + why);
  }
  if (typeof binding.configure !== 'function' || typeof binding.fetchDeviceToken !== 'function') {
    throw new Error('SDK 缺少 configure / fetchDeviceToken');
  }
  binding.configure(Number(channel), product, version);
  const token = await binding.fetchDeviceToken({
    usingCachedMessage: true,
    includesOutdatedMessage: false,
    includesDeviceInfo: true,
    timeoutMs,
  });
  const t = typeof token === 'string' ? token.trim() : '';
  if (!validToken(t)) throw new Error('SDK 返回空令牌或非法字符');
  return t;
}

function writeAtomic(file, token) {
  fs.mkdirSync(path.dirname(path.resolve(file)), { recursive: true });
  const tmp = `${file}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, token + '\n', { mode: 0o600 });
  fs.renameSync(tmp, file);
}

async function pushToken({ base, apiKey, uid, token, ttl, timeoutMs }) {
  const url = base.replace(/\/+$/, '') + (uid ? `/panel/api/accounts/${encodeURIComponent(uid)}/device_token` : '/panel/api/device_token');
  const body = { token };
  if (ttl && Number(ttl) > 0) body.ttl_seconds = Number(ttl);
  const ac = new AbortController();
  const timer = setTimeout(() => ac.abort(), timeoutMs || 10000);
  try {
    const res = await fetch(url, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + apiKey },
      body: JSON.stringify(body),
      signal: ac.signal,
    });
    if (!res.ok) {
      const text = await res.text().catch(() => '');
      throw new Error(`面板推送失败 HTTP ${res.status}: ${text.slice(0, 200)}`);
    }
  } finally {
    clearTimeout(timer);
  }
}

async function main() {
  const args = parseArgs(process.argv.slice(2));
  const sdkDir = args.sdk || process.env.WB_TURING_SDK_DIR;
  if (!sdkDir) throw new Error('缺少 --sdk <官方桌面端 native/turing-sdk 目录>');
  if (!args.out && !args.push) throw new Error('至少提供 --out <文件> 或 --push <面板地址> --api-key <key>');
  if (args.push && !args.apiKey) throw new Error('--push 需要同时提供 --api-key');
  const timeoutMs = Number(args.timeoutMs || args['timeout-ms'] || 15000);
  const token = await fetchToken({
    sdkDir,
    channel: args.channel || '109144',
    product: args.product || 'WorkBuddy',
    version: args.version || '5.13.2',
    timeoutMs,
  });
  if (args.out) writeAtomic(args.out, token);
  if (args.push) {
    await pushToken({
      base: args.push,
      apiKey: args.apiKey,
      uid: args.uid || '',
      token,
      ttl: args.ttl,
      timeoutMs,
    });
  }
  console.log(`ok: token_len=${token.length}` + (args.out ? ` file=${args.out}` : '') + (args.push ? ` pushed=${args.push}` : ''));
}

main().catch((e) => {
  console.error('生成设备令牌失败: ' + (e && e.message ? e.message : e));
  process.exit(1);
});
