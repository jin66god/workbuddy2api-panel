# X-Device-Token 外部供给器

本仓库**不内置、不下载、不分发**官方桌面端的闭源图灵盾 SDK，也不伪造令牌。
`generate.cjs` 只是调用你自己机器上官方 WorkBuddy 桌面端自带的
`resources/app.asar.unpacked/native/turing-sdk` 生成一枚 `v3:...` 令牌，
然后写入文件或推送给面板。令牌是设备凭据：不要提交到仓库、不要发到公开 issue。

## 1. 在 Windows 上生成并推送（最简单）

1. 安装官方 WorkBuddy 桌面端，确认存在目录
   `…\WorkBuddy\resources\app.asar.unpacked\native\turing-sdk`（含 `index.cjs` 与 `build\Release\TuringShieldSDK.dll`；
   部分国内客户端没有 `index.cjs`，只有 `build\Release\turing_sdk.node`，脚本两种布局都兼容）。
2. 不开 Node 也能用桌面端自带的 Electron：
   ```powershell
   $env:ELECTRON_RUN_AS_NODE = "1"
   & "C:\...\WorkBuddy.exe" scripts\device-token\generate.cjs `
     --sdk "C:\...\resources\app.asar.unpacked\native\turing-sdk" `
     --out "C:\workbuddy\device-token.txt" `
     --push http://<面板地址>:7863 --api-key <面板 api_key> --ttl 600
   ```
3. Windows 任务计划程序每 3–4 分钟执行一次（令牌有效期很短）。
   多账号隔离可分别写文件或加 `--uid <uid>` 按号推送。
4. 面板只在本机监听时，先在服务器上开隧道：`ssh -L 7863:127.0.0.1:7863 root@服务器`，
   然后 `--push http://127.0.0.1:7863`。

## 2. Docker 网关如何接入

- **推送 API（推荐）**：`--push http://<面板>:7863 --api-key <key>`，令牌只驻留面板进程内存，不落盘；
  Docker 里什么都不用挂。
- **挂载目录**：在 `docker-compose.yml` 里加 `- /host/device-tokens:/app/device-tokens:ro`，
  面板配置 `upstream.device_token_file=/app/device-tokens`（单文件则填具体文件路径）。
  宿主机目录里按号放 `<uid>.txt`（登录阶段再放 `default.txt`），5 秒内热读。
- **避免单文件 bind mount 被原子替换脱钩**：优先挂目录，不要直接挂单个文件。

## 3. Linux x86_64 自动采集（可选）

需要 `wine64` + 官方 Windows 版 SDK + Windows 版 Node，建议用 systemd timer
每 180 秒运行一次 `generate.cjs`。ARM64 主机无法运行 x64 SDK（不要在这类机器上尝试 wine）。

**踩坑：wineserver 管道阻塞。** 用 `wine64` 跑 Windows 版 `node.exe` 时，`wineserver` 会继承并长期占住
stdout/stderr 管道句柄，导致调用方（systemd / shell 的 `$(...)` / `subprocess.check_output`）**永久卡住**。
务必把子进程的 stdout/stderr 重定向到临时文件后再读取（例如 `wine64 node.exe generate.cjs … > /tmp/dt.out 2>&1`）。

## 3.1 登录链路与按号推送

登录（`auth/state`、`auth/token`）只读 `CODEBUDDY_LOGIN_DEVICE_TOKEN(_FILE)`、按号目录的 `<uid>.txt` / `default.txt`、
全局推送与静态配置，**不读按号内存推送**（`PUT /panel/api/accounts/<uid>/device_token`）。用按号推送时，重登前
请先把该号令牌写到 `<uid>.txt` 或改用全局推送，否则登录请求不带令牌。

## 4. 校验

```bash
# 全局推送
curl -fsS -X PUT http://127.0.0.1:7863/panel/api/device_token \
  -H "Authorization: Bearer <key>" -H 'Content-Type: application/json' \
  -d '{"token":"v3:...","ttl_seconds":600}'
# 按号推送
curl -fsS -X PUT http://127.0.0.1:7863/panel/api/accounts/<uid>/device_token \
  -H "Authorization: Bearer <key>" -H 'Content-Type: application/json' \
  -d '{"token":"v3:..."}'
# 脱敏状态（只返回前缀/长度/来源/时间）
curl -fsS http://127.0.0.1:7863/panel/api/device_token -H "Authorization: Bearer <key>"
# 立即清文件缓存并淘汰过期推送
curl -fsS -X POST http://127.0.0.1:7863/panel/api/device_token/refresh -H "Authorization: Bearer <key>"
```

## 5. 注意

- 令牌长度上限由网关 `upstream.device_token_max_len` 控制（默认 65536 字节，可调 1024–131072；env `WB2A_DEVICE_TOKEN_MAX_LEN`）。
  脚本内置 `MAX_LEN = 65536`，若网关调大且真机令牌超过它，同步放宽脚本里的 `MAX_LEN`。
- 启用过按号推送后，条目全部过期/被清除时**不会**静默回退到全局/静态令牌；要退出按号模式用 `DELETE /panel/api/device_token?all=1`。
- 已有旧会话被吊销后，事后补令牌**不会**恢复；需要重新登录该账号，登录链路会把令牌写进凭证文件。
- 多个 CN 账号共用一枚令牌会被上游关联成同一设备；条件允许时按号使用独立令牌/设备。
- 合法用途为个人自用及已获授权的账号；请遵守服务条款。
