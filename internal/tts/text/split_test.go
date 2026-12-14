package text

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// 逗号太多时的规则（2026-12）：有效长度超过 16 个汉字（32）后，下一个任意标点就切；
// 完全没有标点的长串仍按 HardLen（160 = 80 汉字）硬切，不在词中间剁碎。
func TestSplitSoftMaxAtCommas(t *testing.T) {
	s := &Splitter{MaxLen: 32, MinLen: 1, HardLen: 160}
	in := "今天天气真的非常不错啊，我们一起出去走一走吧，顺便买点东西回来。"
	got := s.Split(in)
	want := []string{
		"今天天气真的非常不错啊，我们一起出去走一走吧，",
		"顺便买点东西回来。",
	}
	if len(got) != len(want) {
		t.Fatalf("切出 %d 段，期望 %d 段：%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 段 = %q，期望 %q", i, got[i], want[i])
		}
	}

	// 没有标点的长串仍按 HardLen 硬切，而不是 16 字一刀
	long := strings.Repeat("好", 100)
	parts := s.Split(long)
	if len(parts) != 2 || utf8.RuneCountInString(parts[0]) != 80 {
		t.Fatalf("无标点长串应按 80 字硬切，实际 %d 段（首段 %d 字）",
			len(parts), utf8.RuneCountInString(parts[0]))
	}
}

// 约定：每个句末标点就是一次推理任务；单次任务最多 80 个汉字。
func TestSplitByPunctuationMax80(t *testing.T) {
	s := &Splitter{MaxLen: 160, MinLen: 1}

	got := s.Split("你好。今天天气不错，我们一起出去走走吧。")
	want := []string{"你好。", "今天天气不错，我们一起出去走走吧。"}
	if len(got) != len(want) {
		t.Fatalf("切出 %d 段，期望 %d 段：%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 段 = %q，期望 %q", i, got[i], want[i])
		}
	}

	// 没有标点的长文本也要能切（否则只能等流结束才出声）
	long := strings.Repeat("好", 100)
	parts := s.Split(long)
	if len(parts) != 2 {
		t.Fatalf("100 字应为 2 段，实际 %d 段", len(parts))
	}
	if n := utf8.RuneCountInString(parts[0]); n != 80 {
		t.Errorf("第一段 %d 字，期望 80 字", n)
	}
	if n := utf8.RuneCountInString(parts[1]); n != 20 {
		t.Errorf("第二段 %d 字，期望 20 字", n)
	}
}
