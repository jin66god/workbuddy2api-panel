package safefile

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadWithBackupStripsBOM 带 BOM 的合法 JSON 不能被判成损坏、更不能触发 .bak 回退
// （回退会读到旧内容，用户看到的是「保存了但没生效」）。
func TestReadWithBackupStripsBOM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"a":1}`)...), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(path+BackupSuffix, []byte(`{"a":0}`), 0o600); err != nil {
		t.Fatalf("write bak: %v", err)
	}
	raw, usedBackup, err := ReadWithBackup(path, func(b []byte) bool { return b[0] == '{' })
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if usedBackup {
		t.Fatal("带 BOM 的合法文件被误判成损坏、回退到了 .bak")
	}
	if string(raw) != `{"a":1}` {
		t.Fatalf("raw = %q，BOM 未被剥掉", string(raw))
	}
}
