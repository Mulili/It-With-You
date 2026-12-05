package emotion

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"agent-for-you-love/internal/history"
	"agent-for-you-love/internal/llm"

	emotionstore "agent-for-you-love/internal/emotion/store"
)

// 这里是"种子从哪来"的那一半：她聊够了，就用她自己的话长出一套种子。
//
// 两个门槛（按**她成功发出的消息条数**计）：
//   - 50 条：生成 profile.md —— 性格摘要 + 30 条代表性对话；
//   - 200 条（以及之后每满 200）：生成 seeds.md —— 100 条，替换旧的那份。
//
// 为什么不做成"每个角色一份人工语料"：用户自建人格时没有语料可给，
// 而空手起家的向量库只能靠通用标签定义，判出来的语气会很粗。
const (
	// ProfileThreshold 是首次生成的条数门槛。
	ProfileThreshold = 50
	// SeedsThreshold 是参考集的门槛，之后每满这个数重生成一次。
	SeedsThreshold = 200
	// RetryAfter 是失败后的冷却：生成要一次完整调用，不能每轮都试。
	RetryAfter = time.Hour

	profileLines     = 30
	seedsLines       = 100
	profileMinLines  = 20
	seedsMinLines    = 80
	profileMinLabels = 3
	seedsMinLabels   = 5
	transcriptLimit  = 400
	transcriptMax    = 200
)

// Bootstrap 负责"什么时候生成、生成什么、写到哪"。
type Bootstrap struct {
	provider llm.Provider
	history  history.Store
	state    emotionstore.Store
	// now 可在测试里替换，用来验证冷却逻辑。
	now func() time.Time
}

// NewBootstrap 组装生成器。history/state 任一为 nil 都会让 Maybe 安静跳过。
func NewBootstrap(p llm.Provider, h history.Store, s emotionstore.Store) *Bootstrap {
	return &Bootstrap{provider: p, history: h, state: s, now: time.Now}
}

// Maybe 检查并生成一次；changed 表示写了文件（调用方据此重建向量库）。
//
// 所有失败都只返回错误、不阻断对话：种子生成是增强项，不是主链路。
func (b *Bootstrap) Maybe(ctx context.Context, personaID string) (changed bool, err error) {
	if b == nil || b.provider == nil || b.history == nil || b.state == nil || personaID == "" {
		return false, nil
	}
	count, err := b.history.CountAssistant(personaID)
	if err != nil {
		return false, fmt.Errorf("统计消息条数失败: %w", err)
	}
	if count < ProfileThreshold {
		return false, nil
	}

	st, err := b.state.Get(personaID)
	if err != nil {
		return false, err
	}
	st.PersonaID = personaID

	// 200 条以上时直接用参考集（它覆盖了 profile 的作用）；否则补 profile。
	needSeeds := count >= SeedsThreshold && count/SeedsThreshold > st.SeedsVersion/SeedsThreshold
	needProfile := !needSeeds && st.ProfileVersion == 0

	if !needSeeds && !needProfile {
		if st.AssistantCount != count {
			st.AssistantCount = count
			return false, b.state.Save(st)
		}
		return false, nil
	}
	if b.now().UnixMilli()-st.LastAttemptAt < RetryAfter.Milliseconds() {
		return false, nil
	}

	msgs := b.transcript(personaID)
	if len(msgs) < profileMinLines {
		return false, nil
	}

	// 失败也记一笔，冷却一小时后再说
	fail := func(e error) (bool, error) {
		st.AssistantCount = count
		st.LastAttemptAt = b.now().UnixMilli()
		_ = b.state.Save(st)
		return false, e
	}

	var lines int
	var kind string
	if needSeeds {
		kind, lines = "seeds", seedsLines
	} else {
		kind, lines = "profile", profileLines
	}

	res, err := b.generate(ctx, kind, lines, msgs)
	if err != nil {
		return fail(fmt.Errorf("%s 生成失败: %w", kind, err))
	}
	seeds, err := validateLines(res.Lines, kind)
	if err != nil {
		return fail(fmt.Errorf("%s 校验失败: %w", kind, err))
	}

	path := SeedsPath(personaID)
	title := "情感参考集（自动生成）"
	if kind == "profile" {
		path = ProfilePath(personaID)
		title = "角色情感生成（自动生成）"
	}
	body := renderSeeds(title, kind, count, res.Profile, seeds)
	if err := writeAtomic(path, body); err != nil {
		return fail(fmt.Errorf("写入 %s 失败: %w", path, err))
	}

	st.AssistantCount = count
	st.LastAttemptAt = b.now().UnixMilli()
	if kind == "seeds" {
		st.SeedsVersion = count
		// 参考集已经覆盖了 profile 的作用，不再单独补生成
		if st.ProfileVersion == 0 {
			st.ProfileVersion = count
		}
	} else {
		st.ProfileVersion = count
	}
	if err := b.state.Save(st); err != nil {
		return true, err
	}
	log.Printf("[emotion] 已生成%s：%d 条种子（基于 %d 条发言）→ %s",
		map[string]string{"profile": " profile", "seeds": "参考集"}[kind], len(seeds), count, path)
	return true, nil
}

// transcript 取最近的助手发言，滤掉不像"语气样本"的内容。
//
// 代码块、链接、过短过长的句子都排除：它们要么不是语气，要么会淹没真正的样本。
func (b *Bootstrap) transcript(personaID string) []string {
	msgs, err := b.history.RecentMessages(personaID, transcriptLimit)
	if err != nil {
		log.Printf("[emotion] 读取历史失败，本轮不生成: %v", err)
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, transcriptMax)
	for _, m := range msgs {
		if m.Role != llm.RoleAssistant || m.Status != history.StatusOK {
			continue
		}
		t := strings.TrimSpace(m.Content)
		n := utf8.RuneCountInString(t)
		if n < 6 || n > 300 {
			continue
		}
		if strings.Contains(t, "```") || strings.Contains(t, "http") {
			continue
		}
		key := strings.Join(strings.Fields(t), " ")
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
	}
	// 只留最近的 transcriptMax 条（RecentMessages 是时间正序）
	if len(out) > transcriptMax {
		out = out[len(out)-transcriptMax:]
	}
	return out
}

// genLine 是模型输出的一条种子。
type genLine struct {
	Text  string `json:"text"`
	Label string `json:"label"`
}

// genResult 是生成调用的输出。
type genResult struct {
	Profile string    `json:"profile"`
	Lines   []genLine `json:"lines"`
}

// generate 发一次非流式调用，要求模型输出一个 json 对象。
func (b *Bootstrap) generate(ctx context.Context, kind string, want int, msgs []string) (genResult, error) {
	sys := bootstrapSystem(kind, want)
	var user strings.Builder
	user.WriteString("以下是她最近说过的话，每行一条：\n")
	for _, m := range msgs {
		user.WriteString("- ")
		user.WriteString(m)
		user.WriteString("\n")
	}

	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	raw, err := b.provider.Chat(ctx, []llm.Message{
		{Role: llm.RoleSystem, Content: sys},
		{Role: llm.RoleUser, Content: user.String()},
	}, llm.ChatOptions{JSON: true, DisableThinking: true})
	if err != nil {
		return genResult{}, err
	}
	var res genResult
	if err := json.Unmarshal([]byte(extractJSON(raw)), &res); err != nil {
		return genResult{}, fmt.Errorf("解析输出失败: %w", err)
	}
	return res, nil
}

// bootstrapSystem 是生成用的提示词。两类任务共用规则，只有条数与额外产物不同。
//
// 提示词里不出现任何具体角色的例子：换人格时一个字都不用改。
func bootstrapSystem(kind string, want int) string {
	var b strings.Builder
	b.WriteString("你在整理一个人格的情绪种子。输入是她最近的真实发言（每行一条）。\n\n")
	fmt.Fprintf(&b, "任务：挑出 %d 条最能代表她语气的句子，逐条标一个情绪标签。\n", want)
	if kind == "profile" {
		b.WriteString("另外用 150 字以内总结她常用的性格与说话风格（表面在做什么、实际传达什么、关系姿态）。\n")
	}
	b.WriteString(`
标签只能从这七个里选：调侃、关心、生气、开心、惊讶、难过、中性。
- 调侃 = 玩笑、互怼、傲娇、嫌弃式关心，**没有真实负面情绪**，语气是亲昵的；
- 生气 = 真的不满、烦躁、被冒犯，不是在玩；
- 关心 = 真的替对方着想；中性 = 陈述事实、解释、提问。

挑选要求：
1. 必须来自输入原文，**原样摘录，不许改写、不许合并两句**；
2. 优先挑带明显语气的句子，跳过纯事实、代码、链接、过短的应答；
3. 标签要分散：任何人单一标签不超过全部的三分之一，至少覆盖四个标签。

只输出一个 json 对象，不要解释、不要 markdown 代码块。`)
	if kind == "profile" {
		b.WriteString(`格式：{"profile":"……","lines":[{"text":"原文","label":"调侃"}]}`)
	} else {
		b.WriteString(`格式：{"lines":[{"text":"原文","label":"调侃"}]}`)
	}
	return b.String()
}

// extractJSON 容忍模型把 JSON 包在代码块或前后缀里。
func extractJSON(s string) string {
	i := strings.Index(s, "{")
	j := strings.LastIndex(s, "}")
	if i >= 0 && j > i {
		return s[i : j+1]
	}
	return s
}

// validateLines 校验生成的种子，不合格就整批拒绝（不写半成品文件）。
func validateLines(raw []genLine, kind string) ([]Seed, error) {
	allowed := map[string]bool{}
	for _, d := range BuiltinDefinitions() {
		allowed[d.Label] = true
	}

	seen := map[string]bool{}
	out := make([]Seed, 0, len(raw))
	for _, l := range raw {
		label := strings.TrimSpace(l.Label)
		text := strings.TrimSpace(l.Text)
		if !allowed[label] || text == "" {
			continue
		}
		if n := utf8.RuneCountInString(text); n < 6 || n > 300 {
			continue
		}
		key := strings.Join(strings.Fields(text), " ")
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, Seed{Text: text, Label: label})
	}

	minLines, minLabels, maxShare := seedsMinLines, seedsMinLabels, 0.4
	if kind == "profile" {
		minLines, minLabels, maxShare = profileMinLines, profileMinLabels, 0.5
	}
	if len(out) < minLines {
		return nil, fmt.Errorf("有效种子只有 %d 条（至少要 %d 条）", len(out), minLines)
	}
	counts := map[string]int{}
	for _, s := range out {
		counts[s.Label]++
	}
	if len(counts) < minLabels {
		return nil, fmt.Errorf("只覆盖了 %d 个标签（至少要 %d 个）", len(counts), minLabels)
	}
	for label, n := range counts {
		if float64(n)/float64(len(out)) > maxShare {
			return nil, fmt.Errorf("标签「%s」占了 %d/%d，超过上限", label, n, len(out))
		}
	}
	return out, nil
}

// renderSeeds 把种子渲染成 markdown（两张表，和人工那份格式一致，解析器直接能读）。
func renderSeeds(title, kind string, count int, profile string, seeds []Seed) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "> 基于 %d 条真实发言自动生成于 %s。可以直接手工编辑；改完下一轮生效。\n\n",
		count, time.Now().Format("2006-01-02"))
	if kind == "profile" && strings.TrimSpace(profile) != "" {
		b.WriteString("## 性格\n\n")
		b.WriteString(strings.TrimSpace(profile))
		b.WriteString("\n\n")
	}

	b.WriteString("## 标签定义\n\n| 标签 | 判定标准 |\n|---|---|\n")
	for _, d := range BuiltinDefinitions() {
		fmt.Fprintf(&b, "| %s | %s |\n", d.Label, cell(d.Text))
	}
	b.WriteString("\n## 参考集\n\n| # | 当前句 | 人工标签 |\n|---|---|---|\n")
	for i, s := range seeds {
		fmt.Fprintf(&b, "| %d | %s | %s |\n", i+1, cell(s.Text), s.Label)
	}
	return b.String()
}

// cell 清掉会破坏表格的字符（竖线、换行）。
func cell(s string) string {
	s = strings.ReplaceAll(s, "|", "｜")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// writeAtomic 先写临时文件再改名：中途失败不会留下半个种子文件。
func writeAtomic(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
