package app

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"agent-for-you-love/internal/emotion"
)

// toneInstruction 要求模型在正文前先写一行 <tone>。
//
// 为什么放主提示词而不是单独调用：实测独立调用的意图描述要 0.9~1.6 秒，
// 而第一句正文 0.4~0.8 秒就到了——它永远赶不上。写进主提示词则搭同一条流，
// 顺序天然正确，代价只有 ~0.3 秒的输出 token（实测 P50 甚至为负，被抖动吞掉）。
//
// 默认开启（真实提示词 60 轮实测：思考模式下合规 93%、标签泄漏 0）。
// COMPANION_TTS_TONE=0/false/off 可关掉。
const toneInstruction = `

输出格式（硬性要求，每一轮、每一条回复都必须遵守，哪怕只有一两个字）：
第一条输出必须是单独一行的语气标签：
<tone>30~60 字的语气描述</tone>
标签之后另起一行，再写给用户的回复正文。
标签里写你这句话实际传达的语气（表面在做什么、实际传达什么、关系姿态），
不要复述用户的话，不要解释这个标签。
禁止省略标签；禁止把标签内容写进正文；正文里不要再出现 tone 字样。`

func toneEnabledFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("COMPANION_TTS_TONE"))) {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// toneFilter 从流式正文里剥掉 <tone>…</tone> 段，并记录它有没有按格式写。
//
// 三个失败形态都要能区分，否则日志看不出问题出在哪：
//   - 没写（missing）：正文里压根没有 tone 段 → 用默认语气；
//   - 写坏（missing）：有 <tone> 但没有闭合 → 不能把标签念出来；
//   - 泄漏（leak）：正文里又出现 tone 字样 → 必须剥掉，且要计数。
type toneFilter struct {
	enabled bool
	done    bool
	missing bool
	leak    bool
	extra   int
	buf     strings.Builder
	tone    string
	// raw 是整轮正文的原始流（截断保存），排查 missing 时看"标签是不是出现在别处"。
	raw strings.Builder
	// 轮次统计：missing 时用来区分"工具轮/思维链把格式吃掉了"这种情况。
	rounds      int
	tools       int
	reasonRunes int
}

func newToneFilter(enabled bool) *toneFilter {
	return &toneFilter{enabled: enabled}
}

// Feed 吃进一段流式正文，返回可以推给前端的部分（可能为空：还在等 tone 收尾）。
func (f *toneFilter) Feed(delta string) string {
	if !f.enabled {
		return delta
	}
	// 诊断用：留存原始流（只留开头几 KB，够看出标签形态）
	if f.raw.Len() < 6000 {
		f.raw.WriteString(delta)
	}
	if f.done {
		return f.scrub(delta)
	}

	f.buf.WriteString(delta)
	s := f.buf.String()
	trimmed := strings.TrimLeft(s, " \t\r\n")

	switch {
	case strings.HasPrefix(trimmed, "<tone>"):
		if i := strings.Index(trimmed, "</tone>"); i >= 0 {
			f.tone = strings.TrimSpace(trimmed[len("<tone>"):i])
			f.done = true
			rest := strings.TrimLeft(trimmed[i+len("</tone>"):], "\r\n")
			f.buf.Reset()
			return f.scrub(rest)
		}
		// 写了开头却迟迟不闭合：放弃等待，按"写坏"处理。
		if utf8.RuneCountInString(trimmed) > 300 {
			f.done = true
			f.missing = true
			f.buf.Reset()
			return f.scrub(strings.TrimPrefix(trimmed, "<tone>"))
		}
		return ""
	case trimmed != "" && !strings.HasPrefix("<tone>", trimmed):
		// 第一个字就不是标签的开头 → 它压根没打算写。
		f.done = true
		f.missing = true
		f.buf.Reset()
		return f.scrub(trimmed)
	}
	return "" // 空白，或 "<to" 这种可能还在拼标签的前缀
}

// RoundEnd 在一轮流式结束时调用：没写完就按正文放出，避免整段被扣住。
//
// 工具轮次可能一个正文字都没有（只回 tool_calls），那时 buf 为空、不做判定，
// 留到下一轮继续等——否则会把"工具轮没有 tone"错算成不合规。
func (f *toneFilter) RoundEnd() string {
	if !f.enabled || f.done || f.buf.Len() == 0 {
		return ""
	}
	f.done = true
	f.missing = true
	s := f.buf.String()
	f.buf.Reset()
	return f.scrub(s)
}

// Finish 在一整轮对话结束时调用，只补一次"完全没写"的判定。
func (f *toneFilter) Finish() {
	if !f.enabled || f.done || f.buf.Len() == 0 {
		return
	}
	f.done = true
	f.missing = true
	f.buf.Reset()
}

// headOf 取前 160 字做日志快照（单行，避免日志被正文冲垮）。
func headOf(s string) string {
	r := []rune(strings.TrimLeft(s, " \t\r\n"))
	if len(r) > 160 {
		r = r[:160]
	}
	return strings.ReplaceAll(string(r), "\n", "⏎")
}

// scrub 去掉正文里残留的 tone 标签。看到标签就说明模型没完全听话，计一次 extra。
func (f *toneFilter) scrub(s string) string {
	if !strings.Contains(s, "tone>") {
		return s
	}
	f.leak = true
	for {
		i := strings.Index(s, "<tone>")
		if i < 0 {
			break
		}
		rest := s[i:]
		j := strings.Index(rest, "</tone>")
		if j < 0 {
			s = s[:i]
			break
		}
		s = s[:i] + rest[j+len("</tone>"):]
		f.extra++
	}
	if strings.Contains(s, "</tone>") {
		s = strings.ReplaceAll(s, "</tone>", "")
		f.extra++
	}
	return s
}

type toneStats struct {
	ok      int
	missing int
	leak    int
	extra   int
	last    string
}

// recordTone 汇总这一轮的 tone 情况并打日志（每轮一行，便于统计合规率）。
func (a *App) recordTone(tf *toneFilter) {
	if tf == nil || !tf.enabled {
		return
	}
	tf.Finish()

	a.toneMu.Lock()
	switch {
	case tf.tone != "":
		a.tone.ok++
		a.tone.last = tf.tone
	default:
		a.tone.missing++
	}
	if tf.leak {
		a.tone.leak++
	}
	a.tone.extra += tf.extra
	ok, miss, leak, extra := a.tone.ok, a.tone.missing, a.tone.leak, a.tone.extra
	a.toneMu.Unlock()

	status := "ok"
	if tf.tone == "" {
		status = "missing"
	}
	if tf.leak {
		status += "+leak"
	}
	detail := ""
	if tf.tone == "" {
		// missing 的全量证据：原始流的开头 + 体量 + 轮次构成。
		// 有了这三样就能区分"真没写"、"标签写去了别处"、"被工具轮/思维链吃掉"。
		detail = fmt.Sprintf(" · 轮=%d 工具=%d 思维链=%d字 正文=%d字 · 原始开头：%s",
			tf.rounds, tf.tools, tf.reasonRunes,
			utf8.RuneCountInString(tf.raw.String()), headOf(tf.raw.String()))
	}
	log.Printf("[tone] %s（%d 字）%s · 累计 ok=%d missing=%d leak=%d extra=%d",
		status, utf8.RuneCountInString(tf.tone), detail, ok, miss, leak, extra)
}

// ToneStats 返回累计的 tone 统计，供命令行探针读取。
func (a *App) ToneStats() (ok, missing, leak, extra int, last string) {
	a.toneMu.Lock()
	defer a.toneMu.Unlock()
	return a.tone.ok, a.tone.missing, a.tone.leak, a.tone.extra, a.tone.last
}

// libraryFor 取某个人格的向量库，没有就按需建一个（只解析文件，不嵌入）。
//
// 种子 = 7 条通用标签定义 + 这个人的原话。原话优先读人格目录下的 seeds.md / profile.md，
// 都没有时退回共享模板（见 LoadPersonaSeeds 的说明）。
func (a *App) libraryFor(personaID string) *emotion.Library {
	a.prosMu.Lock()
	defer a.prosMu.Unlock()

	if lib, ok := a.prosody[personaID]; ok {
		return lib
	}
	if a.embedder == nil || personaID == "" {
		return nil
	}
	utts, src := emotion.LoadPersonaSeeds(personaID)
	seeds := append(emotion.BuiltinDefinitions(), utts...)
	lib := emotion.NewLibrary(a.embedder, seeds)
	a.prosody[personaID] = lib
	if src == "" {
		log.Printf("[emotion] 「%s」没有自己的种子，先用 %d 条通用标签定义（满 %d 条自动生成）",
			personaID, len(seeds), emotion.ProfileThreshold)
	} else {
		log.Printf("[emotion] 「%s」语气种子 %d 条（定义 %d + 原话 %d，%s）",
			personaID, len(seeds), len(seeds)-len(utts), len(utts), src)
	}
	return lib
}

// dropLibrary 让某个人格的库在下一轮重建（种子文件刚被重写过）。
func (a *App) dropLibrary(personaID string) {
	a.prosMu.Lock()
	delete(a.prosody, personaID)
	a.prosMu.Unlock()
}

// SetEmotionBootstrap 注入"聊够了自动长种子"的执行器。
//
// 由 main 组装（它才握着连接池）；探针不注入，于是不会在测试里偷偷写文件。
func (a *App) SetEmotionBootstrap(b *emotion.Bootstrap) {
	a.emotionBoot = b
}

// maybeGrowSeeds 在后台检查一次生成门槛（50 条出 profile、200 条出参考集）。
//
// 串行 + 抢不到就跳过：生成要一次完整调用（几十秒），没必要排队，下一轮再来就行。
func (a *App) maybeGrowSeeds(personaID string) {
	if a.emotionBoot == nil || !a.emotionMu.TryLock() {
		return
	}
	defer a.emotionMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	changed, err := a.emotionBoot.Maybe(ctx, personaID)
	if err != nil {
		log.Printf("[emotion] 种子生成未完成（%s）：%v", personaID, err)
		return
	}
	if changed {
		a.dropLibrary(personaID)
	}
}

// resolveEmotion 把这一轮的语气描述检索成一个情绪 key（第二环）。
//
// 异步调用：它要嵌入一次（十几毫秒到几百毫秒），不能挡住正在流的正文。
// 现在只产出 key 与日志——参考音频（音色 × 情绪）还没素材，音频那一侧先欠着。
func (a *App) resolveEmotion(personaID, tone string) {
	if strings.TrimSpace(tone) == "" {
		return
	}
	lib := a.libraryFor(personaID)
	if lib == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	start := time.Now()
	m, err := lib.Classify(ctx, tone)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		log.Printf("[emotion] 归类失败（%dms）：%v", ms, err)
		return
	}

	a.toneMu.Lock()
	a.lastEmotion, a.lastEmotionTone = m, tone
	a.toneMu.Unlock()

	if m.Label == "" {
		reason := fmt.Sprintf("差值不足（%.2f vs %s %.2f）", m.Score, m.RunnerUp, m.RunnerUpScore)
		if m.Score < emotion.MinScore {
			reason = fmt.Sprintf("低于阈值 %.2f", emotion.MinScore)
		}
		log.Printf("[emotion] 未命中：%s（%dms）← %s", reason, ms, headOf(tone))
		return
	}
	log.Printf("[emotion] %s（%.2f，次高 %s %.2f，%dms）← %s",
		m.Label, m.Score, m.RunnerUp, m.RunnerUpScore, ms, headOf(tone))
}

// ToneEmotion 返回最近一次归类结果（命令行探针用；将来语音按它选参考音频）。
func (a *App) ToneEmotion() (label string, score float64, tone string) {
	a.toneMu.Lock()
	defer a.toneMu.Unlock()
	return a.lastEmotion.Label, a.lastEmotion.Score, a.lastEmotionTone
}

// StartHeadless 只设置运行 ctx，不建窗口、不启托盘。
//
// 给命令行探针用：Ask 要求 ctx 非空，而探针只需要"跑一轮对话"，
// 不需要 Wails 的生命周期。窗口相关的 emit 在 win==nil 时本来就会丢弃。
func (a *App) StartHeadless(ctx context.Context) {
	a.ctx = ctx
}

// WaitTurn 等当前这一轮流式结束（探针用来串行跑 30 条）。
func (a *App) WaitTurn(timeout time.Duration) bool {
	a.mu.Lock()
	ch := a.turnDone
	a.mu.Unlock()
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	case <-time.After(timeout):
		return false
	}
}
