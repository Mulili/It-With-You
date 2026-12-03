package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"agent-for-you-love/internal/emotion"
	"agent-for-you-love/internal/history"
	"agent-for-you-love/internal/llm"
	"agent-for-you-love/internal/memory"
	"agent-for-you-love/internal/persona"
	"agent-for-you-love/internal/tool"
	"agent-for-you-love/internal/ui"
	"agent-for-you-love/internal/web"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// 这是应用的核心：App 的组装、生命周期、以及一轮对话的完整通路（Ask → stream → 落库）。
//
// 其余部分按域分在同一个包的几个文件里（Go 的分文件，不是分包——它们共享 App 的字段，
// 拆成独立包只会把依赖倒过来传一遍）：
//   - app_persona.go  人格：读取、写入、导入导出、指令抽取
//   - app_settle.go   收尾结算、话题判断、过期候选清理
//   - app_recall.go   检索注入（嵌入 + 两条线 + 注入文本渲染）
//   - app_bind.go     给界面的数据绑定：历史、记忆、应用级设置
//
// 这个划分与测试文件是对齐的（app_persona_test.go / app_settle_test.go / app_recall_test.go）。

type App struct {
	ctx context.Context
	win *ui.Window
	// trayIcon 是托盘图标的字节内容（Windows 的 systray 要求 .ico，给 png 会加载失败）。
	//
	// 由 main 注入而不是在这里 go:embed：go:embed **不允许 `..` 路径**，
	// 而图标在 build/windows/ 下，相对本包就是 ../../build/windows/icon.ico。
	// 这是 embed 的硬性限制，不是偷懒——所以只好让"离资源最近的那个包"（main）读进来再传。
	trayIcon []byte
	provider llm.Provider
	// personas 是人格存储。阶段3 用内存实现，⑥ 换成 PG（同一接口）。
	personas persona.Store
	// history 是对话历史（阶段4）：PG 是**唯一真源**，不再留内存副本。
	//
	// 敢不留副本，是因为写入频率很低（每轮两条）、读取也低（每轮一次拼上下文 +
	// 打开菜单时一次）；而"两份数据要成对维护"的代价很高——漏一处就永久不同步，
	// 症状又是"菜单里少一条"这种极难定位的问题。
	history history.Store

	// memories 是长期记忆（阶段4）：公共事实 + 本人格私有经历 + 片索引。
	// 它与 history 共用同一个连接池，但**不是同一份数据**：history 存原文、按会话取；
	// memories 存提炼出来的东西、按语义取。
	memories memory.Store
	// embedder 是嵌入后端（默认进程内 ONNX，见 internal/llm）。
	//
	// ⚠️ 它**没有"nil = 降级"这一档了**：嵌入不可用等于记忆失效，而用户明确要求过
	// "不希望用户聊完了没记忆"，所以那种情况下前端会进**阻断态**（见 embedStatus）。
	// 这里保留判空只是防御——真为 nil 时 recall / 结算那条路会直接返回。
	embedder llm.Embedder
	// embedStatus 是嵌入后端的状态（是否就绪 + 原因），给设置页与启动拦截用。
	//
	// 由 main 在组装之前探测出来注入：自检（加载模型 + 跑一次嵌入）必须早于第一帧，
	// 因为"能不能开始聊"要在界面上立刻说清楚，而不是等用户聊完一轮才发现没记忆。
	embedStatus llm.EmbedStatus

	mu sync.Mutex
	// judgeMu 串行化「话题边界」判断。
	//
	// 每轮都会起一个后台判断，用户连发几句时它们会并发跑、却在改同一段会话的状态。
	// 用 TryLock 而不是 Lock：抢不到就跳过这次——判断依据是"最新的几句"，
	// 跳过旧的那次没有损失，而排队只会让判断越来越滞后。
	judgeMu sync.Mutex
	// continuityChunk / continuityDone 记"这一片有没有已经接上上一片"。
	//
	// 为什么需要状态：摘要由后台结算，开场那一轮可能还没好。只靠"前几条消息"的窗口，
	// 要么等不到摘要、要么把它重复注入好几轮。这两个字段让摘要一就绪就补上，
	// 补过一次就不再提（下一轮它回到普通检索池，需要时按相似度召回）。
	continuityChunk string
	continuityDone  bool
	// prevCancel 是上一轮流的取消函数。context.CancelFunc 可重复调用，所以不必清理，
	// 每次新请求直接覆盖即可——省掉了"谁负责清空"的并发问题。
	prevCancel context.CancelFunc
	// msgSeq 生成**轮次 ID**：前端用它过滤掉上一轮请求的残留片段。
	//
	// 它与消息 ID 不是一回事：消息 ID 是 uuid、由 history 存储层生成、要落库；
	// 轮次 ID 只在一轮请求内有效，重启后从头数也无所谓。
	msgSeq int
	// deletedPersonas 记住已被删除的人格 ID：删人格时那一轮可能还在收尾，
	// 它的"半截回复"不能再写进历史（personaID 已失效，写进去就是孤儿数据）。
	// 集合很小且只在删人格时增长，不做清理。
	deletedPersonas map[string]bool

	// settleMu 串行化收尾结算。与 judgeMu 同一套路：抢不到就跳过这次——
	// 结算不急着这一刻完成，下一轮还有机会。
	settleMu sync.Mutex
	// settleBad 记住"这一片结算过了、但输出不可用"的片 ID。
	//
	// 为什么需要它：扫待结算的条件是"已收尾且没有摘要"，输出不可用的片会一直留在里面，
	// 于是每一轮都白烧一次调用。而这类失败是**确定的**（同样的输入还是同一份垃圾输出），
	// 所以进程内不再重试；重启后会再给一次机会。
	//
	// 注意只记"输出不可用"，网络与嵌入的失败**不记**——那些是瞬时的，值得下一轮再试。
	settleBad map[string]bool

	// thinkingDisabled 是用户的思考模式开关（应用级设置，缓存在内存里）。
	//
	// 缓存的理由：Ask 每轮都要用它决定带不带 thinking 字段，不该每次都查一遍库；
	// 而写入口只有 SetThinkingDisabled 一处，所以缓存不会走样。
	thinkingDisabled bool

	// searchDisabled 是"允许她上网"的总开关（同样是应用级设置 + 内存缓存）。
	//
	// 关掉它时**她连搜索工具都看不见**（见 tool.Availability）：让她拿着一个被禁止的能力
	// 反复试，比干脆不给她更糟——用户看到的是"她老说查不到"。
	searchDisabled bool
	// searchURL 是用户填的搜索服务地址（**原值**，可能为空）。
	//
	// 空 != 关闭联网：空表示"没填过"，此时用 defaultSearchURL（见 searchURLOrDefault）。
	// 缓存原值而不是"最终地址"，是为了设置页里显示的是他真正填的东西。
	searchURL string
	// searchExe 是用户填的搜索服务程序路径（**原值**，可能为空 = 按默认位置找）。
	searchExe string
	// embedModelDir 是用户选的嵌入模型目录（**原值**，可能为空 = 按默认位置找）。
	//
	// ⚠️ 它**只在下次启动时生效**：嵌入器由 main 在组装之前建好（要真加载几百 MB 并自检，
	// 不能等界面起来再做），所以这里的改动只影响下一次启动。见 SetEmbedModelDir。
	//
	// 只在 ONNX 后端下有意义（HTTP 后端由端点那头决定模型）。
	embedModelDir string
	// searchService 托管本机搜索服务这个**外部程序**的生死（探活 / 拉起 / 关闭）。
	//
	// 它不是依赖注入，而是"让 searchURL 那个地址真的有人在那儿"的那一半。
	// 详见 web.Service 上那段：服务没起来时用户看到的只有"她老说查不到"。
	searchService *web.Service

	// tools 是能给模型调用的工具集（阶段4.5）。
	//
	// 与其它字段不同，它**不是依赖注入**：工具表由 internal/tool 自己组（内置集合），
	// 这里持有它只是为了"给模型看哪些"与"按名字执行"来自同一张表。
	// nil 与空表等价——都表示"这一轮不带 tools 字段"（见 llm.ChatOptions.Tools）。
	tools *tool.Registry

	// lastCtxStat 是**最近一轮**的上下文构成（界面顶部那条状态条用）。
	//
	// 缓存的理由与 thinkingDisabled 不同：这个值算出来就是给人看的，
	// 而"算"这件事只有 buildMessages 会做（只有它知道发出去的是什么）。
	// 存在这里，前端重开窗口时也能立刻拿到上一次的样子，不必重算。
	lastCtxStat ui.ContextStat

	// speech 把流式正文变成语音推给前端（见 app_tts.go）。
	//
	// 懒加载：引擎要读 ~450MB 模型，不能挡在启动路径上；加载失败只停语音，对话照常。
	speech *speech

	// toneEnabled 决定这一轮要不要在提示词末尾要求先输出 <tone> 行（见 app_tone.go）。
	// 默认开；COMPANION_TTS_TONE=0 可关。
	toneEnabled bool
	// tone 是累计的合规统计（命令行探针读取；长期也会进日志排查）。
	toneMu sync.Mutex
	tone   toneStats
	// prosody 是第二环：把 <tone> 描述检索成一个情绪 key（见 internal/emotion/library.go）。
	//
	// 按人格一份：种子是"这个人怎么说话"，混用别人的语料会把风格稀释掉。
	// 懒建（第一次用到才解析文件），生成新种子后按人格失效重建。
	prosMu  sync.Mutex
	prosody map[string]*emotion.Library
	// emotionBoot 负责"聊够了就自动长出一套自己的种子"（50 条 profile / 200 条参考集）。
	// 为 nil 表示不自动生成（探针与没有数据库的场景）。
	emotionBoot *emotion.Bootstrap
	// emotionMu 串行化生成：它要一次完整调用，不能和别的轮次并发跑。
	emotionMu sync.Mutex
	// lastEmotion / lastEmotionTone 记最近一次归类结果（toneMu 保护）。
	lastEmotion     emotion.Match
	lastEmotionTone string

	// turnDone 在每轮 Ask 时重建，流式结束即关闭；只给命令行探针串行跑用。
	turnDone chan struct{}
}

// nextID 返回进程内自增的轮次编号。
func (a *App) nextID() string {
	a.msgSeq++
	return fmt.Sprintf("m%d", a.msgSeq)
}

// emit 向前端推一个事件，是**推事件的唯一出口**。
//
// ⚠️ win 为 nil 时直接丢弃，这不是"防御性编程"而是必须的：Wails 的 EventsEmit 拿到
// **非生命周期**的 ctx 会直接把进程干掉（不是返回错误）。而测试里 ctx 是
// context.Background()、win 是 nil——少了这道判断，任何走到推事件那一步的测试
// 都会把测试进程弄死（publishContextStat 当初就是这么加上的）。
//
// 集中成一个出口的理由：分散地调 runtime.EventsEmit 迟早会出现某一处忘了判断 win
// （只炸测试）或者在生产里漏推事件（只丢功能），而这两种都不容易在本地发现。
func (a *App) emit(name string, payload any) {
	if a.ctx == nil || a.win == nil {
		return
	}
	runtime.EventsEmit(a.ctx, name, payload)
}

// emitChunk 推一段正文，并同时喂给语音队列。
//
// 两件事绑在一起：漏掉任何一处都会让"界面有字、但没有声音"（或反过来），
// 而那种不一致很难定位到是这里。
func (a *App) emitChunk(id, delta string) {
	a.emit(ui.EventChatChunk, ui.ChatChunkPayload{ID: id, Delta: delta})
	if a.speech != nil {
		a.speech.Feed(id, delta)
	}
}

// NewApp 组装应用。
//
// embedder / embedStatus 是 main 探测出来的嵌入后端：能用就给出实现，不能用就给出**原因**
// （embedStatus.Ready=false）——那时前端会进阻断态，见 App.embedStatus 的注释。
// trayIcon 是托盘图标字节，见 App.trayIcon 的注释（为什么是传进来而不是 embed）。
func NewApp(provider llm.Provider, personas persona.Store, hist history.Store,
	mems memory.Store, embedder llm.Embedder, embedStatus llm.EmbedStatus, trayIcon []byte) *App {
	a := &App{provider: provider, personas: personas, history: hist,
		memories: mems, embedder: embedder, embedStatus: embedStatus, trayIcon: trayIcon,
		toneEnabled: toneEnabledFromEnv()}
	// 应用级设置读一次就缓存在内存：Ask 每轮都要用它们，不该每次都查库。
	// 读失败一律按默认继续——一个设置读不到，不该让整个应用起不来。
	if personas != nil {
		if disabled, err := personas.ThinkingDisabled(); err != nil {
			log.Printf("[app] 读取思考开关失败，按默认（开启思考）处理: %v", err)
		} else {
			a.thinkingDisabled = disabled
		}
		if disabled, err := personas.SearchDisabled(); err != nil {
			log.Printf("[app] 读取联网开关失败，按默认（允许联网）处理: %v", err)
		} else {
			a.searchDisabled = disabled
		}
		if u, err := personas.SearchURL(); err != nil {
			log.Printf("[app] 读取搜索服务地址失败，按默认地址处理: %v", err)
		} else {
			a.searchURL = u
		}
		if exe, err := personas.SearchExe(); err != nil {
			log.Printf("[app] 读取搜索服务程序路径失败，按默认位置查找: %v", err)
		} else {
			a.searchExe = exe
		}
		if dir, err := personas.EmbedModelDir(); err != nil {
			// 只是"读不到设置"，按默认位置找即可；真正的定位失败由 main 的自检报出来。
			log.Printf("[app] 读取嵌入模型目录失败，按默认位置查找: %v", err)
		} else {
			a.embedModelDir = dir
		}
	}
	// 搜索服务这一对：Service 管"地址那头有没有人"，Searcher 是往那个地址发请求的客户端。
	// 把 ensure 挂在 Searcher 上（而不是让上层记得先调），见 Searcher.ensure 的说明。
	a.searchService = web.NewService(a.searchExePath, a.searchURLOrDefault)
	a.tools = tool.Builtins(web.NewSearcher(a.searchURLOrDefault, a.ensureSearchService), web.NewReader(), a.searchEnabled)
	a.speech = newSpeech(a)
	a.prosody = map[string]*emotion.Library{}
	return a
}

// defaultSearchURL 是本机搜索服务的默认地址（OpenSERP 的默认监听端口）。
//
// 为什么给默认而不是"没配就不用"：本地已经跑着 OpenSERP 是最常见的用法，
// 默认地址让这种场景开箱即用；完全没跑的用户会看到"她查不到"——
// 这比"工具明明在、却是灰的、还要去设置里找个地址填"更好懂。
const defaultSearchURL = "http://127.0.0.1:7000"

// searchURLOrDefault 返回搜索服务地址：用户填过就用他的，没填过用默认。
func (a *App) searchURLOrDefault() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.searchURLOrDefaultLocked()
}

// searchEnabled 是给工具用的"允许联网吗"（见 tool.WebSearch.Enabled）。
func (a *App) searchEnabled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.searchDisabled
}

// searchExePath 按优先级找搜索服务的可执行文件：
//  1. 设置里填的路径（用户明确指定，最优先）
//  2. 应用可执行文件**同目录**（把 openserp.exe 放在应用旁边就能用；
//     build/bin 已被 gitignore，所以放那儿不会进版本库）
//  3. 系统 PATH 里的 openserp
//
// 都找不到返回空串——那表示"不托管进程"。上层会**如实说出来**（见 warmSearchService），
// 而不是让它退化成"她老说查不到"。
func (a *App) searchExePath() string {
	a.mu.Lock()
	custom := strings.TrimSpace(a.searchExe)
	a.mu.Unlock()
	if custom != "" {
		return custom
	}

	// 两个名字都试：Windows 上是 .exe，其余平台没有后缀。
	// 不去 import runtime 判平台——那个名字在本文件里已经被 wails 的 runtime 占了，
	// 而且"多试一个名字"本来就没有代价。
	names := []string{"openserp.exe", "openserp"}

	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Dir(exe)
		for _, name := range names {
			p := filepath.Join(dir, name)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	for _, name := range names {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// ensureSearchService 保证搜索服务在跑（幂等）。两处调它：
// 启动时后台调一次（让她随时能搜），以及**每次搜索之前**（服务中途挂了也能自己起来）。
func (a *App) ensureSearchService(ctx context.Context) error {
	if !a.searchEnabled() {
		return errors.New("联网已被关掉")
	}
	if a.searchService == nil {
		return errors.New("搜索服务未初始化")
	}
	return a.searchService.Ensure(ctx)
}

// warmSearchService 是启动时的后台预热：把外部服务拉起来，不拖慢启动。
//
// 起不来时**说出来**（气泡 + 日志）：这正是这个功能存在的意义——
// 不然用户看到的只有"她老说查不到"，既不知道原因，也不知道去哪儿改。
func (a *App) warmSearchService() {
	if !a.searchEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := a.ensureSearchService(ctx); err != nil {
		log.Printf("[app] 搜索服务不可用：%v", err)
		a.Say("联网搜索服务没起来，搜索会用不了（设置 → 联网 里可以指定程序位置）")
		return
	}
	log.Printf("[app] 搜索服务就绪：%s", a.searchService.Status().Message)
}

// Startup 由 Wails 在应用启动时调用，此后 runtime 才可用。
//
// 导出是为了跨包：main 要把它作为 OnStartup 回调传进去（见 main.go 的 wails.Run）。
func (a *App) Startup(ctx context.Context) {
	a.ctx = ctx
	a.win = ui.NewWindow(ctx)

	ui.StartTray(ui.TrayOptions{
		Icon:           a.trayIcon,
		Tooltip:        "常驻助手",
		OnToggleWindow: a.ToggleWindow,
		OnSay:          func() { a.Say("我是助手哦") },
		OnQuit:         a.Quit,
	})

	log.Println("[app] 启动完成：窗口 + 系统托盘就绪")

	// 启动时把上次没结算完的补上：可能是上次退出得急，也可能是发消息那几轮没赶上。
	// 放后台跑，不拖慢启动——结算一次要几秒，而它跟"能不能开始聊"没有关系。
	go a.settlePending()

	// 语音引擎也在后台预热：加载七条会话要十几秒，等用户说完第一句才开始就太晚了。
	// 失败只记一条日志（见 app_tts.engine），对话照常。
	if a.speech != nil {
		go a.speech.engine()
	}

	// 顺手清一次过期的「她学到的」：应用关着的那段时间没有结算，候选不会自己过期。
	// 也放后台：它是维护动作，与"能不能开始聊"同样无关。
	go a.pruneStaleCandidates()

	// 再顺手核对一遍归档规则的索引：兜住"应用关着的时候改了库"，以及上次嵌入时服务不可用。
	// 归档层"不注入、但可被检索回来"——索引没建好，它就等于被删了。
	go a.indexArchivedRules()

	// 把搜索服务拉起来（外部程序，见 web.Service）。也放后台：
	// 它要等一个进程就绪（1~2 秒），而"能不能开始聊"不依赖它。
	go a.warmSearchService()
}

// Shutdown 由 Wails 在应用退出时调用（导出理由同 Startup）。
func (a *App) Shutdown(ctx context.Context) {
	ui.StopTray()
	// 关掉**我们拉起的**搜索服务：我们起了它，就该在退出时收走，
	// 否则每启动一次留一个孤儿进程。用户自己起的（或探测到已在跑的）它不会碰。
	if a.searchService != nil {
		a.searchService.Stop()
	}
	// 存储若持有资源（PG 连接池），在这里释放。两个 store 都实现了 io.Closer，
	// 但真正关池的只有 persona：池是全应用共用的那一个，history 的 Close 是空操作——
	// 若它也去关，先被调到的那个就会把池关掉、另一个立刻失效。
	if c, ok := a.personas.(io.Closer); ok {
		if err := c.Close(); err != nil {
			log.Printf("[persona] 关闭存储失败: %v", err)
		}
	}
	if c, ok := a.history.(io.Closer); ok {
		if err := c.Close(); err != nil {
			log.Printf("[history] 关闭存储失败: %v", err)
		}
	}
	// 嵌入器持有 ONNX 会话，退出时释放它。**不去销毁 ONNX Runtime 的全局环境**：
	// 那是进程级的东西，销毁时机必须晚于所有会话，交给进程退出更安全（见 ONNXEmbedder.Close）。
	if c, ok := a.embedder.(io.Closer); ok {
		if err := c.Close(); err != nil {
			log.Printf("[embed] 关闭嵌入器失败: %v", err)
		}
	}
	log.Println("[app] 已退出")
}

// Say 让桌宠说一句话。
//
// 文本通过 Wails Events 推给前端，由 Bubble.vue 渲染成气泡。
// 之所以不用「返回值」而用「事件」：阶段2 接入 LLM 后，说话会由后端流式主动发起，
// 方向天然是 Go → 前端。这里先用同一条通路，后面接 LLM 时不必改架构。
func (a *App) Say(text string) {
	a.emit(ui.EventSay, ui.SayPayload{
		Text: text,
		At:   time.Now().UnixMilli(),
	})
}

// Ask 把用户这句话交给模型，然后立刻返回本轮的消息 ID；
// 回复内容通过 chat:chunk / chat:done / chat:error 三个事件流式推给前端。
//
// 为什么必须立刻返回：绑定给前端的方法，前端 await 它时是在等返回值。
// 在这里等模型说完，界面就一直是卡住的——这正是流式输出要走事件的原因。
func (a *App) Ask(text string) (string, error) {
	if a.ctx == nil {
		return "", errors.New("应用尚未准备就绪")
	}
	if a.history == nil {
		return "", errors.New("历史存储未就绪")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil
	}

	ctx, cancel := context.WithCancel(a.ctx)

	a.mu.Lock()
	if a.prevCancel != nil {
		a.prevCancel() // 掐掉上一轮，保证同时只有一个流
	}
	a.prevCancel = cancel
	// 上一轮的语音也要立刻闭嘴：新问题意味着用户不想再听旧的
	if a.speech != nil {
		a.speech.Stop()
	}
	// 这一轮归属"当前人格"：历史按人格隔离，回复也要写回它所属的那一份
	personaID := a.activePersonaID()
	// 轮次 ID：前端据此过滤片段，与落库的消息 ID 无关
	id := a.nextID()
	// 思考开关是 a 的字段，在锁内取出来交给 goroutine，别让后台再去碰它
	noThinking := a.thinkingDisabled
	// 探针用的回合完成信号（见 WaitTurn）：每轮重建，旧的那一轮会关掉自己手里那个。
	done := make(chan struct{})
	a.turnDone = done
	a.mu.Unlock()

	// 回头把上一段已聊完、却还没整理的补结算（见 settlePending）。
	//
	// 触发点选在**这里**（而不是写完这一轮之后）是有意的：待结算的片属于"上一段"，
	// 它的最后一条回复是好几秒前写下的，此刻结算不会读到半截内容。
	// 放在后面则可能和正在流式的这一轮撞上——读到刚写一半的片。
	go a.settlePending()

	// 先确定"这一轮写进哪段会话的哪一片"：
	// 话题没聊完就接着上一段；而片写到阈值时会在**这次发言之前**切开、另起一片——
	// 所以片边界永远落在用户发言处，一个问答对不会被从中间切开。
	sess, err := a.history.EnsureSession(personaID)
	if err != nil {
		return "", fmt.Errorf("准备会话失败: %w", err)
	}
	chunk, err := a.history.EnsureChunk(sess.ID, history.ChunkMaxRunes, history.ChunkMaxMessages)
	if err != nil {
		return "", fmt.Errorf("准备分片失败: %w", err)
	}

	// 用户这句话**先写库、再读**：这样读出来的消息列表天然包含它，
	// 不必在拼上下文时手工追加——少一处容易漏的地方。
	if _, err := a.history.AppendMessage(history.Message{
		SessionID: sess.ID,
		ChunkID:   chunk.ID,
		PersonaID: personaID,
		Role:      llm.RoleUser,
		Content:   text,
		Status:    history.StatusOK, // 用户这句话在发出时就是完整的
	}); err != nil {
		// 写不进去就不往下走：历史是硬性要求，缺一条会让后续上下文错位
		return "", fmt.Errorf("保存消息失败: %w", err)
	}

	msgs, err := a.chunkMessages(chunk.ID)
	if err != nil {
		return "", err
	}
	// 新一段的开头几轮：把上一片接上（见 continuityBlock）。
	//
	// 不能只看"第一条消息"：摘要由后台结算（settlePending），开场那一轮可能还没生成出来。
	// 所以在开场窗口内继续尝试：先用上一片最后两句话顶上，等摘要结算好就自动换成摘要；
	// 摘要补过一次就不再重复（见 shouldInjectContinuity）。
	prev, hasPrev, err := a.history.PreviousChunk(personaID, chunk.ID)
	if err != nil {
		log.Printf("[recall] 查上一片失败，本轮不做开场衔接: %v", err)
	}
	active := err == nil && hasPrev &&
		a.shouldInjectContinuity(chunk.ID, len(msgs), prev.Summary != "")
	excludeChunkID := ""
	if active {
		excludeChunkID = prev.ID
	}
	// 想在拼上下文之前：它是这一轮里唯一的嵌入调用，跑完才有东西可注入（见 recall）
	rec := a.recall(personaID, sess.ID, msgs, excludeChunkID)
	if active {
		if block := a.continuityBlock(prev); block != "" {
			rec.Text = block + rec.Text
			src := fmt.Sprintf("摘要 %d 字", utf8.RuneCountInString(prev.Summary))
			if prev.Summary == "" {
				src = "原文兜底"
			}
			log.Printf("[recall] 开场衔接：接上一片 %s（%s）", relativeDay(prev.EndedAt), src)
		}
	}
	// "现在"每轮都给（见 currentTimeLine）。它和回忆共用一个 system 块，
	// 位置在最后一条用户消息之前——每轮都在变，放在这里不会打掉前缀缓存。
	rec.Text = currentTimeLine() + "\n" + rec.Text
	full := a.buildMessages(personaID, msgs, rec)

	go a.stream(ctx, id, sess.ID, chunk.ID, personaID, full, noThinking, rec, done)
	// 顺带看一眼这句话里有没有"长期要求"（粗筛命中才会真的调一次模型）。
	// 它有自己的 ctx 与超时，不会因为用户紧接着发下一句而被取消。
	go a.handleDirective(text)
	// 再顺带判断这一句是否结束了当前话题。同样是后台任务：判定之后，
	// 下一轮 EnsureSession 就不会再复用这段会话，新会话自然开始（边界滞后一轮，无妨）。
	go a.judgeTopic(sess.ID, tailMessages(msgs, history.TopicJudgeContextLimit))
	// 顺带看一眼"她聊够了吗"：满 50 条长 profile、满 200 条换参考集。
	// 同样是后台任务，且自带门槛与冷却，绝大多数轮次进来只是读一次计数。
	go a.maybeGrowSeeds(personaID)
	return id, nil
}

// Cancel 中止正在进行的回复（前端「停止」按钮）。
func (a *App) Cancel() {
	a.mu.Lock()
	cancel := a.prevCancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if a.speech != nil {
		a.speech.Stop()
	}
}

// tailMessages 取最后 n 条消息（不足则全给）。
//
// 返回的是子切片：底层数组来自 Ask 里刚读出来的新切片，之后不会再被改，
// 所以交给 goroutine 是安全的。
func tailMessages(msgs []llm.Message, n int) []llm.Message {
	if n <= 0 || len(msgs) <= n {
		return msgs
	}
	return msgs[len(msgs)-n:]
}

// chatJSON 发一次"只输出 JSON"的调用，返回模型的原始输出。
//
// 抽出来是因为同样的三行在 judgeTopic / settleChunk / handleDirective 里各写了一遍。
// 那三处都不关心流式、也不关心多轮，只要一个 JSON 字符串——而手抄的写法一旦分叉
// （比如某处漏了 JSON: true），症状是"那个功能偶尔解析失败"，很难定位到是这里。
//
// 超时与取消由调用方通过 ctx 控制：三处的时间预算不同（判话题 30 秒、结算 90 秒）。
func (a *App) chatJSON(ctx context.Context, system, user string) (string, error) {
	return a.provider.Chat(ctx, []llm.Message{
		{Role: llm.RoleSystem, Content: system},
		{Role: llm.RoleUser, Content: user},
	}, llm.ChatOptions{JSON: true})
}

// buildMessages 组装发给模型的消息：人格 system（若有）+ **当前片的**消息 + 本轮的回忆。
//
// 五点刻意如此：
//   - system **不写进历史**：用户不该在历史列表里看到系统提示词，切换人格也才会立即生效；
//   - 人格每轮现拼：所以改人格、改规则、用户提了新要求，下一轮就生效，不需要重启；
//   - 只喂**当前片**：分片带来的收益就在这里——上下文边界天然给出，
//     不再需要"只发最近 N 轮"那种截断。更早的内容要靠记忆召回，而不是一路全带上；
//   - 预算截断发生在 persona.BuildSystemPrompt 内（超预算先截 recent 层，主体与 core 永不截）；
//   - recall **不写进历史**，且位置压在末尾（见下面注释）。
//
// 它顺便算出**这一轮的上下文由什么构成**并推给界面（见 ui.ContextStat 与 publishContextStat）：
// 这件事只有在这里能做对——只有它同时握着人格、历史、回忆这三样。
// 所以别把这段挪去别处"复用"，那只会算出与真正发出去的东西不一致的假数字。
func (a *App) buildMessages(personaID string, msgs []llm.Message, rec recallResult) []llm.Message {
	// 先算不依赖人格的那几段。**一律按字符数**（与 ChunkMaxRunes 同一量纲），
	// 不能用 len()：那是字节数，一个中文 3 个字节，比例会整体歪掉。
	stat := ui.ContextStat{
		Capacity:     history.ChunkMaxRunes,
		MessageLimit: history.ContextMessagesLimit,
		Messages:     len(msgs),
		Recall:       utf8.RuneCountInString(rec.Text),
		RecallFacts:  rec.Facts,
		RecallChunks: rec.Chunks,
		RecallRules:  rec.Rules,
	}
	// msgs 的最后一条就是本轮用户说的话（见 Ask 里"先写库、再读"），单独拆出来——
	// 用户想分清的是"我这一句"与"之前的历史"，混在一起就看不出来了。
	for i, m := range msgs {
		if i == len(msgs)-1 {
			stat.Prompt = utf8.RuneCountInString(m.Content)
			continue
		}
		stat.History += utf8.RuneCountInString(m.Content)
	}

	if a.personas == nil {
		a.publishContextStat(stat)
		return msgs
	}

	snap := a.personas.Snapshot()
	active, ok := findPersona(snap.Personas, personaID)
	if !ok {
		a.publishContextStat(stat)
		return msgs
	}
	// 她自己在对话里琢磨出来的倾向。拿不到就当这一轮没有情调——
	// 少一段"偶尔可以这样"不该让整轮对话失败，而它本来也不是每轮非有不可的东西。
	mood, err := a.personas.ListCandidates(personaID, moodInjectLimit)
	if err != nil {
		log.Printf("[persona] 读取「她学到的」失败，本轮不注入: %v", err)
		mood = nil
	}
	system, dropped, injected := persona.BuildSystemPrompt(active, snap.Rules, mood)
	if dropped > 0 {
		log.Printf("[persona] 「%s」有 %d 条规则或倾向超出注入预算，本轮未注入", active.Name, dropped)
	}
	// 她问过、还在等他回话的那件事，这一轮要让她开口（见 downgradeAskNote）。
	//
	// 接在人格段之后、而不是像回忆块那样压在末尾：那一小段属于"她这一轮的心思"，
	// 与人格是一体的。代价是这几轮的前缀缓存会失效（它在变动），
	// 但"等她回话"是个短暂状态（要么他答了、要么这条永不提了），可以接受。
	//
	// ⚠️ 字数算进"人格"那一段（ContextStat.Persona），这样状态条上的四段之和
	// 仍然等于真正发出去的体量（有测试钉着这条）。
	if ask, ok := pendingDowngrade(snap.Rules); ok {
		system += downgradeAskNote(ask)
	}
	// 语气自标（见 app_tone.go）：只在开关打开时追加，默认不影响任何现有行为。
	// 它算进"人格"那段字数——状态条上的四段之和要等于真正发出去的体量。
	if a.toneEnabled {
		system += toneInstruction
	}
	stat.Persona = utf8.RuneCountInString(system)

	// 刷新「她学到的」的"最后一次被提起"（见 persona.Candidate.LastUsedAt）。
	//
	// 用 BuildSystemPrompt 返回的**那一份**（真的进了情调区的候选），而不是候选全集：
	// 被同槽位新观察顶掉的、以及被情调预算挤掉的，都**不该**算作"提起过"——
	// 否则它们的时钟一直在走，就永远不会过期。情调区有自己的预算之后，
	// 这个集合是精确的（它不再与人格规则抢同一笔钱，见 MoodBudgetRunes）。
	a.touchCandidates(injected)

	out := make([]llm.Message, 0, len(msgs)+2)
	if strings.TrimSpace(system) != "" {
		out = append(out, llm.Message{Role: llm.RoleSystem, Content: system})
	}
	if rec.Text == "" {
		a.publishContextStat(stat)
		return append(out, msgs...)
	}
	if len(msgs) == 0 {
		a.publishContextStat(stat)
		return append(out, llm.Message{Role: llm.RoleSystem, Content: rec.Text})
	}

	// 回忆插在**最后一条消息之前**（那是本轮用户说的话），而不是接在人格提示词后面：
	// 人格与历史那一段才是"每轮都一样"的前缀，把这条每轮都在变的回忆压到末尾，
	// 前缀缓存才不会被它打掉（4.7 记过这个坑）。
	out = append(out, msgs[:len(msgs)-1]...)
	out = append(out, llm.Message{Role: llm.RoleSystem, Content: rec.Text})
	out = append(out, msgs[len(msgs)-1])
	a.publishContextStat(stat)
	return out
}

// publishContextStat 记下这一轮的上下文构成，并推给界面（界面顶部那条状态条）。
//
// 两件事一起做、而不是只推事件：前端刚打开（或重开窗口）时它还没在听事件，
// 得靠 ContextStat() 主动来问一次；两边都从这一个字段取，才不会有"两个真相"。
func (a *App) publishContextStat(s ui.ContextStat) {
	s.Total = s.Persona + s.History + s.Recall + s.Prompt

	a.mu.Lock()
	a.lastCtxStat = s
	a.mu.Unlock()

	// 推事件的判断（win 为 nil 就丢弃）统一在 emit 里，见那里的说明
	a.emit(ui.EventContextStat, s)
}

// requireStore 统一处理"存储未就绪"。
func (a *App) requireStore() error {
	if a.personas == nil {
		return fmt.Errorf("人格存储未就绪")
	}
	return nil
}

// maxToolRounds 是一轮对话里最多执行几轮工具调用。
//
// 上限的意义：模型偶尔会陷进「调工具 → 拿到结果 → 再调同一个」的循环，
// 而每多一轮都是一次完整的模型调用（几秒 + 钱）。3 轮足够覆盖正常链路
// （查时间后回答、搜索后抓正文再回答）。到上限后**不再给工具**，逼她用现有的东西收尾——
// 直接掐断的话可能一个字正文都没有，那一轮就没东西可落库了。
const maxToolRounds = 3

// stream 跑完一整轮回复：可能是"她直接说完"，也可能是"她要调工具、拿到结果接着说"。
//
// sessionID / chunkID 决定这条回复写进哪段会话的哪一片；personaID 决定它属于哪个人格——
// 即使用户中途切了人格、或聊开了新话题，这条回复仍然属于"当初被问的那个人、那一次对话"。
//
// noThinking 是这一轮的思考开关（由 Ask 在锁内读出后传入，不在这里读 a 的字段）。
//
// 工具循环的形状：
//
//	ChatStream（带 tools）→ 她吐出正文 + 可能带上 tool_calls
//	   ├─ 没有 tool_calls → 收尾（落库 / done / 计数 / 结算）
//	   └─ 有 → 把这一轮的 assistant 消息（含 tool_calls + 思维链）回灌
//	          → 逐个执行工具 → 每个结果作为 tool 消息回灌 → 再 ChatStream
//
// **中间过程不落库**，这是有意的取舍：她调了什么、拿到什么，只活在这一次循环的 msgs 里
// （那是局部变量）。历史表里只该有「角色 + 正文」这种能直接给人看的对话，
// 而 tool 消息是协议 JSON——落库之后每处读历史的地方都要判「这条要不要折叠成人话」
// （见 operation.md 的历史投影）。代价是下一轮她不记得自己查过什么，
// 而这对于"查时间"这类一次性信息没有损失：结论已经写在她那句话里了。
func (a *App) stream(ctx context.Context, id, sessionID, chunkID, personaID string, msgs []llm.Message, noThinking bool, rec recallResult, done chan struct{}) {
	var answer strings.Builder // 各轮正文拼起来，就是她这一轮说的话

	// 语气自标（见 app_tone.go）：整轮共用一个过滤器——工具轮次可能先吐 tool_calls，
	// tone 出现在最终那一轮，按"轮"重置会把工具轮错算成不合规。
	tf := newToneFilter(a.toneEnabled)
	// 这一轮的语气只送去归类一次：tone 在第一轮就定下来了，后面几个工具轮不用重复检索。
	emotionSent := false
	defer close(done)
	defer a.recordTone(tf)

	for round := 0; ; round++ {
		// 到上限就不再带工具（见 maxToolRounds）
		opts := llm.ChatOptions{DisableThinking: noThinking}
		if round < maxToolRounds {
			opts.Tools = a.toolSpecs()
		}

		content, calls, reasoning, canceled, err := a.streamRound(ctx, id, msgs, opts, tf)
		tf.rounds++
		tf.tools += len(calls)
		tf.reasonRunes += utf8.RuneCountInString(reasoning)
		// 第二环：语气 → 情绪 key（异步，不占用流式通路）。
		if tf.tone != "" && !emotionSent {
			emotionSent = true
			go a.resolveEmotion(personaID, tf.tone)
		}
		if err != nil {
			// 走到这里说明请求还没发出去（缺 Key、网络不通、4xx）。
			// 历史里保留用户这句，方便重试
			a.emit(ui.EventChatError, ui.ChatErrorPayload{ID: id, Message: err.Error()})
			if a.speech != nil {
				a.speech.Stop()
			}
			return
		}
		if canceled {
			// 用户点了停止、发了新问题、或切了人格——这不是错误，安静收场。
			// 已收到的半截内容照样进历史，但标成 canceled：菜单要能把它和正常回复区分开。
			body, _ := stripRecallUsage(answer.String() + content)
			a.appendAssistant(sessionID, chunkID, personaID, body, ui.StatusCanceled)
			if a.speech != nil {
				a.speech.Stop()
			}
			return
		}

		// 轮次之间补一个换行：她先说「我看一眼」、再接着说结论，两句话不该黏成一句。
		// 这里补的那一个字符也要推给前端，否则界面里看到的东西与落库的不一致
		if answer.Len() > 0 && content != "" {
			answer.WriteString("\n")
			a.emitChunk(id, "\n")
		}
		answer.WriteString(content)

		if len(calls) == 0 {
			break // 她说完了，没有要调的工具
		}

		// 她要调工具：先把她这一轮说的话（含 tool_calls 与思维链）原样回灌。
		//
		// ReasoningContent 必须带上：官方硬规则是"assistant 做过工具调用的那一轮，
		// 两个 user 消息之间要回传思维链"，不回传会直接报错。她没开思考模式时它是空串，
		// 而 omitempty 会让这个字段根本不出现——两种情况都对。
		msgs = append(msgs, llm.Message{
			Role:             llm.RoleAssistant,
			Content:          content,
			ToolCalls:        calls,
			ReasoningContent: reasoning,
		})
		for _, tc := range calls {
			// 耗时工具先给个"她正在…"的提示（查时间这类零延迟的不发，见 announceTool）
			a.announceTool(id, tc.Function.Name)
			out := a.callTool(ctx, tc)
			if ctx.Err() != nil {
				// 执行期间用户点了停止：把已吐出的内容按"被打断"收尾
				body, _ := stripRecallUsage(answer.String())
				a.appendAssistant(sessionID, chunkID, personaID, body, ui.StatusCanceled)
				return
			}
			msgs = append(msgs, llm.Message{Role: llm.RoleTool, ToolCallID: tc.ID, Content: out})
		}
	}

	// 收尾。正文里可能还扣着 [[used:…]] 标记——落库前剥掉（它只是给她自己看的账）
	body, used := stripRecallUsage(answer.String())
	a.appendAssistant(sessionID, chunkID, personaID, body, ui.StatusOK)
	a.emit(ui.EventChatDone, ui.ChatDonePayload{ID: id})
	// 正文结束：把最后那句没等到标点的尾巴也送去合成
	if a.speech != nil {
		a.speech.Done(id)
	}

	// 计数归口：只给她**真的用到了**的那些 +1（见 markUsed）。
	// 放在这里而不是 recall 里，是因为只有读完整段回复才知道她到底用到了哪几条。
	a.markUsed(rec.Refs, used, sessionID)

	// 回复落库之后再扫一次待结算的片（第三个触发点，另外两个见 settlePending 的注释）。
	//
	// 为什么偏偏在这里：**话题一收尾，那段内容当场就离开上下文**——下一轮 EnsureSession 开的是
	// 新会话、新片，chunkMessages 只带新片的消息，旧话题从此只能靠记忆召回。
	// 而结算要一次 LLM 调用（几秒到十几秒）；若等下一轮开头才开始，用户下一句问起旧话题时
	// 摘要还没进库，检索必然是空的——正好错过最需要它的那一刻。
	// 放在这里，它就能在用户读回复、打字的那几秒里结算完。
	go a.settlePending()
}

// streamRound 跑一轮流式输出：把正文增量推给前端，返回这一轮的完整结果。
//
// 推流时的**尾部缓冲**（pending + safePrefixLen）在这里：它防的是 [[used:…]] 标记
// 在界面上闪一下——标记在最末尾，而一个块可能正好把它切开。
// **每轮独立缓冲**：标记只可能出现在整段回复的最末尾（最后一轮），
// 中间那些轮次的结尾不可能正好是标记的前缀，所以轮末直接 flush 是安全的。
//
// 返回值里的 canceled 表示"这一轮被用户中止"（不是错误，半截内容照样有用）；
// err 只在**请求还没发出去**时非 nil。
func (a *App) streamRound(ctx context.Context, id string, msgs []llm.Message, opts llm.ChatOptions, tf *toneFilter) (
	content string, calls []llm.ToolCall, reasoning string, canceled bool, err error) {

	ch, err := a.provider.ChatStream(ctx, msgs, opts)
	if err != nil {
		return "", nil, "", false, err
	}

	var full strings.Builder    // 这一轮的完整输出，含可能出现在末尾的 [[used:…]]
	var pending strings.Builder // 还没判定"能不能推给前端"的尾巴
	for chunk := range ch {     // 必须读到底：提前 return 会让生产端 goroutine 永久阻塞
		if chunk.Err != nil {
			if errors.Is(chunk.Err, context.Canceled) || errors.Is(chunk.Err, context.DeadlineExceeded) {
				return full.String(), nil, "", true, nil
			}
			return "", nil, "", false, chunk.Err
		}
		if chunk.Done {
			// 这一轮结束了：tone 若还没收尾，就把缓冲按正文放出（工具轮次里 buf 为空，
			// 不会误判——见 toneFilter.RoundEnd 的说明）。
			if tail := tf.RoundEnd(); tail != "" {
				full.WriteString(tail)
				a.emitChunk(id, tail)
			}
			// 工具调用与思维链挂在收尾那一帧上（见 llm.Chunk 的说明）
			return full.String(), chunk.ToolCalls, chunk.Reasoning, false, nil
		}
		if chunk.Content == "" {
			continue
		}
		// 语气自标（见 app_tone.go）：<tone> 段既不进正文、也不进历史，
		// 所以这里先过滤再写 full——full 最终会被落库。
		delta := tf.Feed(chunk.Content)
		if delta == "" {
			continue
		}
		full.WriteString(delta)
		pending.WriteString(delta)

		// 只推"确定不是标记开头"的那一段：标记在最末尾，而一个块可能正好把 "[[used:" 切开，
		// 这一块里认不出来。尾巴留着，等下一块拼齐再决定——否则它会在界面上闪一下。
		if s := pending.String(); true {
			if n := safePrefixLen(s); n > 0 {
				a.emitChunk(id, s[:n])
				pending.Reset()
				pending.WriteString(s[n:])
			}
		}
	}

	// 通道关闭却没等到收尾帧（provider 约定会发，这里是防御）：按"她说完了"处理，
	// 不带 tool_calls——万一是被截断的，拼出来的参数也不是合法的调用
	if tail := tf.RoundEnd(); tail != "" {
		full.WriteString(tail)
		pending.WriteString(tail)
	}
	if s := pending.String(); s != "" {
		if i := strings.Index(s, recallUsageOpen); i < 0 {
			a.emitChunk(id, s)
		} else if i > 0 {
			a.emitChunk(id, s[:i])
		}
	}
	return full.String(), nil, "", false, nil
}

// toolSpecs 返回给模型的工具声明（空表 → 请求里不带 tools 字段）。
func (a *App) toolSpecs() []llm.Tool {
	if a.tools == nil {
		return nil
	}
	return a.tools.Specs()
}

// callTool 执行一次工具调用，**永远返回一段可以给模型看的文本**。
//
// 为什么错误也变成文本、而不是往外抛：这是 function calling 的标准姿态——
// 模型拿到「这个工具失败了」能自己决定怎么办（换个说法、或者老实说查不到），
// 而我们抛错只会让整轮对话断在半截。参数坏掉、工具名编错，都属于这一类。
func (a *App) callTool(ctx context.Context, tc llm.ToolCall) string {
	if a.tools == nil {
		return "当前没有可用的工具"
	}
	out, err := a.tools.Call(ctx, tc.Function.Name, tc.Function.Arguments)
	if err != nil {
		log.Printf("[tool] %s 调用失败: %v", tc.Function.Name, err)
		return "调用失败：" + err.Error()
	}
	log.Printf("[tool] 调用了 %s，返回 %d 字", tc.Function.Name, utf8.RuneCountInString(out))
	return out
}

// announceTool 给**耗时**工具推一条"她正在…"的提示。
//
// 为什么要按工具区分：查时间几乎瞬间返回，若也推一条提示，界面上会闪一下
// （"正在看时间…"还没来得及显示就已经变成了答案），反而像卡顿。
// 联网搜索要几秒、读一页更久，那才是必须提示的——见 ui.EventToolRunning。
func (a *App) announceTool(id, name string) {
	label := toolNotice(name)
	if label == "" {
		return // 零延迟的工具不提示
	}
	a.emit(ui.EventToolRunning, ui.ToolRunningPayload{ID: id, Tool: name, Label: label})
}

// toolNotice 把工具名翻成给人看的一句话；返回空串表示"不用提示"。
//
// 文案留在后端：工具名是协议里的东西（前端不该认识 web_search 这种英文标识），
// 加新工具时也只改这一处。
func toolNotice(name string) string {
	switch name {
	case "web_search":
		return "正在线上对线…"
	case "read_page":
		return "正在成为孙吧黄牌…"
	default:
		return ""
	}
}

// appendAssistant 把这一轮的回复写进**它所属的那一片**。
// status 区分"正常说完"与"被用户打断"。
//
// 写失败只记日志、不外抛：回复已经流式展示给用户了，收不回来；
// 而且这个函数跑在 goroutine 里，也没有调用方能接住错误。
func (a *App) appendAssistant(sessionID, chunkID, personaID, content, status string) {
	if content == "" {
		return
	}

	a.mu.Lock()
	deleted := a.deletedPersonas[personaID]
	a.mu.Unlock()
	// 人格刚被删掉：这条回复属于一个已不存在的人，写进去就是孤儿数据
	//（删人格时会掐掉那一轮，但它的收尾可能晚于删除动作）
	if deleted {
		return
	}

	// 写库是 IO，不持锁做：锁内只读那个小 map
	if _, err := a.history.AppendMessage(history.Message{
		SessionID: sessionID,
		ChunkID:   chunkID,
		PersonaID: personaID,
		Role:      llm.RoleAssistant,
		Content:   content,
		Status:    status,
	}); err != nil {
		log.Printf("[history] 写入回复失败（回复已展示给用户，无法回退）: %v", err)
	}
}

// ShowWindow 显示窗口。
func (a *App) ShowWindow() { a.win.Show() }

// HideWindow 隐藏窗口（收进托盘）。
func (a *App) HideWindow() { a.win.Hide() }

// ToggleWindow 在显示 / 隐藏之间切换。
func (a *App) ToggleWindow() { a.win.Toggle() }

// SetMenuOpen 由前端在打开 / 关闭历史菜单时调用，用于临时加高窗口。
func (a *App) SetMenuOpen(open bool) { a.win.SetMenuOpen(open) }

// Quit 退出应用。
func (a *App) Quit() { runtime.Quit(a.ctx) }
