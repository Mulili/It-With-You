// Command emoprobe 验收第二环：语气描述 → 情绪 key 的检索准确率。
//
// 输入文件每行「人工标签<TAB>语气描述」。它不经过任何模型，只量"嵌入 + 种子检索"
// 这一段，所以换种子、改阈值之后可以直接重跑对比：
//
//	go run ./cmd/emoprobe -file samples.tsv -seeds both
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"agent-for-you-love/internal/config"
	"agent-for-you-love/internal/emotion"
	"agent-for-you-love/internal/llm"
)

func main() {
	file := flag.String("file", "", "样本文件，每行「人工标签<TAB>语气描述」")
	seedMode := flag.String("seeds", "both", "种子来源：utt（她的原话）/def（标签定义）/both")
	timeout := flag.Duration("timeout", 30*time.Second, "单句超时")
	flag.Parse()

	config.LoadDotEnv()
	if *file == "" {
		fail("用 -file 指定「标签<TAB>语气描述」的文本文件")
	}
	runVector(*file, *seedMode, *timeout)
}

// runVector 逐条归类并打印期望/实际，最后给出准确率与"有标签"的条数。
func runVector(file, seedMode string, timeout time.Duration) {
	embedder := openLocalEmbedder()
	path := emotion.LocateSeeds()
	if path == "" {
		fail("找不到 " + emotion.SeedFileName)
	}
	seeds, err := loadSeeds(path, seedMode)
	if err != nil {
		fail("读取参考集失败：" + err.Error())
	}
	lib := emotion.NewLibrary(embedder, seeds)
	fmt.Printf("种子 %d 条（%s，模式 %s）\n\n", len(seeds), path, seedMode)

	f, err := os.Open(file)
	if err != nil {
		fail("打不开样本文件：" + err.Error())
	}
	defer f.Close()

	var total, correct, hit int
	var sumScore float64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		want, text, ok := strings.Cut(line, "\t")
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		m, err := lib.Classify(ctx, strings.TrimSpace(text))
		cancel()
		if err != nil {
			fmt.Printf("✗ %v\n", err)
			continue
		}
		total++
		sumScore += m.Score
		got := m.Label
		if got == "" {
			got = "（未命中）"
		}
		mark := "✗"
		if m.Label == strings.TrimSpace(want) {
			correct++
			hit++
			mark = "✓"
		} else if m.Label != "" {
			hit++
		}
		fmt.Printf("%s 期望 %s / 得到 %s %.2f（次高 %s %.2f）\n   %s\n",
			mark, strings.TrimSpace(want), got, m.Score, m.RunnerUp, m.RunnerUpScore, clip(text, 60))
	}
	if total > 0 {
		fmt.Printf("\n准确 %d/%d = %.0f%%（有标签 %d，均分 %.2f）\n",
			correct, total, 100*float64(correct)/float64(total), hit, sumScore/float64(total))
	}
}

// loadSeeds 按模式装载种子：utt=她的原话，def=标签定义，both=两者都放进去。
func loadSeeds(path, mode string) ([]emotion.Seed, error) {
	switch mode {
	case "utt":
		return emotion.SeedsFromFile(path)
	case "def":
		return emotion.DefinitionsFromFile(path)
	case "both":
		defs, err := emotion.DefinitionsFromFile(path)
		if err != nil {
			return nil, err
		}
		utts, err := emotion.SeedsFromFile(path)
		if err != nil {
			return nil, err
		}
		return append(defs, utts...), nil
	default:
		return nil, fmt.Errorf("未知的 seeds 模式 %q", mode)
	}
}

// openLocalEmbedder 加载进程内嵌入；失败直接退出（这个工具就是来量检索的）。
func openLocalEmbedder() llm.Embedder {
	files, err := llm.LocateONNXFilesForApp("")
	if err != nil {
		fail("嵌入不可用：" + err.Error())
	}
	e, err := llm.NewONNXEmbedder(llm.ONNXEmbedConfig{
		RuntimePath:   files.Runtime,
		ModelPath:     files.Model,
		TokenizerPath: files.Tokenizer,
	})
	if err != nil {
		fail("嵌入初始化失败：" + err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := e.Verify(ctx); err != nil {
		fail("嵌入自检失败：" + err.Error())
	}
	fmt.Printf("嵌入就绪（%d 维）\n", e.Dim())
	return e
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
