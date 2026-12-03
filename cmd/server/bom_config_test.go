package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadConfigWithBOM 记事本「UTF-8 带 BOM」保存的 config.json 必须能正常加载。
//
// 触发面：Windows 用户用记事本改配置 → 文件带 EF BB BF → json.Unmarshal 报
// invalid character '\ufeff'，表现为「配置改了但服务起不来 / 全部按默认值跑」。
func TestLoadConfigWithBOM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := `{"listen":"127.0.0.1:17863","api_key":"k-bom"}`
	raw := append([]byte{0xEF, 0xBB, 0xBF}, []byte(body)...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("带 BOM 的合法配置加载失败: %v", err)
	}
	if cfg.Listen != "127.0.0.1:17863" {
		t.Errorf("listen = %q，BOM 之后的正文没有被解析", cfg.Listen)
	}
	if cfg.APIKey != "k-bom" {
		t.Errorf("api_key = %q", cfg.APIKey)
	}
}

// TestParseConfigBOMTolerance 直接解析（不经 Load）同样容忍 BOM，避免旁路入口再犯。
func TestParseConfigBOMTolerance(t *testing.T) {
	raw := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"api_key":"k2"}`)...)
	if _, err := ParseConfig(raw); err != nil {
		t.Fatalf("ParseConfig 带 BOM 解析失败: %v", err)
	}
}
