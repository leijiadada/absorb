package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/runner"

	"absorb-agent/internal/bridge"
	"absorb-agent/internal/chat"
	"absorb-agent/internal/conf"
	"absorb-agent/internal/docadapter"
	"absorb-agent/internal/document"
	"absorb-agent/internal/extsync"
	"absorb-agent/internal/kind"
	"absorb-agent/internal/knowledge"
	"absorb-agent/internal/log"
	"absorb-agent/internal/nativehost"
	"absorb-agent/internal/obs"
	"absorb-agent/internal/ocr"
	"absorb-agent/internal/retrieval"
	"absorb-agent/internal/store"
	"absorb-agent/internal/store/storage"
	"absorb-agent/internal/telemetry/tokentracker"
	"absorb-agent/internal/upgrade"
	"absorb-agent/internal/wpsaddon"
	docextract "absorb-agent/pkg/document/extract"
	fetch_page "absorb-agent/tool/fetch_page"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// 桌面端版本号与构建时间；默认值供源码运行，正式构建由 Makefile 经 ldflags -X 注入。
// /health 特征字段与"关于"页共用。
var (
	desktopVersion = "dev"
	builtAt        = ""
)

// versionDisplay 版本展示串：注入了构建时间则一并展示。
func versionDisplay() string {
	if builtAt == "" {
		return desktopVersion
	}
	return desktopVersion + " (" + builtAt + ")"
}

// bridgePortPath 桌面端桥端口文件路径（Native Host 按同一路径读取）。
func bridgePortPath(dataRoot string) string {
	return filepath.Join(dataRoot, "bridge.port")
}

// removeBridgePort 清理由当前实例写入的端口文件；内容不是当前端口时保留，
// 避免退出流程误删新实例覆盖后的端口。
func removeBridgePort(dataRoot string, port int) {
	removePortFile(bridgePortPath(dataRoot), port)
}

// removePortFile 仅当端口文件内容与当前实例端口一致时删除，防误删新实例覆盖的端口。
func removePortFile(path string, port int) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n != port {
		return
	}
	_ = os.Remove(path)
}

func main() {
	// 升级子命令预分流：必须在 flag.Parse 之前判断——否则 "upgrade" 会被
	// flag 当作 --cli 的位置参数，被子命令解析吞掉。
	if len(os.Args) > 1 && os.Args[1] == "upgrade" {
		os.Exit(runUpgradeCLI(os.Args[2:]))
	}

	cli := flag.Bool("cli", false, "以纯命令行服务模式运行（无桌面窗口，供调试/CI 使用）")
	nativeHost := flag.Bool("native-host", false, "以 Native Messaging 宿主模式运行（由浏览器拉起，无 GUI）")
	registerNH := flag.Bool("register-native-host", false, "生成 native-host.json 并写入 Edge/Chrome 注册表（HKCU）")
	unregisterNH := flag.Bool("unregister-native-host", false, "移除 Native Messaging 注册表项")
	flag.Parse()

	// 浏览器按 native-host.json 拉起宿主时不传 flag，首参即 origin
	// （chrome-extension://<id>/ ...）——识别为宿主模式，避免误启 GUI 被
	// 单实例锁弹窗并循环拉起。
	if args := flag.Args(); len(args) > 0 && strings.HasPrefix(args[0], "chrome-extension://") {
		nativehost.RunNativeHost(args)
		return
	}

	switch {
	case *nativeHost:
		nativehost.RunNativeHost(flag.Args())
		return
	case *registerNH:
		if err := nativehost.RegisterNativeHost(); err != nil {
			fmt.Fprintf(os.Stderr, "register failed: %v\n", err)
			os.Exit(1)
		}
		return
	case *unregisterNH:
		if err := nativehost.UnregisterNativeHost(); err != nil {
			fmt.Fprintf(os.Stderr, "unregister failed: %v\n", err)
			os.Exit(1)
		}
		return
	case *cli:
		runCLI()
		return
	}
	runDesktop()
}

// coreRuntime CLI 与桌面形态共用的运行时实例集合（由 initRuntime 统一装配）。
type coreRuntime struct {
	cfg        conf.Config
	cfgH       *conf.Handle
	runner     runner.Runner
	sessionSvc *store.SessionService
	prompt     *chat.PromptBuilder
	memGate    *chat.MemoryGate
	dm         *chat.DynamicModel
	reg        *chat.RunRegistry
	bridge     *bridge.Bridge
	ksvc       *knowledge.Service
	autoAbsorb *knowledge.AutoAbsorber
	ocrMgr     *ocr.Manager
	ocrRunner  *document.OCRRunner
	token      string
}

// Close 按初始化逆序释放公共核心资源（幂等）。
func (rt *coreRuntime) Close() {
	if rt.ocrRunner != nil {
		_ = rt.ocrRunner.Close()
	}
	if rt.autoAbsorb != nil {
		rt.autoAbsorb.Stop()
	}
	if rt.runner != nil {
		_ = rt.runner.Close()
	}
	if rt.sessionSvc != nil {
		_ = rt.sessionSvc.Close()
	}
	obs.Close()
}

// initRuntime 初始化 CLI 与桌面形态共用的全部后端核心：配置 → 日志 → 观测 →
// 语义检索 → 会话与 Runner → 内嵌 HTTP 桥（路由、鉴权、超时基线单一真相源）。
func initRuntime(cfgPath string) *coreRuntime {
	// 缺失则按内嵌默认生成配置/提示词，避免 LoadConfig 因文件不存在而 panic
	ensureDefaultConfig(cfgPath)

	cfg := conf.LoadConfig(cfgPath)

	// 先初始化文件日志（logs），此后所有记录落盘、终端不再打印
	if err := log.InitLogging(cfg.Log); err != nil {
		fmt.Fprintf(os.Stderr, "init logging failed: %v\n", err)
		os.Exit(1)
	}
	// 生产链路追踪（默认关闭；失败降级为告警，不阻断服务）。
	// 桌面端 Close 另挂在 app.shutdown，此处由 rt.Close() 兜底（幂等）。
	if err := obs.Init(cfg.Telemetry, cfg.Log, telemetryOpts(cfg)...); err != nil {
		log.Warnf("[Absorb] telemetry init failed (tracing disabled): %v", err)
	}

	// 配置运行时句柄：桌面端设置页保存后热切换，CLI 端同样复用同一读取路径
	cfgH := conf.NewHandle(cfg)
	proxyFn := func() string { return cfgH.Get().Proxy.URL }

	// 语义检索装配：未配置 APIKey 时仅使用词法检索；代理经 cfgH 热生效
	setupEmbedding(cfg, proxyFn)

	r, sessionSvc, prompt, memGate, dm := startCore(cfg, cfgPath, proxyFn)

	br, token, reg, ksvc, absorber, ocrMgr, ocrRunner, err := buildBridge(cfgH, r, prompt, sessionSvc, dm, memGate)
	if err != nil {
		_ = r.Close()
		_ = sessionSvc.Close()
		obs.Close()
		log.Fatalf("build HTTP bridge failed: %v", err)
	}
	absorber.Start()

	return &coreRuntime{
		cfg:        cfg,
		cfgH:       cfgH,
		runner:     r,
		sessionSvc: sessionSvc,
		prompt:     prompt,
		memGate:    memGate,
		dm:         dm,
		reg:        reg,
		bridge:     br,
		ksvc:       ksvc,
		autoAbsorb: absorber,
		ocrMgr:     ocrMgr,
		ocrRunner:  ocrRunner,
		token:      token,
	}
}

// buildBridge 统一装配内嵌 HTTP 桥（CLI 与桌面端唯一路由真相源）：
// 共享同一套路由表、Protect 鉴权/CORS/body 上限中间件与 http.Server 超时加固。
func buildBridge(
	cfgH *conf.Handle,
	r runner.Runner,
	prompt *chat.PromptBuilder,
	sessionSvc *store.SessionService,
	dm *chat.DynamicModel,
	memGate *chat.MemoryGate,
) (*bridge.Bridge, string, *chat.RunRegistry, *knowledge.Service, *knowledge.AutoAbsorber, *ocr.Manager, *document.OCRRunner, error) {
	token, err := bridge.GenerateToken()
	if err != nil {
		return nil, "", nil, nil, nil, nil, nil, fmt.Errorf("generate bridge token: %w", err)
	}
	reg := chat.NewRunRegistry()
	// 知识持久化与 OKF 目录召回：复用后台模型视图（不继承主问答思考配置，失败自动降级规则词法）
	ksvc := knowledge.NewService(sessionSvc.Storage()).
		SetIndexPicker(knowledge.NewLLMIndexPicker(dm.Background()))
	kapi := knowledge.NewHTTP(ksvc, chat.AppName, chat.UserID)
	// 后台静默自动沉淀：复用主模型（保留思考开关），按页静默巡检 + 启动补扫
	aaCfg := cfgH.Get().AutoAbsorb
	absorber := knowledge.NewAutoAbsorber(
		ksvc, sessionSvc.Storage(), dm, chat.AppName, chat.UserID,
		knowledge.WithBusyChecker(reg.IsBusy),
		knowledge.WithEnabledFunc(func() bool { return cfgH.Get().AutoAbsorb.On() }),
		knowledge.WithIdleAfter(aaCfg.IdleDuration()),
		knowledge.WithSweepInterval(aaCfg.SweepInterval()),
		knowledge.WithStartupLimit(aaCfg.StartupMax()),
	)
	// 本地离线 OCR 按需组件管理端点（/api/ocr/*）：复用全局代理链
	ocrCfg := cfgH.Get().OCR
	ocrMgr := ocr.NewManager(
		ocr.WithInstallDir(ocrCfg.InstallDir),
		ocr.WithManifestURL(ocrCfg.ManifestURL),
		ocr.WithProxyFunc(func() string { return cfgH.Get().Proxy.URL }),
	)
	ocrAPI := ocr.NewAPI(ocrMgr)
	// 文档准备与扫描件异步 OCR 端点：代理、内容上限与 OCR 参数经 cfgH 实时读取
	docAPI, ocrRunner := newDocumentAPI(
		sessionSvc,
		cfgH,
		ocrMgr,
		func() string { return cfgH.Get().Proxy.URL },
		func() int64 { return int64(cfgH.Get().Fetch.MaxContentMB) * 1024 * 1024 },
	)

	br := bridge.New(0, versionDisplay(), token, bridge.Deps{
		Ask: chat.AskHandler(r, chat.AppName, chat.UserID, reg, chat.InvocationDeps{
			SessionSvc:  sessionSvc,
			Prompt:      prompt,
			WSFn:        func() conf.WorkingSetConfig { return cfgH.Get().WorkingSet },
			Knowledge:   ksvc,
			ProfilePath: cfgH.Get().Memory.Profile.FilePath,
			MemoryGate:  memGate,
		}),
		Cancel:       chat.CancelHandler(r, reg),
		Capabilities: chat.CapabilitiesHandler(sessionSvc, chat.AppName),
		Extra: func(mux *http.ServeMux) {
			kapi.Register(mux)
			docAPI.Register(mux)
			ocrAPI.Register(mux)
			// 扩展端会话镜像同步端点
			extsync.NewHTTP(sessionSvc.ExtMirrorStore(), chat.AppName, chat.UserID).Register(mux)
			// ask_user 提问的用户回答端点（官方 HITL 续答；OPTIONS 由 bridge.Protect 统一处理）
			mux.HandleFunc("POST /api/ask/answer", chat.AnswerHandler(r, sessionSvc, chat.AppName, chat.UserID, reg))
			// 面板可视化解析告警上报（降级率/错误类型分布观测；telemetry 关闭时仅结构化日志）
			obs.NewVisualEventHTTP().Register(mux)
			if th := obs.TraceHTTP(); th != nil { // 链路查看器（telemetry.sqlite 形态才有值）
				th.Register(mux)
			}
		},
	})
	return br, token, reg, ksvc, absorber, ocrMgr, ocrRunner, nil
}

// resolveCLIPortDir 计算 CLI 模式的端口与 token 文件目录（优先数据库目录，兜底日志目录）。
func resolveCLIPortDir(cfg conf.Config) string {
	portDir := filepath.Dir(cfg.Store.SQLite.Path)
	if portDir == "" || portDir == "." {
		portDir = filepath.Dir(cfg.Log.Dir)
	}
	return portDir
}

// serveCLI 启动 CLI 模式的桥服务，写入 cli.port 与 bridge.token，
// 阻塞至 ctx 取消后优雅停机并清理端口与 token 文件（拆分便于单测验证生命周期）。
func serveCLI(ctx context.Context, cfgPath string, rt *coreRuntime) error {
	rt.bridge.Start()
	if err := rt.bridge.StartErr(); err != nil {
		return err
	}
	port := rt.bridge.Port()
	log.Infof("Absorb agent started: http://127.0.0.1:%d (config: %s) (log: %s)", port, cfgPath, rt.cfg.Log.Dir)

	// 写入 cli.port（独立命名，避免与桌面实例的 bridge.port 互相覆盖）。
	portDir := resolveCLIPortDir(rt.cfg)
	portFile := filepath.Join(portDir, "cli.port")
	if werr := os.WriteFile(portFile, []byte(strconv.Itoa(port)), 0o644); werr != nil {
		log.Warnf("write cli port file failed: %v", werr)
	} else {
		defer removePortFile(portFile, port)
	}
	if werr := bridge.WriteTokenFile(portDir, rt.token); werr != nil {
		log.Warnf("write bridge token failed: %v", werr)
	} else {
		defer bridge.RemoveTokenFile(portDir)
	}

	<-ctx.Done()
	rt.bridge.Stop()
	return nil
}

// runCLI 命令行服务形态：与桌面端共用同一套 initRuntime / bridge.Bridge，
// 前台阻塞至 SIGINT/SIGTERM 后优雅停机并清理端口与 token 文件。
func runCLI() {
	cfgPath := "config/config.yaml"
	if len(os.Args) > 2 {
		cfgPath = os.Args[2]
	}
	if abs, err := filepath.Abs(cfgPath); err == nil {
		cfgPath = abs
	}

	rt := initRuntime(cfgPath)
	defer rt.Close()

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serveCLI(sigCtx, cfgPath, rt); err != nil {
		log.Fatalf("listen failed: %v", err)
	}
}

// newDocumentAPI 装配文档准备与扫描件异步 OCR 端点；SharedEmbedder 为 nil 时仅使用词法检索。
func newDocumentAPI(
	sessionSvc *store.SessionService,
	cfgH *conf.Handle,
	ocrMgr *ocr.Manager,
	proxyFn func() string,
	maxBytesFn func() int64,
) (*document.API, *document.OCRRunner) {
	pdfFetch := docadapter.NewPDFFetch(fetch_page.NewFetchPageService(proxyFn, maxBytesFn), proxyFn, maxBytesFn)
	svc := document.NewService(
		sessionSvc.DocumentStore(),
		docextract.NewPDFExtractor(pdfFetch),
		chat.AppName, chat.UserID,
	).WithEmbedder(retrieval.SharedEmbedder()).WithOCRInstalledFunc(func() bool {
		bin, _, _, _ := ocrMgr.ResolveBin()
		return bin != ""
	})
	ocrRunner := document.NewOCRRunner(svc, document.OCRDeps{
		BinResolver: func() string {
			bin, _, _, _ := ocrMgr.ResolveBin()
			return bin
		},
		ConfigFn: func() document.OCRRunConfig {
			c := cfgH.Get().OCR
			return document.OCRRunConfig{
				DPI:       c.DPI,
				MaxSidePx: c.MaxSidePx,
				Threads:   c.Threads,
			}
		},
		FetchBytes: pdfFetch.FetchBytes,
	})
	return document.NewAPI(svc).WithOCRRunner(ocrRunner), ocrRunner
}

// setupEmbedding 装配云端语义检索 Embedder 与可选 Reranker；未配置 APIKey 时禁用（纯词法）。
func setupEmbedding(cfg conf.Config, proxyFn func() string) {
	emb := cfg.Embedding
	if strings.TrimSpace(emb.APIKey) == "" {
		return // 未配置：纯词法
	}
	retrieval.SetSharedEmbedder(retrieval.NewOpenAICompatEmbedder(
		emb.BaseURL, emb.APIKey, emb.Model, emb.BatchSize, proxyFn))
	// 云精排（可选）：rerank_model 非空时复用云鉴权与 base_url（同款
	// /v1/rerank 风格），延迟 <1s；失败降级融合序
	if rrModel := strings.TrimSpace(emb.RerankModel); rrModel != "" {
		rrBase := emb.BaseURL
		if rrBase == "" {
			rrBase = "https://api.siliconflow.cn/v1"
		}
		retrieval.SetSharedReranker(retrieval.NewLlamaRerankClient(rrBase, rrModel, emb.APIKey, proxyFn), emb.RerankTopN)
		retrieval.SetSharedRerankLexSeed(emb.RerankLexSeed)
		log.Infof("[Absorb] cloud rerank enabled | model=%s candidates=%d lex_seed=%d", rrModel, retrieval.SharedRerankTopN(), retrieval.SharedRerankLexSeed())
	}
}

// runDesktop 桌面形态：数据根解析 → 统一核心初始化 → 内嵌 HTTP 桥 → Wails 窗口 + 托盘
func runDesktop() {
	dataRoot := resolveDataRoot()
	cfgPath := filepath.Join(dataRoot, "config", "config.yaml")

	rt := initRuntime(cfgPath)
	defer rt.Close()

	// 端口由 OS 动态分配，实际端口与鉴权 token 写入数据根供 Native 宿主与扩展发现；
	// 写失败仅告警，不影响服务运行。
	rt.bridge.Start()
	if err := rt.bridge.StartErr(); err != nil {
		log.Errorf("HTTP bridge failed to start (extension cannot connect): %v", err)
	} else {
		if werr := os.WriteFile(bridgePortPath(dataRoot),
			[]byte(strconv.Itoa(rt.bridge.Port())), 0o644); werr != nil {
			log.Warnf("write bridge port file failed (extension cannot discover port automatically): %v", werr)
		}
		if werr := bridge.WriteTokenFile(dataRoot, rt.token); werr != nil {
			log.Warnf("write bridge token failed (clients cannot authorize): %v", werr)
		}
	}

	app := NewApp(rt.cfgH, cfgPath, dataRoot, rt.runner, rt.sessionSvc, rt.reg, rt.bridge, rt.ksvc, rt.memGate, nil)
	app.ocrMgr = rt.ocrMgr

	// 桌面内嵌 WPS 加载项静态资源；无 ribbon.xml 时跳过，可用 ABSORB_WPS_ADDON_DIR 指定根目录。
	if addon, aerr := wpsaddon.Start(dataRoot); aerr != nil {
		log.Warnf("wps addon static failed to start: %v", aerr)
	} else {
		app.wpsAddon = addon
	}

	// 升级服务（桌面形态）：Notifier 经 Wails 事件推前端，PreApplyHook 做升级前备份。
	// 装配发生在 App 创建后（Notifier 需要 app.ctx），配置关闭时保持 nil。
	if rt.cfg.Upgrade.On() {
		app.upg = newUpgradeService(rt.cfg, upgradeHost{
			version: desktopVersion,
			builtAt: builtAt,
			channel: rt.cfg.Upgrade.Channel,
			dataDir: dataRoot,
		},
			upgrade.WithNotifier(updateNotifier{app: app}),
			upgrade.WithPreApply(storeMaintainer{svc: rt.sessionSvc}),
		)
	}

	wailsApp := application.New(application.Options{
		Name:        "absorb-agent",
		Description: "Agent 服务宿主 + 管理后台",
		Services: []application.Service{
			application.NewService(app),
		},
		Assets: application.AssetOptions{
			Handler: application.BundledAssetFileServer(frontendAssets),
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:               "absorb-agent-desktop-8f4a2c",
			OnSecondInstanceLaunch: app.onSecondInstance,
		},
		Windows: application.WindowsOptions{
			DisableQuitOnLastWindowClosed: true,
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		Linux: application.LinuxOptions{
			ProgramName:                   "absorb-agent-desktop",
			DisableQuitOnLastWindowClosed: true,
		},
	})
	app.wailsApp = wailsApp

	mainWin := wailsApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:             "main",
		Title:            kind.MainWindowTitle,
		Width:            960,
		Height:           680,
		MinWidth:         800,
		MinHeight:        560,
		Frameless:        true, // 无边框窗口，标题栏与窗口控制由前端实现
		BackgroundColour: application.NewRGBA(247, 248, 250, 255),
		URL:              "/",
		Windows: application.WindowsWindow{
			DisableFramelessWindowDecorations: false,
		},
	})
	app.mainWin = mainWin

	// 关窗（前端 X / Alt+F4）= 隐藏到托盘：WindowClosing 钩子拦截关闭请求转 HideToTray，
	// 托盘「退出」经 QuitApp 置位放行标志后从这里放行真实退出。两条路径统一走
	// app.HideToTray，保证 window:hidden 事件都广播到前端。
	mainWin.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if app.quitting.Load() {
			return // 托盘「退出」放行
		}
		e.Cancel()
		app.HideToTray() // 拦截本次关闭，窗口隐藏到托盘
	})
	mainWin.OnWindowEvent(events.Common.WindowMaximise, func(_ *application.WindowEvent) {
		app.emit("window:maximised")
	})
	mainWin.OnWindowEvent(events.Common.WindowUnMaximise, func(_ *application.WindowEvent) {
		app.emit("window:unmaximised")
	})
	mainWin.OnWindowEvent(events.Common.WindowRestore, func(_ *application.WindowEvent) {
		app.emit("window:unmaximised")
	})

	// 官方跨平台系统托盘：左键唤起主窗口，右键打开菜单（显示主窗口 / 退出）。
	tray := wailsApp.SystemTray.New()
	tray.SetIcon(trayIconBytes())
	tray.SetTooltip(kind.MainWindowTitle)
	trayMenu := wailsApp.NewMenu()
	trayMenu.Add("显示主窗口").OnClick(func(_ *application.Context) {
		app.ShowMainWindow()
	})
	trayMenu.AddSeparator()
	trayMenu.Add("退出").OnClick(func(_ *application.Context) {
		app.QuitApp()
	})
	tray.SetMenu(trayMenu)
	tray.OnClick(func() {
		app.ShowMainWindow()
	})
	tray.OnRightClick(func() {
		tray.OpenMenu()
	})

	if err := wailsApp.Run(); err != nil {
		log.Fatalf("desktop app exited: %v", err)
	}
}

// telemetryOpts sqlite 查看器形态选项：telemetry.sqlite 开启时把 span 落会话库的
// request_traces 表并开放 /debug/traces（endpoint 非空走 OTLP 时被忽略）。
// obs.Init 先于 startCore 建库执行，exporter 打开连接时幂等兜底建表。
func telemetryOpts(cfg conf.Config) []obs.Option {
	if !cfg.Telemetry.SQLite {
		return nil
	}
	dbPath, err := filepath.Abs(cfg.Store.SQLite.Path)
	if err != nil {
		return nil
	}
	return []obs.Option{obs.WithSQLiteStore(dbPath)}
}

// startCore 初始化日志之外的公共核心：SQLite 会话库、提示词策略、Runner（CLI/桌面共用）。
// proxyFn 返回当前代理地址，设置保存后经其即时生效（桌面端闭包捕获配置句柄）。
// 返回记忆运行时开关（与画像注入/蒸馏共用），桌面端设置页热切换记忆时翻转它；
// 另返回动态模型实例——问答与知识草稿共用，跟随"默认模型"切换即时生效。
func startCore(cfg conf.Config, cfgPath string, proxyFn func() string) (runner.Runner, *store.SessionService, *chat.PromptBuilder, *chat.MemoryGate, *chat.DynamicModel) {
	dbPath, err := filepath.Abs(cfg.Store.SQLite.Path)
	if err != nil {
		log.Fatalf("resolve db path failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		log.Fatalf("create db dir failed: %v", err)
	}
	log.Infof("SQLite path: %s", dbPath)

	sessionSvc, err := store.New(cfg.Store.Backend, dbPath)
	if err != nil {
		log.Fatalf("create storage backend %q failed: %v", cfg.Store.Backend, err)
	}

	// token 用量异步落库（旁路：失败仅告警，不影响问答主链路）。
	tokentracker.SetSink(func(rec tokentracker.Record) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := sessionSvc.InsertTokenUsage(ctx, storage.TokenUsageRecord{
			TS:               rec.TS,
			Kind:             rec.Kind,
			Model:            rec.Model,
			PromptTokens:     rec.PromptTokens,
			CompletionTokens: rec.CompletionTokens,
			ReasoningTokens:  rec.ReasoningTokens,
			TotalTokens:      rec.TotalTokens,
			CachedTokens:     rec.CachedTokens,
		}); err != nil {
			log.Warnf("[Absorb] token usage persist failed: %v", err)
		}
	})
	log.Infof("[Absorb] token tracker ready (memory agg + sqlite sink)")

	// 首启迁移：模型表为空且 config.yaml 有完整模型配置时导入为第一条默认
	migrated, err := sessionSvc.MigrateLegacyModelConfig(context.Background(), chat.AppName,
		cfg.Model.Name, cfg.Model.APIKey, cfg.Model.BaseURL,
		cfg.Model.Temperature, cfg.Model.MaxTokens, cfg.Model.Thinking.Enabled)
	if err != nil {
		log.Warnf("[Absorb] migrate model config from config.yaml failed: %v", err)
	} else if migrated {
		log.Infof("[Absorb] migrated default model from config.yaml: %s", cfg.Model.Name)
	}
	logDefaultModel(sessionSvc)

	// 记忆运行时开关：初始值取配置，设置页保存后热切换（服务常驻，仅翻转开关）
	gate := chat.NewMemoryGate(cfg.Memory.Enabled)

	prompt := chat.NewPromptBuilder(cfg.Model.Variant)
	log.Infof("prompt builder: %s (%s)", prompt.ID(), chat.PromptDigest())

	if cfg.Skills.Root != "" {
		if abs, err := filepath.Abs(cfg.Skills.Root); err == nil {
			cfg.Skills.Root = abs
		}
		log.Infof("Skills root: %s", cfg.Skills.Root)
	}

	// 动态模型：问答、摘要、画像蒸馏与知识草稿共用同一实例（跟随默认模型切换）
	dm := chat.NewDynamicModel(sessionSvc, proxyFn)
	r, err := chat.NewRunner(cfg, proxyFn, dm, prompt, sessionSvc, gate)
	if err != nil {
		log.Fatalf("create runner failed: %v", err)
	}
	return r, sessionSvc, prompt, gate, dm
}

// logDefaultModel 记录当前默认模型；未配置时告警（问答将返回引导错误）。
func logDefaultModel(sessionSvc *store.SessionService) {
	mc, err := sessionSvc.GetDefaultModelConfig(context.Background(), chat.AppName)
	switch {
	case err != nil:
		log.Warnf("[Absorb] read default model failed: %v", err)
	case mc == nil:
		log.Warnf("[Absorb] no model configured; open the desktop app 'Model' page to add one")
	default:
		log.Infof("[Absorb] default model: %s (%s | %s)", displayModelName(mc), mc.ModelID, mc.BaseURL)
	}
}
