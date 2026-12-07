package panel

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestLoginQRMatrix 授权链接必须能生成二维码，且按长度自动选到足够大的版本。
//
// 回归背景：面板二维码编码器原来只支持到 QR v6（134 字节）。国内版链接带
// loginSessionId 后是 159 字节，qrMatrix 直接抛错、前端 catch 静默隐藏二维码，
// 表现为「国际版有二维码、国内版没有」。这里钉住三件事：
//   - 国内版 159 字节 → v8（n=49）
//   - 国际版 110 字节 → v6（n=41）
//   - 超过 v9 容量（230 字节）仍抛错，由前端降级为「只显示链接」
func TestLoginQRMatrix(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; QR matrix test skipped")
	}
	appJS, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const QR_EXP');
const end = src.indexOf('function qrSVG');
if (start < 0 || end < 0) throw new Error('qr helpers not found');
const ctx = { TextEncoder, String, Error, Array, Math };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.qrMatrix = qrMatrix;', ctx);
const cn = 'https://www.workbuddy.cn/login?loginSessionId=' + 'a'.repeat(36) + '&platform=workbuddy&state=' + 'b'.repeat(36) + '&version=5.12.3';
const gl = 'https://www.workbuddy.ai/login?platform=workbuddy-ai&state=' + 'b'.repeat(36) + '&version=5.12.3';
const M = ctx.qrMatrix(cn);
const G = ctx.qrMatrix(gl);
let over = false;
try { ctx.qrMatrix('x'.repeat(260)); } catch (e) { over = true; }
process.stdout.write(JSON.stringify({ cn: cn.length, cnN: M.length, gl: gl.length, glN: G.length, over }));
`
	f, err := os.CreateTemp(t.TempDir(), "qr-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()

	out, err := exec.Command(node, f.Name(), appJS).CombinedOutput()
	if err != nil {
		t.Fatalf("QR matrix 运行失败: %v\n%s", err, out)
	}
	var raw map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out), &raw); err != nil {
		t.Fatalf("解析输出失败: %v\n%s", err, out)
	}
	cnLen := int(raw["cn"].(float64))
	cnN := int(raw["cnN"].(float64))
	glLen := int(raw["gl"].(float64))
	glN := int(raw["glN"].(float64))
	over, _ := raw["over"].(bool)
	if cnLen != 159 || cnN != 49 {
		t.Errorf("国内版链接 len=%d n=%d，want len=159 n=49（v8）", cnLen, cnN)
	}
	if glLen != 110 || glN != 41 {
		t.Errorf("国际版链接 len=%d n=%d，want len=110 n=41（v6）", glLen, glN)
	}
	if !over {
		t.Error("超过 v9 容量（230 字节）必须抛错，由前端降级为只显示链接")
	}
}
