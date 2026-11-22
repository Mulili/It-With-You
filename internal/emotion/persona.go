package emotion

import (
	"os"
	"path/filepath"
	"strings"
)

// 每个人格一套种子文件（按人格隔离：混在一起会互相稀释，谁都判不准）。
//
// 两个文件，读的时候取最新的那个：
//   - profile.md：第 50 条时生成，性格摘要 + 30 条代表性对话；
//   - seeds.md：  第 200 条时生成并替换，100 条对话。
//
// 目录位置由 COMPANION_EMOTION_DIR 覆盖；否则落在用户配置目录下。
// 生成物是**可读可改的 markdown**，用户手改之后下一轮自动生效（见 Library 的重建）。

// 种子文件名。
const (
	ProfileFileName = "profile.md"
	SeedsFileName   = "seeds.md"
)

// BuiltinDefinitions 是 7 类情绪标签的通用判定标准。
//
// 它**不是**某个角色的话，而是标签语义本身：换人格、换语料，这 7 行都不变。
// 放代码里的理由是冷启动——任何人格在第 50 条之前都拿它当基线，
// 不依赖仓库根那份含私人对话、不会随程序分发出去的文件。
func BuiltinDefinitions() []Seed {
	return []Seed{
		{Label: "调侃", Text: "玩笑、互怼、傲娇、嫌弃式关心。没有真实负面情绪，语气是亲昵的"},
		{Label: "关心", Text: "真的在替对方着想：劝休息、提醒正事、承诺帮忙、宠溺"},
		{Label: "生气", Text: "真的不满、烦躁、被冒犯，而不是玩笑"},
		{Label: "开心", Text: "被夸后的得意、认可、期待"},
		{Label: "惊讶", Text: "没预料到"},
		{Label: "中性", Text: "陈述事实、解释能力边界、提问"},
		{Label: "难过", Text: "真实的失落、孤单"},
	}
}

// Dir 返回某个人格的种子目录。
func Dir(personaID string) string {
	base := ""
	if d := filepath.Clean(os.Getenv("COMPANION_EMOTION_DIR")); d != "" && d != "." {
		base = d
	} else if cfg, err := os.UserConfigDir(); err == nil {
		base = filepath.Join(cfg, "agent-for-you-love", "emotion")
	} else {
		base = filepath.Join("data", "emotion")
	}
	return filepath.Join(base, personaID)
}

// ProfilePath / SeedsPath 返回两个种子文件的完整路径。
func ProfilePath(personaID string) string { return filepath.Join(Dir(personaID), ProfileFileName) }
func SeedsPath(personaID string) string   { return filepath.Join(Dir(personaID), SeedsFileName) }

// LoadPersonaSeeds 读出某个人格可用的**原话种子**，并返回来源路径（空表示没有）。
//
// 优先级：seeds.md（200 条那一版）→ profile.md（50 条那一版）→ **显式指定**的全局文件。
//
// 为什么自动发现的那份共享文件不参与：它是某一个角色的语料，拿给另一个人格用等于
// 把两套说话方式混在一起，两边都判不准。只有用户自己用 COMPANION_EMOTION_SEEDS
// 明确指定时才会共用（调试与单人格场景），日志会写明来源。
func LoadPersonaSeeds(personaID string) ([]Seed, string) {
	for _, p := range []string{SeedsPath(personaID), ProfilePath(personaID)} {
		if seeds, err := SeedsFromFile(p); err == nil && len(seeds) > 0 {
			return seeds, p
		}
	}
	if p := strings.TrimSpace(os.Getenv("COMPANION_EMOTION_SEEDS")); p != "" {
		if seeds, err := SeedsFromFile(p); err == nil && len(seeds) > 0 {
			return seeds, p
		}
	}
	return nil, ""
}
