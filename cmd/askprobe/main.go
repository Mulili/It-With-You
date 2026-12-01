// Command askprobe 用**真实提示词**跑 N 轮 Ask，测 <tone> 自标的合规率与泄漏率。
//
// 它刻意不连数据库：历史/人格/记忆全走内存实现，避免 30 轮测试把垃圾写进真实会话。
// 代价是没有记忆召回（那不影响"格式服从度"这件事）。
//
// 用法：COMPANION_TTS_TONE 会在进程内自动置 1；文本从 -file 逐行读。
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"agent-for-you-love/internal/app"
	"agent-for-you-love/internal/config"
	historystore "agent-for-you-love/internal/history/store"
	"agent-for-you-love/internal/llm"
	memorystore "agent-for-you-love/internal/memory/store"
	"agent-for-you-love/internal/persona/builtin"
	personastore "agent-for-you-love/internal/persona/store"
)

func main() {
	file := flag.String("file", "", "UTF-8 文本文件，一行一句（不足轮数就循环）")
	rounds := flag.Int("rounds", 30, "跑多少轮")
	timeout := flag.Duration("timeout", 90*time.Second, "单轮上限")
	off := flag.Bool("off", false, "关闭 tone（对照组）")
	nothink := flag.Bool("nothink", false, "关闭思考模式（对照：验证思维链是否吃掉格式）")
	flag.Parse()

	config.LoadDotEnv()
	cfg := llm.ConfigFromEnv()
	if cfg.APIKey == "" {
		fail("没有 COMPANION_LLM_API_KEY")
	}
	if *off {
		os.Setenv("COMPANION_TTS_TONE", "0")
	} else {
		os.Setenv("COMPANION_TTS_TONE", "1")
	}

	inputs := readLines(*file)
	if len(inputs) == 0 {
		fail("没有输入：用 -file 指定文本文件")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	builtins, err := builtin.Load()
	if err != nil {
		fail("加载内置人格失败：" + err.Error())
	}
	// 嵌入用于第二环（tone → 情绪 key）。不可用只是不归类，探针照常跑。
	embedder, embedStatus := openEmbedder(ctx)
	// nil 连接池 → 人格/历史/记忆全部走内存实现（不碰真实数据库）
	a := app.NewApp(llm.NewOpenAIProvider(cfg),
		personastore.OpenStore(nil, builtins),
		historystore.Open(nil),
		memorystore.Open(nil),
		embedder, embedStatus, nil)

	a.StartHeadless(ctx)
	if *nothink {
		if err := a.SetThinkingDisabled(true); err != nil {
			fail("关闭思考模式失败：" + err.Error())
		}
	}

	fmt.Printf("模型 %s · 轮数 %d · tone=%v · 思考=%v\n\n", cfg.Model, *rounds, !*off, !*nothink)

	tally := map[string]int{}
	for i := 0; i < *rounds; i++ {
		text := inputs[i%len(inputs)]
		if _, err := a.Ask(text); err != nil {
			fmt.Printf("[%02d] Ask 失败：%v\n", i+1, err)
			continue
		}
		done := a.WaitTurn(*timeout)
		ok, missing, leak, extra, last := a.ToneStats()
		mark := "✓"
		if !done {
			mark = "超时"
		}
		// 第二环是异步跑的，可能比流式结束晚几十毫秒。
		emo := "—"
		if label, score := waitEmotion(a, last, 3*time.Second); last != "" {
			if label == "" {
				emo = fmt.Sprintf("未命中 %.2f", score)
				tally["未命中"]++
			} else {
				emo = fmt.Sprintf("%s %.2f", label, score)
				tally[label]++
			}
		}
		fmt.Printf("[%02d] %s · 累计 ok=%d missing=%d leak=%d extra=%d · 情绪=%s · 最近tone=%s\n",
			i+1, mark, ok, missing, leak, extra, emo, clip(last, 40))
	}

	ok, missing, leak, extra, last := a.ToneStats()
	total := ok + missing
	fmt.Printf("\n———— 汇总 ————\n")
	fmt.Printf("总轮次 %d · 成功 %d · 缺失 %d · 泄漏 %d · 多余标签 %d\n",
		total, ok, missing, leak, extra)
	if total > 0 {
		fmt.Printf("合规率 %.0f%% · 泄漏率 %.0f%%\n",
			100*float64(ok)/float64(total), 100*float64(leak)/float64(total))
	}
	fmt.Printf("最近一次 tone：%s\n", last)
	if len(tally) > 0 {
		keys := make([]string, 0, len(tally))
		for k := range tally {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return tally[keys[i]] > tally[keys[j]] })
		fmt.Print("情绪分布：")
		for _, k := range keys {
			fmt.Printf("%s×%d  ", k, tally[k])
		}
		fmt.Println()
	}
}

// waitEmotion 等这一轮的归类结果落地（归类是异步的，可能比 WaitTurn 晚几十毫秒）。
func waitEmotion(a *app.App, tone string, timeout time.Duration) (string, float64) {
	deadline := time.Now().Add(timeout)
	for {
		label, score, t := a.ToneEmotion()
		if t == tone || time.Now().After(deadline) {
			return label, score
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// openEmbedder 只做"能加载就加载"：失败返回 nil，探针照样能测 tone 合规率，
// 只是没有第二环的归类结果。
func openEmbedder(ctx context.Context) (llm.Embedder, llm.EmbedStatus) {
	files, err := llm.LocateONNXFilesForApp("")
	if err != nil {
		fmt.Fprintln(os.Stderr, "嵌入不可用（第二环停用）：", err)
		return nil, llm.EmbedStatus{Detail: err.Error()}
	}
	t := time.Now()
	e, err := llm.NewONNXEmbedder(llm.ONNXEmbedConfig{
		RuntimePath:   files.Runtime,
		ModelPath:     files.Model,
		TokenizerPath: files.Tokenizer,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "嵌入初始化失败（第二环停用）：", err)
		return nil, llm.EmbedStatus{Detail: err.Error()}
	}
	verifyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := e.Verify(verifyCtx); err != nil {
		fmt.Fprintln(os.Stderr, "嵌入自检失败（第二环停用）：", err)
		return nil, llm.EmbedStatus{Detail: err.Error()}
	}
	fmt.Printf("嵌入就绪（%d 维，加载 %dms）\n", e.Dim(), time.Since(t).Milliseconds())
	return e, llm.EmbedStatus{Ready: true, Dim: e.Dim()}
}

func readLines(path string) []string {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		fail("打不开输入文件：" + err.Error())
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if s := strings.TrimSpace(sc.Text()); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "✗", msg)
	os.Exit(1)
}
