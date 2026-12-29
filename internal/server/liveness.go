// 测活：指定一个号发一条最短的真实对话，看它现在能不能用。走和真实请求同一条路径
// （chatCompletions：刷新令牌、发上游、错误分类与罚号、用量与请求日志），只是不选号，
// 钉死这个号只试一次，也不碰会话粘性。测通了恢复这个号（pool.RecoverAfterLiveness），
// 结果记进号池的「上次测活」。面板的单测、全部测活和定时测活都调 TestAccount。

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

const (
	// livenessPath 请求日志里测活的入口路径。
	livenessPath = "/panel/liveness"
	// livenessMaxTokens 测活回复的长度上限：上游回了字就算通，不用回完整。
	livenessMaxTokens = 16
	// livenessReplyMax 回给面板的上游回复最多多少字节。
	livenessReplyMax = 2000
)

// livenessPrompts 测活使用的简短日常探活句，避免批量或多次测活连续发出逐字节相同的报文。
var livenessPrompts = []string{"hi", "hello", "你好", "在吗", "请回复ok", "1+1=?"}

func pickLivenessPrompt() string { return livenessPrompts[rand.IntN(len(livenessPrompts))] }

// livenessKey 测活请求的 context 键，值是钉死的号的 UID。
type livenessKey struct{}

// livenessFrom 测活请求钉死的号；不是测活返回空串。
func livenessFrom(ctx context.Context) string {
	uid, _ := ctx.Value(livenessKey{}).(string)
	return uid
}

// TestAccount 测活一次。model 为空时挑这个号能接的最便宜的模型。
// 号不存在、挑不出模型返回 error；上游的失败不算 error，写在结果里。
func (h *Handler) TestAccount(ctx context.Context, uid, model string, scheduled bool) (pool.LivenessResult, string, error) {
	a := h.cfg.Pool.AuthByUID(uid)
	before, ok := h.cfg.Pool.Status(uid)
	if a == nil || !ok {
		return pool.LivenessResult{}, "", fmt.Errorf("account %s not found", uid)
	}
	if model == "" {
		model = h.livenessModel(a)
		if model == "" {
			return pool.LivenessResult{}, "", fmt.Errorf("account %s: 挑不出模型（模型目录还没拉到，指定一个模型再测）", uid)
		}
	}
	res, reply := h.testModel(ctx, a, before, model, scheduled)
	return res, reply, nil
}

// testModel 用这个模型给号发一次测活请求，记下结果。before 是测之前号的状态。
func (h *Handler) testModel(ctx context.Context, a *auth.Auth, before pool.Status, model string, scheduled bool) (pool.LivenessResult, string) {
	uid := a.UID
	name := model
	if a.IsGlobal() {
		name = "global:" + model
	}
	body, _ := json.Marshal(map[string]any{
		"model":      name,
		"stream":     true,
		"max_tokens": livenessMaxTokens,
		"messages":   []map[string]string{{"role": "user", "content": pickLivenessPrompt()}},
	})
	tr := &requestTrace{id: reqlog.NewRequestID(), start: time.Now(), path: livenessPath}
	ctx = context.WithValue(context.WithValue(ctx, requestTraceKey{}, tr), livenessKey{}, uid)
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	w := &livenessWriter{header: http.Header{}}
	obs := &responseObserver{ResponseWriter: w}
	if h.cfg.RequestLog != nil {
		h.cfg.RequestLog.Begin()
	}
	h.chatCompletions(obs, r)
	ev := tr.event(obs.status)
	if h.cfg.RequestLog != nil {
		h.cfg.RequestLog.Record(ev)
	}

	res := pool.LivenessResult{
		At: tr.start, OK: ev.OK, Model: model, Status: ev.Status,
		TTFBMs: ev.TTFBMs, DurationMs: ev.DurationMs, Credit: ev.Credit, Scheduled: scheduled,
	}
	if !res.OK {
		res.Error = ev.Outcome
		if res.Error == "" {
			res.Error = "upstream error"
		}
	}
	if res.OK {
		now := time.Now()
		res.Recovered = h.cfg.Pool.RecoverAfterLiveness(uid, model) ||
			now.Before(before.BreakerUntil) || now.Before(before.DegradeUntil)
	}
	h.cfg.Pool.RecordLiveness(uid, res)
	label := logfmt.Label(a.UID, a.Nickname)
	if res.OK {
		log.Printf("liveness %s: ok model=%s ttfb=%dms total=%dms credit=%g recovered=%v scheduled=%v",
			label, model, res.TTFBMs, res.DurationMs, res.Credit, res.Recovered, scheduled)
	} else {
		log.Printf("liveness %s: WARN 失败 model=%s status=%d scheduled=%v: %s",
			label, model, res.Status, scheduled, res.Error)
	}
	return res, livenessReply(w.body.Bytes())
}

// livenessModel 这个号能接的最便宜的模型（积分倍率最低）；目录还没拉到时返回空串。
func (h *Handler) livenessModel(a *auth.Auth) string {
	realm := a.Realm()
	hidden := h.loadLive().HiddenModels
	type cand struct {
		id   string
		rate string
	}
	var cands []cand
	if realm == "global" {
		ids, acct := h.fetchGlobalModels()
		infos := map[string]upstream.ModelInfo{}
		for _, mi := range h.cfg.Upstream.FetchGlobalModelInfos(acct) {
			infos[mi.ID] = mi
		}
		for _, id := range ids {
			mi := infos[id]
			rate := h.cfg.Upstream.ModelRate("global", id)
			if rate == "" && mi.ID != "" {
				rate = upstream.EffectiveModelRate(mi)
			}
			cands = append(cands, cand{id, rate})
		}
	} else {
		for _, mi := range h.fetchDynamicModels() {
			if mi.ID == "" {
				continue
			}
			rate := h.cfg.Upstream.ModelRate("cn", mi.ID)
			if rate == "" {
				rate = upstream.EffectiveModelRate(mi)
			}
			cands = append(cands, cand{mi.ID, rate})
		}
	}
	best, bestRate, bestKnown := "", 0.0, false
	for _, c := range cands {
		if c.id == "" {
			continue
		}
		if _, hide := hidden[realm+":"+c.id]; hide {
			continue
		}
		rate, err := strconv.ParseFloat(c.rate, 64)
		known := err == nil
		better := best == "" || (known && !bestKnown) ||
			(known == bestKnown && ((known && rate < bestRate) || (!known || rate == bestRate) && c.id < best))
		if better {
			best, bestRate, bestKnown = c.id, rate, known
		}
	}
	return best
}

// livenessReply 从测活的流式响应里拼出上游回的文字（没有正文时用思考内容），最多
// livenessReplyMax 字节。
func livenessReply(raw []byte) string {
	var text, reasoning strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		for _, c := range chunk.Choices {
			text.WriteString(c.Delta.Content)
			reasoning.WriteString(c.Delta.ReasoningContent)
		}
	}
	out := text.String()
	if strings.TrimSpace(out) == "" {
		out = reasoning.String()
	}
	return logfmt.Truncate(strings.TrimSpace(out), livenessReplyMax)
}

// livenessWriter 收下测活请求的响应：流式正文留着拼回复，Flush 什么都不做。
type livenessWriter struct {
	header http.Header
	body   bytes.Buffer
}

func (w *livenessWriter) Header() http.Header { return w.header }

func (w *livenessWriter) Write(p []byte) (int, error) {
	if w.body.Len() < 256*1024 {
		w.body.Write(p)
	}
	return len(p), nil
}

func (w *livenessWriter) WriteHeader(int) {}

func (w *livenessWriter) Flush() {}
