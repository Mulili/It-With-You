package text

import "strings"

// 中英混排的第一步：按书写系统把一句话切成若干段。
//
// 为什么先切分、而不是直接在 Normalize 里放行英文字母：中英两条路径的**音素集不同**
// （中文走 opencpop 的声母/韵母，英文走另一套 ARPA 音素），而且中文段要算 BERT、
// 英文段在 GPT-SoVITS 里是补零的。混在一条序列里没法只靠"跳过不认识的字"补救。
//
// 这一步刻意只做切分、不改一个字：把输入原样拼回去必须与原文完全一致（测试钉着），
// 这样后面接英文路径时，出问题的范围只会是"某一个片段"，而不是整句。

// Script 是片段所属的书写系统。
type Script int

const (
	// ScriptHan 是汉字（CJK 统一表意文字，与 isHan 的范围一致）。
	ScriptHan Script = iota
	// ScriptLatin 是拉丁字母串（含词内的撇号、连字符、数字，如 "don't"、"GPT4"）。
	ScriptLatin
	// ScriptNeutral 是既没有汉字也没有字母的片段：纯标点、纯空白、纯符号。
	// 只在"整句都没有文字"或"片段出现在开头且后面没东西可并"时出现。
	ScriptNeutral
)

// Segment 是一个片段。Text 是原文的**连续子串**，不做任何改写。
type Segment struct {
	Kind Script
	Text string
}

// String 让日志与探针输出可读（"%v" 时显示 han / latin / neutral）。
func (s Script) String() string {
	switch s {
	case ScriptHan:
		return "han"
	case ScriptLatin:
		return "latin"
	default:
		return "neutral"
	}
}

// SegmentByScript 把文本按语言边界切开。
//
// 规则（按"便于下游使用"定，不是为了好看）：
//   - 汉字连成一段，字母连成一段；
//   - 标点、空白、数字这类"中性字符"**并进前一段**；前面没有段时并进后一段。
//     于是 "这个 bug 我明天修" → 汉字"这个 "、拉丁"bug "、汉字"我明天修"，
//     而 "第3名。" 整段仍是汉字（数字与句号跟着它走，交给中文归一化处理）；
//   - 合并后如果相邻两段同类，再合成一段（"A，B" 不会碎成两段拉丁）。
//
// 该函数**不丢字**：join(Text) == 原文本。空输入返回 nil。
func SegmentByScript(s string) []Segment {
	if s == "" {
		return nil
	}
	runs := rawRuns(s)
	runs = attachNeutral(runs)
	return coalesceRuns(runs)
}

// rawRuns 先按单字符类别切成最细的游程。
func rawRuns(s string) []Segment {
	out := make([]Segment, 0, 8)
	var b strings.Builder
	cur := kindOf(0)
	for i, r := range s {
		k := kindOf(r)
		if i == 0 {
			cur = k
			b.WriteRune(r)
			continue
		}
		if k != cur {
			out = append(out, Segment{Kind: cur, Text: b.String()})
			b.Reset()
			cur = k
		}
		b.WriteRune(r)
	}
	if b.Len() > 0 {
		out = append(out, Segment{Kind: cur, Text: b.String()})
	}
	return out
}

// attachNeutral 把中性片段并到相邻的文字片段里。
//
// 优先并进**前一段**：中文标点本来就跟着前一句走（"你好。"），
// 而 "这个 bug 我明天" 里 "bug" 后面的空格跟着英文也更自然（下游 trim 一次即可）。
// 只有当它出现在最前面（没有前一段可并）时才并进后一段。
func attachNeutral(runs []Segment) []Segment {
	out := make([]Segment, 0, len(runs))
	for i := 0; i < len(runs); i++ {
		r := runs[i]
		if r.Kind != ScriptNeutral {
			out = append(out, r)
			continue
		}
		if len(out) > 0 {
			out[len(out)-1].Text += r.Text
			continue
		}
		// 开头就是中性字符：并进后面第一个片段；后面也没有就自己成一段。
		if i+1 < len(runs) {
			runs[i+1].Text = r.Text + runs[i+1].Text
			continue
		}
		out = append(out, r)
	}
	return out
}

// coalesceRuns 合并相邻的同类片段（并完中性字符后可能出现）。
func coalesceRuns(runs []Segment) []Segment {
	out := make([]Segment, 0, len(runs))
	for _, r := range runs {
		if r.Text == "" {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Kind == r.Kind {
			out[n-1].Text += r.Text
			continue
		}
		out = append(out, r)
	}
	return out
}

// kindOf 给单个字符分类。
func kindOf(r rune) Script {
	switch {
	case isHan(r):
		return ScriptHan
	case isLatinLetter(r):
		return ScriptLatin
	default:
		return ScriptNeutral
	}
}

func isLatinLetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}
