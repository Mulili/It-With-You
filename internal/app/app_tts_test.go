package app

import (
	"testing"

	"agent-for-you-love/internal/tts/text"
)

// 开场那一块要用更短的分句上限：长逗号句里先把第一段放出来，而不是攒满 80 汉字。
func TestFirstChunkUsesSmallerSplitter(t *testing.T) {
	newSpeechForTest := func(split *text.Splitter, first *text.Splitter) *speech {
		return &speech{
			splitter:   split,
			firstSplit: first,
			jobs:       make(chan speechJob, 32),
			curID:      "m1",
		}
	}
	// 第一段约 38 个汉字后才有逗号，且全句只在末尾有句号：
	// 常规分句器（160）会一直攒到最后，首块分句器（60）应当在这个逗号处就切出来。
	long := "这一句开场白拖得很长里面有好多东西要说而且一直不说重点所以得先把前半段放出来，剩下的再慢慢说。"

	normal := newSpeechForTest(&text.Splitter{MaxLen: 160, MinLen: 1}, &text.Splitter{MaxLen: 160, MinLen: 1})
	normal.buf.WriteString(long)
	normal.flushLocked(false)
	if len(normal.jobs) != 0 {
		t.Fatalf("常规上限下这一句还没到 80 汉字，不该先切出来，实际切了 %d 块", len(normal.jobs))
	}

	short := newSpeechForTest(&text.Splitter{MaxLen: 160, MinLen: 1}, &text.Splitter{MaxLen: 60, MinLen: 1})
	short.buf.WriteString(long)
	short.flushLocked(false)
	if len(short.jobs) == 0 {
		t.Fatal("首块分句器应当在逗号处提前切出第一段")
	}
	first := <-short.jobs
	if n := len([]rune(first.text)); n >= len([]rune(long)) {
		t.Fatalf("首块应当明显短于整句：%d vs %d", n, len([]rune(long)))
	}
}
