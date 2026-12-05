package emotion

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	emotionstore "agent-for-you-love/internal/emotion/store"
	"agent-for-you-love/internal/history"
	historystore "agent-for-you-love/internal/history/store"
	"agent-for-you-love/internal/llm"
)

// fakeProvider 只实现 Chat：生成这条链路不用流式。
type fakeProvider struct {
	calls int
	reply string
	err   error
}

func (p *fakeProvider) Chat(context.Context, []llm.Message, llm.ChatOptions) (string, error) {
	p.calls++
	return p.reply, p.err
}

func (p *fakeProvider) ChatStream(context.Context, []llm.Message, llm.ChatOptions) (<-chan llm.Chunk, error) {
	return nil, fmt.Errorf("生成链路不该走流式")
}

// linesJSON 造一份均匀分布、条数足够的输出。
func linesJSON(n int) string {
	labels := []string{"调侃", "关心", "生气", "开心", "惊讶", "难过", "中性"}
	type line struct {
		Text  string `json:"text"`
		Label string `json:"label"`
	}
	out := struct {
		Profile string `json:"profile"`
		Lines   []line `json:"lines"`
	}{Profile: "嘴上不饶人，实际很受用。"}
	for i := 0; i < n; i++ {
		out.Lines = append(out.Lines, line{
			Text:  fmt.Sprintf("这是第 %d 条真实发言，语气样本要足够长", i),
			Label: labels[i%len(labels)],
		})
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// addAssistants 往内存历史里灌 n 条助手消息。
func addAssistants(h history.Store, personaID string, n int) {
	for i := 0; i < n; i++ {
		_, _ = h.AppendMessage(history.Message{
			PersonaID: personaID,
			Role:      llm.RoleAssistant,
			Content:   fmt.Sprintf("第 %d 条普通发言，长度够做样本", i),
			Status:    history.StatusOK,
			CreatedAt: time.Now().UnixMilli() + int64(i),
		})
	}
}

func newTestBootstrap(t *testing.T, reply string) (*Bootstrap, *fakeProvider, *emotionstore.Memory) {
	t.Helper()
	t.Setenv("COMPANION_EMOTION_DIR", t.TempDir())
	// 清掉显式的全局种子文件，避免开发机的环境变量把隔离测试带偏
	t.Setenv("COMPANION_EMOTION_SEEDS", "")
	p := &fakeProvider{reply: reply}
	st := emotionstore.NewMemory()
	return NewBootstrap(p, historystore.NewMemoryStore(), st), p, st
}

func TestBootstrapProfileAtThreshold(t *testing.T) {
	b, p, st := newTestBootstrap(t, linesJSON(profileLines))
	addAssistants(b.history, "p1", ProfileThreshold)

	changed, err := b.Maybe(context.Background(), "p1")
	if err != nil {
		t.Fatalf("生成失败：%v", err)
	}
	if !changed {
		t.Fatal("第一次过门槛应当写文件")
	}
	if p.calls != 1 {
		t.Fatalf("应当只调一次模型，实际 %d", p.calls)
	}
	data, err := os.ReadFile(ProfilePath("p1"))
	if err != nil {
		t.Fatalf("profile.md 没写出来：%v", err)
	}
	if !strings.Contains(string(data), "## 性格") {
		t.Error("profile 里应当有性格摘要")
	}
	// 写出来的文件必须能被自己的解析器读回去（否则下一轮加载不到种子）
	seeds, err := ParseSeeds(string(data))
	if err != nil || len(seeds) < profileMinLines {
		t.Fatalf("回读失败：%d 条，%v", len(seeds), err)
	}
	got, _ := st.Get("p1")
	if got.ProfileVersion != ProfileThreshold {
		t.Fatalf("状态应当记下生成时的条数，实际 %+v", got)
	}

	// 条数没变时不该重复生成
	changed, err = b.Maybe(context.Background(), "p1")
	if err != nil || changed {
		t.Fatalf("不该重复生成：changed=%v err=%v", changed, err)
	}
	if p.calls != 1 {
		t.Fatalf("不该再调模型，实际 %d 次", p.calls)
	}
}

func TestBootstrapSeedsAtTwoHundred(t *testing.T) {
	b, _, st := newTestBootstrap(t, linesJSON(seedsLines))
	addAssistants(b.history, "p2", SeedsThreshold)

	if _, err := b.Maybe(context.Background(), "p2"); err != nil {
		t.Fatalf("生成失败：%v", err)
	}
	seeds, err := SeedsFromFile(SeedsPath("p2"))
	if err != nil || len(seeds) < seedsMinLines {
		t.Fatalf("参考集回读失败：%d 条，%v", len(seeds), err)
	}
	got, _ := st.Get("p2")
	if got.SeedsVersion != SeedsThreshold {
		t.Fatalf("seeds_version 应当记 %d，实际 %+v", SeedsThreshold, got)
	}
	// 参考集已经覆盖 profile 的作用，不该再补一个 profile
	if _, err := os.Stat(ProfilePath("p2")); !os.IsNotExist(err) {
		t.Error("满 200 条时不该再单独生成 profile")
	}
}

func TestBootstrapFailureCoolsDown(t *testing.T) {
	b, p, st := newTestBootstrap(t, "这不是 json")
	addAssistants(b.history, "p3", ProfileThreshold)

	if _, err := b.Maybe(context.Background(), "p3"); err == nil {
		t.Fatal("坏输出应当报错")
	}
	if got, _ := st.Get("p3"); got.LastAttemptAt == 0 {
		t.Fatal("失败也要记时间，否则会每轮重试")
	}
	// 冷却期内：不报错、也不再调模型
	changed, err := b.Maybe(context.Background(), "p3")
	if err != nil || changed {
		t.Fatalf("冷却期内应当安静跳过：changed=%v err=%v", changed, err)
	}
	if p.calls != 1 {
		t.Fatalf("冷却期内不该再调模型，实际 %d 次", p.calls)
	}
}

// 分布不合格时整批拒绝，绝不写半成品文件。
func TestValidateLinesRejectsSkew(t *testing.T) {
	var raw []genLine
	for i := 0; i < 30; i++ {
		raw = append(raw, genLine{Text: fmt.Sprintf("第 %d 条语气样本够长了", i), Label: "调侃"})
	}
	if _, err := validateLines(raw, "profile"); err == nil {
		t.Fatal("单标签占满应当被拒绝")
	}
}

func TestValidateLinesDropsBadRows(t *testing.T) {
	labels := []string{"调侃", "关心", "生气", "开心", "惊讶", "难过", "中性"}
	var raw []genLine
	for i := 0; i < 21; i++ {
		raw = append(raw, genLine{Text: fmt.Sprintf("第 %d 条语气样本够长了", i), Label: labels[i%7]})
	}
	raw = append(raw,
		genLine{Text: "第 0 条语气样本够长了", Label: "调侃"}, // 重复
		genLine{Text: "短", Label: "调侃"},            // 过短
		genLine{Text: "标签不对但文本够长的句子", Label: "随便"},
	)
	got, err := validateLines(raw, "profile")
	if err != nil {
		t.Fatalf("应当通过：%v", err)
	}
	if len(got) != 21 {
		t.Fatalf("脏数据应当被剔掉，实际 %d 条", len(got))
	}
}

// 生成出来的文件必须真的被下一轮加载到（路径解析 + 解析器 + 优先级一起验）。
func TestLoadPersonaSeedsPrefersGeneratedFile(t *testing.T) {
	b, _, _ := newTestBootstrap(t, linesJSON(profileLines))
	addAssistants(b.history, "p4", ProfileThreshold)
	if _, err := b.Maybe(context.Background(), "p4"); err != nil {
		t.Fatalf("生成失败：%v", err)
	}

	seeds, src := LoadPersonaSeeds("p4")
	if src != ProfilePath("p4") {
		t.Fatalf("应当读人格目录下的 profile.md，实际 %q", src)
	}
	if len(seeds) < profileMinLines {
		t.Fatalf("读到的种子太少：%d", len(seeds))
	}
	// 别的角色不该捡到它的种子
	if other, src := LoadPersonaSeeds("p5"); src != "" {
		t.Fatalf("没有种子的人格不该拿到别人的（%d 条，%s）", len(other), src)
	}
}

// 渲染出来的文件必须能被解析器原样读回来——这是"文件即契约"的那条底线。
func TestRenderRoundTrip(t *testing.T) {
	seeds := []Seed{
		{Text: "嘴硬怎么了，我这不是在跟你斗嘴玩吗", Label: "调侃"},
		{Text: "你先去睡，别熬了", Label: "关心"},
	}
	body := renderSeeds("情感参考集（自动生成）", "seeds", 200, "", seeds)
	got, err := ParseSeeds(body)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if len(got) != len(seeds) {
		t.Fatalf("回读条数不对：%d", len(got))
	}
	for i := range seeds {
		if got[i] != seeds[i] {
			t.Fatalf("第 %d 条回读不一致：%+v", i, got[i])
		}
	}
	// 标签定义那张表也要在场：冷启动时它就是全部种子
	if defs, err := ParseDefinitions(body); err != nil || len(defs) != len(BuiltinDefinitions()) {
		t.Fatalf("标签定义回读失败：%d 条，%v", len(defs), err)
	}
}
