package panel

// 面板时长字段校验的正则口径测试（node + vm，与其它 app.js 切片测试同做法）。
// 钉住一条：裸 "0" 必须合法——time.ParseDuration 接受它（返回 0），若判成非法会让
// 默认值为 "0" 的时长字段在配置页一进去就标红、保存被 onsubmit 的脏值拦截挡住。

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
)

const durationFieldScript = `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const s = src.indexOf('const DURATION_RE =');
const e = src.indexOf('function markDurationFields');
if (s < 0 || e < 0) throw new Error('duration helpers not found');
const vals = {};
const ctx = { RegExp, String, $: () => ({ elements: vals }) };
vm.createContext(ctx);
vm.runInContext(src.slice(s, e) + '\nthis.durationBad = durationBad;', ctx);
const check = (name, v) => { vals[name] = { value: v }; return ctx.durationBad(name); };
const out = {
  zero:  check('a', '0'),
  zeroS: check('b', '0s'),
  mins:  check('c', '30m'),
  combo: check('d', '1h30m'),
  bare5: check('e', '5'),
  junk:  check('f', 'abc'),
  empty: check('g', ''),
};
console.log(JSON.stringify(out));
`

func TestDurationFieldAcceptsBareZero(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; duration field frontend test skipped")
	}
	f, err := os.CreateTemp(t.TempDir(), "duration-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(durationFieldScript); err != nil {
		t.Fatal(err)
	}
	f.Close()
	raw, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("duration field node test failed: %v\n%s", err, raw)
	}
	var out struct {
		Zero  bool `json:"zero"`
		ZeroS bool `json:"zeroS"`
		Mins  bool `json:"mins"`
		Combo bool `json:"combo"`
		Bare5 bool `json:"bare5"`
		Junk  bool `json:"junk"`
		Empty bool `json:"empty"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解析 node 输出失败: %v\n%s", err, raw)
	}
	for _, c := range []struct {
		bad  bool
		val  string
		want string
	}{
		{out.Zero, "0", "裸 0 是 time.ParseDuration 合法值，不能标红"},
		{out.ZeroS, "0s", "0s 合法"},
		{out.Mins, "30m", "30m 合法"},
		{out.Combo, "1h30m", "1h30m 合法"},
		{!out.Bare5, "5", "裸 5 没有单位，必须标红"},
		{!out.Junk, "abc", "abc 必须标红"},
		{out.Empty, "", "空 = 沿用现值，不算脏值"},
	} {
		if c.bad {
			t.Errorf("durationBad(%q) 判定不符：%s", c.val, c.want)
		}
	}
}
