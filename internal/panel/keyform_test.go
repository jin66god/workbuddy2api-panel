package panel

import (
	"os"
	"strings"
	"testing"
)

// TestKeyFormSubmitGuarded 密钥输入框在 <form> 内：不能靠内联 onsubmit 拦回车
// （严格 CSP 会拦掉内联处理器），必须在 app.js 里 addEventListener('submit')。
func TestKeyFormSubmitGuarded(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), `id="keyInput"`) {
		t.Fatal("index.html 缺少密钥输入框 keyInput")
	}
	if strings.Contains(string(html), `onsubmit="return false"`) {
		t.Fatal("index.html 仍用内联 onsubmit 拦表单提交，严格 CSP 下不生效")
	}

	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "keyForm.addEventListener('submit'") {
		t.Fatal("app.js 未拦截密钥表单 submit，回车会整页刷新")
	}
}
