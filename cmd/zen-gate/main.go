// zen-gate: a local tray gateway that exposes the OpenCode Zen free lane as
// OpenAI/Anthropic-compatible APIs and auto-configures installed agents.
// Usage of the free lane remains subject to the upstream provider's terms.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"zen-gate/internal/agents"
	"zen-gate/internal/announce"
	"zen-gate/internal/autotag"
	"zen-gate/internal/gateway"
	"zen-gate/internal/lane"
	"zen-gate/internal/logx"
	"zen-gate/internal/notify"
	"zen-gate/internal/qoderhub"
	"zen-gate/internal/store"
	"zen-gate/internal/subs"
	"zen-gate/internal/tray"
	"zen-gate/internal/unblock"
	"zen-gate/internal/update"
	"zen-gate/internal/window"
)

// zoneNames maps the Attachment Manager zone ids to something readable in a log
// line. Only 3 matters in practice; the rest are here so a diagnostic never has
// to be a bare number.
var zoneNames = map[string]string{
	"0": "Local machine",
	"1": "Intranet",
	"2": "Trusted sites",
	"3": "Internet",
	"4": "Restricted sites",
}

// unblockStartup clears the download zone stream from this executable's folder
// and reports what it did.
//
// Deliberately silent when there is nothing to do: this runs on every launch,
// and an already-clean install (the overwhelmingly common case) must not write
// a line to the log each time.
func unblockStartup(logger *logx.Logger) {
	res := unblock.Near()
	if !res.Any() {
		return
	}
	for _, t := range res.Scanned {
		if t.Err != nil {
			logger.Debugf("Releasing the lock failed %s: %v", filepath.Base(t.Path), t.Err)
			continue
		}
		if !t.Cleared {
			continue
		}
		zone := t.ZoneID
		if name, ok := zoneNames[zone]; ok {
			zone = name
		}
		if zone == "" {
			zone = "Unknown source"
		}
		logger.Infof("Download lock released (%s): %s — the next double-click won't trigger SmartScreen", zone, filepath.Base(t.Path))
	}
}

// mainHwnd is the main window handle, captured at OnReady.
var mainHwnd uintptr

// windowHidden tracks tray-hide state for focus-aware notifications.
var windowHidden bool

func main() {
	// Process-level crash visibility.
	//
	// The Windows build is linked with -H=windowsgui, so a panic's stderr has
	// nowhere to go: the process dies silently while the tray and the sidecar
	// disappear, and the only symptom is clients seeing requests cut off. The
	// gateway already recovers panics inside HTTP handlers, but a panic on any
	// other goroutine still takes the whole process down — leave a stack behind
	// so that failure is diagnosable.
	defer func() {
		if p := recover(); p != nil {
			writeCrash(p)
			panic(p) // keep the crash semantics: non-zero exit, watchdog restarts
		}
	}()

	// DPI awareness before any window (main window or tray) exists.
	window.SetProcessDPIAwareness()

	noTray := flag.Bool("no-tray", false, "console mode: no tray icon/window, log to stdout")
	port := flag.Int("port", 0, "override listen port")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	// ZEN_GATE_HEADLESS: env-var form of -no-tray for supervisors that pass
	// environment, not argv (docker, systemd, launchd). Any non-empty value
	// except "0"/"false" (case-insensitive) enables it. The -no-tray path
	// below is the complete headless mode already — it never calls window.Run,
	// so no tray and no window are created — one flag is the whole switch.
	if v := os.Getenv("ZEN_GATE_HEADLESS"); v != "" && !strings.EqualFold(v, "0") && !strings.EqualFold(v, "false") {
		*noTray = true
	}
	if *showVersion {
		fmt.Println("zen-gate", gateway.Version)
		return
	}

	st, err := store.Open()
	if err != nil {
		fmt.Println("open store:", err)
		// Same silent-exit class as the bind failure (issue #44): a corrupt or
		// unwritable data dir otherwise looks like a dead double-click.
		window.FatalAlert("Zen Gate can't start",
			fmt.Sprintf("Reading the data directory failed: %v\n\n"+
				"If config.json under %%APPDATA%%\\zen-gate (Windows) / ~/.config/zen-gate is corrupt,\n"+
				"Fix or delete that directory and try again.", err))
		os.Exit(1)
	}
	logger := logx.New(st.Home)
	defer logger.Close()
	logger.SetStdout(*noTray)

	// Strip the "downloaded from the Internet" zone stream off the files that
	// shipped next to this binary.
	//
	// A released build arrives via browser or GitHub, so Windows stamps
	// ZoneId=3 on it. Explorer reads that stamp through the Attachment Manager
	// *before* CreateProcess, which routes the next double-click through
	// SmartScreen; an unsigned or self-signed binary has no cloud reputation
	// there, so the user gets the "Windows 已保护你的电脑" wall even though the
	// program itself is fine. The stamp is plain file metadata owned by the
	// user, so once we are running we can delete it and stop the wall from
	// coming back on the next launch. Failing to clear it is not fatal — the
	// gateway must start regardless — so problems stay at debug level.
	unblockStartup(logger)

	window.SetAppUserModelID("zen-gate.gateway")

	// Headless second instances (dev/test against a separate ZEN_GATE_HOME)
	// opt in via ZEN_GATE_ALLOW_MULTI; the tray app keeps the single-instance
	// guarantee.
	if os.Getenv("ZEN_GATE_ALLOW_MULTI") == "" && !window.AcquireSingleInstance(`Local\zen-gate-instance`, "Zen Gate · local free-model gateway") {
		logger.Infof("second launch: focused the running instance instead")
		return
	}

	cfg := st.Config()
	if *port > 0 {
		// Publish the override through Mutate and re-read, rather than writing
		// into the snapshot: everything below (and the gateway's own bind) reads
		// the port back through Config().
		st.Mutate(func(c *store.Config) { c.Port = *port })
		cfg = st.Config()
	}
	// v5: providers saved before model selection existed hold full catalog
	// dumps — trim them to the recommended picks so the 模型 page shows only
	// what was actually chosen.
	if n := gateway.MigrateProviderSelections(st); n > 0 {
		logger.Infof("Trimmed the custom provider models to the recommended list for %d providers (the old version saved the whole catalog)", n)
	}
	update.CleanupBackup() // remove the previous binary left by 一键更新
	// Which binary this is matters in a container: a GUI build has no tray to
	// fail without, but a headless one silently has no window at all, so the log
	// line names the flavour instead of leaving an operator to guess.
	if headlessBuild {
		logger.Infof("zen-gate %s started (headless build, port %d, proxy %s)", gateway.Version, cfg.Port, cfg.ProxyMode)
	} else {
		logger.Infof("zen-gate %s started (port %d, proxy %s)", gateway.Version, cfg.Port, cfg.ProxyMode)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ln := lane.NewLane()
	ln.SetDefaultMaxTokens(cfg.DefaultMaxTokens)
	// Per-channel files: the gate reads channels/<id>.json, and every catalog
	// rebuild rewrites each channel's roster into its own file.
	ln.SetChannelGate(st.ChannelEnabled)
	ln.OnChannelRoster = func(channel string, models []lane.ModelInfo) {
		rows := make([]store.ChannelModel, 0, len(models))
		for _, m := range models {
			rows = append(rows, store.ChannelModel{ID: m.ID, Name: m.Name,
				ContextWindow: m.ContextWindow, MaxOutput: m.MaxOutput,
				Vision: m.Vision, Reasoning: m.Reasoning})
		}
		st.WriteChannelRoster(channel, rows)
	}
	ln.SetExposeRegion(cfg.ExposeRegion)
	ln.SetFailover(cfg.FailoverEnabled, cfg.FailoverMax)
	// Smart routing: master switch + failover ordering strategy + the runtime
	// first-token sample ring that the latency strategy ranks by.
	ln.SetSmartRouting(cfg.SmartRouting)
	ln.SetStrategy(cfg.RoutingStrategy)
	// WorkBuddy prompt-cache hint: off unless the user turned it on (live A/B
	// first). Read at boot and again on every settings save.
	ln.SetWorkBuddyCacheKey(cfg.WorkBuddyCacheKey)
	ln.SetTTFTSource(func(model string) int64 {
		avg, _ := st.TTFTStats(model)
		return avg
	})
	// Persisted capability tags (AI tagger / live probes / the public capacity
	// reference) are replayed into the catalog inside gateway.New, which also
	// guards the CapsOnly rows and retries effort-suffixed ids — no boot loop
	// here.
	ln.LoadThrottleNotes(quotaNotesFromStore(st.SnapshotQuota()))
	ln.SetThrottleUpdate(func(model string, note lane.ThrottleNote) {
		qn := store.QuotaNote{ThrottledAt: note.ThrottledAt, CooldownUntil: note.CooldownUntil, LastOK: note.LastOK}
		for _, e := range note.Episodes {
			qn.Episodes = append(qn.Episodes, store.QuotaEpisode{Start: e.Start, End: e.End})
		}
		st.SetQuotaNote(model, qn)
	})
	lane.SetProxy(cfg.ProxyMode, cfg.ProxyURL)
	// WorkBuddy 账号渠道：config 是账号池的落盘处，lane 持运行态（选号、冷却、
	// 租约）。上游每次刷新都轮换 refresh token，lane 通过 persist 回调把新
	// token 对按账号写回 config。
	ln.Logf = logger.Infof
	ln.SetWorkBuddyAccounts(cfg.WorkBuddyAccounts)
	ln.SetWorkBuddyPersist(func(a lane.WBAccount) {
		st.UpsertWorkBuddyAccount(a)
		_ = st.Save()
	})
	// CodeArts 账号渠道：同一套账号快照 + 轮换回写。STS 临时凭证到期前由
	// lane 用 refresh token 换新（refresh 绑定 DPoP 密钥与 code_verifier，
	// 这三样与凭证同存同灭）。
	ln.SetCodeArtsAccount(cfg.CodeArts)
	ln.SetCodeArtsPersist(func(a lane.CAAccount) {
		st.Mutate(func(c *store.Config) { c.CodeArts = a })
		_ = st.Save()
	})
	// ZCode / TRAE 账号渠道: these logins are minted by this gateway itself (a
	// device-authorization flow and a browser callback respectively), so the
	// pool here is the only copy — there is nothing to import and nothing to
	// keep in sync with another app.
	ln.SetZCodeAccounts(cfg.ZCodeAccounts)
	ln.SetZCodePersist(func(a lane.ZCodeAccount) {
		st.UpsertZCodeAccount(a)
		_ = st.Save()
	})
	ln.SetTraeAccounts(cfg.TraeAccounts)
	ln.SetTraePersist(func(a lane.TraeAccount) {
		st.UpsertTraeAccount(a)
		_ = st.Save()
	})
	// The six preset channels share one pool: each entry names its own channel,
	// and the credential is whatever that vendor hands the user.
	ln.SetExtAccounts(cfg.ExtAccounts)
	ln.SetExtPersist(func(a lane.ExtAccount) {
		st.UpsertExtAccount(a)
		_ = st.Save()
	})
	// 订阅轮询:sidecar manager wires into the gateway, the lane rotator and
	// every shutdown path below.
	mgr := subs.NewManager(st, logger.Infof)
	if cfg.SubsEnabled && len(cfg.Subscriptions) > 0 {
		go func() {
			// A failed first pull used to be final: every later request then
			// dialed straight out (rotate with no rotator degrades to a plain
			// dial) and nothing said so. Retry once a minute until it works,
			// the subscription is switched off, or the process exits (#121).
			for attempt := 1; ; attempt++ {
				pullCtx, pullCancel := context.WithTimeout(ctx, 3*time.Minute)
				err := mgr.Apply(pullCtx)
				pullCancel()
				if err == nil {
					break
				}
				logger.Errorf("Starting subscription rotation failed (attempt %d): %v", attempt, err)
				if !st.Config().SubsEnabled {
					return
				}
				select {
				case <-time.After(time.Minute):
				case <-ctx.Done():
					return
				}
			}
			if st.Config().ProxyMode == "rotate" {
				lane.SetProxy("rotate", "")
				lane.SetRotator(mgr)
				logger.Infof("Subscription rotation started (%d healthy nodes)", mgr.Healthy())
			}
		}()
	}
	notify.SetEnabled(cfg.Notifications)
	// Probe first-token samples feed the persisted per-model average.
	ln.OnProbeResult = func(r lane.ProbeResult) {
		st.AddTTFTSample(r.Model, r.TTFTMs)
	}
	reg := agents.NewRegistry(st)
	gw := gateway.New(ln, st)
	// A probe verdict that says available overturns the batch auto-hide that
	// was standing on the model: healthy models re-enter the pickers without
	// a restart.
	ln.OnProbeResult = func(r lane.ProbeResult) {
		if r.State == lane.StateAvailable {
			gw.ClearAutoHidden(r.Model)
		}
	}
	gw.SetAgents(reg)
	// Warm the Detect cache: the first /state after boot would otherwise shell
	// out to every installed agent (~3s on Windows) and the dashboard would
	// paint an empty shell until it returned.
	go reg.Views()
	gw.SetSubs(mgr)
	gw.SetLogger(logger)
	gw.ApplyLogSettings(cfg)
	// AI capability tagger: classifies provider model ids (and fills the lane
	// catalog's unverified audio/file fields) using the free lane itself.
	tagger := autotag.New(ln, st, logger.Infof)
	tagger.SetEnabled(cfg.AutoTagEnabled)
	tagger.Start(ctx)
	gw.SetTagger(tagger)
	enqueueUntagged := func() {
		ids := []string{}
		for _, p := range st.Config().Providers {
			for _, m := range p.Models {
				if _, ok := st.ModelTagOf(m); !ok {
					ids = append(ids, m)
				}
			}
		}
		// Lane models are deliberately NOT tagged: their ids are private, the
		// LLM cannot know them, and asking only burns thinking budget — the
		// curated table plus live probes own the lane's verdicts.
		if len(ids) > 0 {
			tagger.Enqueue(ids...)
		}
	}
	enqueueUntagged()
	window.SetDiag(func(msg string) { logger.Infof("%s", msg) })
	gw.SetAutostartState(agents.AutostartEnabled)

	stateText := func(s string) string {
		return map[string]string{lane.StateAvailable: "Available", lane.StateUnknown: "Unknown",
			lane.StateThrottled: "temporarily rate limited, retryable", lane.StateRegionBlock: "Region blocked",
			lane.StateUnavailable: "Unavailable"}[s]
	}
	ln.OnProbeEdge = func(model, from, to string) {
		if model == "" {
			logger.Warnf("The whole free lane hit the 429 limit; probing backs off exponentially")
			if windowHidden {
				notify.Toast("The free lane has hit its limit", "Every probe this round returned 429; it recovers automatically later")
			}
			return
		}
		logger.Infof("Model state changed: %s %s → %s", model, stateText(from), stateText(to))
		if windowHidden {
			notify.Toast("Model state change", fmt.Sprintf("%s: %s → %s", model, stateText(from), stateText(to)))
		}
	}

	syncEndpoints := func() {
		reg.SetEndpoints(gw.BaseURL(), gw.InjectableModels())
		tray.SetStatus(trayStatus(st, ln))
		// Issue #26: the in-memory refresh alone never touched agent config
		// files, so a model joining the catalog stayed invisible to every
		// agent until the user manually toggled visibility. ResyncEnabled
		// writes only when the roster/capability fingerprint changed since
		// its last successful pass (each needless rewrite stacks another
		// timestamped backup — backups are never pruned), so firing this on
		// every probe round is cheap. It also injects once at boot, which
		// propagates rule-shape fixes (issue #27's fuller ZCode specs) to
		// agents enabled under an earlier build.
		if n := reg.ResyncEnabled(); n > 0 {
			logger.Infof("The model list updated; re-injected the config of %d enabled agents", n)
		}
	}
	ln.OnChange = syncEndpoints
	gw.SetModelsSync(syncEndpoints)
	ln.StartLoops(ctx, time.Duration(cfg.ProbeIntervalMinutes)*time.Minute)
	// WorkBuddy 每日任务：本地日历日一次，按版本各走各的路 —— 国际版用免费
	// 模型发一条极小对话领活跃积分，国内版直接调 daily-checkin 签到（国际版
	// 没有这个端点）。启动 90s 后先查一次（覆盖"当天已登录"的场景），之后每
	// 小时补查；已完成/未登录的判断是纯日期比较，重复触发没有成本。
	go func() {
		time.Sleep(90 * time.Second)
		runWBDaily := func() {
			if ran, err := ln.WorkBuddyDailyActivity(ctx); ran {
				if err != nil {
					logger.Infof("WorkBuddy daily activity didn't finish (retrying next hour): %v", err)
				} else {
					logger.Infof("WorkBuddy daily activity finished")
				}
			}
			if ran, err := ln.WorkBuddyDailyCheckin(ctx); ran {
				if err != nil {
					logger.Infof("WorkBuddy CN edition check-in didn't finish (retrying next hour): %v", err)
				} else {
					logger.Infof("WorkBuddy CN edition daily check-in finished")
				}
			}
		}
		runWBDaily()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				runWBDaily()
			}
		}
	}()
	// CodeArts 每日签到：华为云官方活动（每日 1000 积分，30 天有效），本地
	// 日历日一次。领取是幂等的（已领取只补确认），启动 100s 后先查一次，
	// 之后每小时补查；未登录/已完成的检查是纯日期比较，重复触发没有成本。
	go func() {
		time.Sleep(100 * time.Second)
		runCACheckin := func() {
			ran, err := ln.CodeArtsDailyCheckin(ctx)
			if !ran {
				return
			}
			if err != nil {
				logger.Infof("CodeArts daily check-in didn't finish (retrying next hour): %v", err)
				return
			}
			logger.Infof("CodeArts daily check-in finished")
		}
		runCACheckin()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				runCACheckin()
			}
		}
	}()
	gw.StartOpenRefLoop(ctx)
	gw.StartCustomProbeLoop(ctx)
	syncEndpoints()

	if err := gw.Start(); err != nil {
		logger.Errorf("listen on port %d: %v", cfg.Port, err)
		fmt.Println("listen error:", err)
		// The GUI build (-H=windowsgui) has no console: without this dialog the
		// only symptom of a refused bind — a port forwarded, taken or held by a
		// stale process — is "double-click does nothing" (issue #44). Block on a
		// native error box so the user reads the port and the way out before the
		// process exits.
		window.FatalAlert("Zen Gate can't start",
			fmt.Sprintf("Binding port %d failed: %v\n\n"+
				"Common causes: the port is taken by another program, port forwarding is set up, or a zen-gate process is still running.\n"+
				"You can start it on another port from the command line with zen-gate.exe --port 18787, or end the leftover process in Task Manager.",
				cfg.Port, err))
		os.Exit(1)
	}
	dashURL := strings.TrimSuffix(gw.BaseURL(), "/v1")
	logger.Infof("dashboard ready at %s", dashURL)

	// Embedded QoderCN gateway (Qoder 账号渠道): rides this process, serves
	// 127.0.0.1:8095 for the managed provider. A busy port is not fatal — an
	// external qodercn-gateway the user runs themselves keeps serving.
	qoderHub, qoderHubErr := qoderhub.Start()
	if qoderHubErr != nil {
		logger.Infof("The built-in Qoder gateway isn't running: %v", qoderHubErr)
	} else {
		logger.Infof("The built-in Qoder gateway is ready (127.0.0.1:8095)")
	}

	if lan := gw.LANBaseURL(); lan != "" {
		logger.Infof("LAN API available: %s", lan)
	}

	// periodic stats flush
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_ = st.FlushStats()
				st.FlushPerf()
			}
		}
	}()

	// update check loop (disabled until a feed URL is configured)
	checkUpdates := func() (bool, string) {
		cfg := st.Config()
		feed := strings.TrimSpace(cfg.UpdateFeed)
		if feed == "" {
			feed = update.FeedURL // compiled-in default (release builds)
		}
		if feed == "" {
			return false, ""
		}
		has, ver, url, _, err := update.Check(feed, update.HTTP{Timeout: 15 * time.Second, Client: lane.Client()})
		if err != nil {
			logger.Warnf("update check failed: %v", err)
			return false, ""
		}
		gw.SetUpdateState(has, ver, url)
		if has && cfg.LastVersion != ver {
			logger.Infof("New version %s found (current %s)", ver, gateway.Version)
			if windowHidden {
				notify.Toast("A new Zen Gate version is available "+ver, "Current "+gateway.Version+" · open the dashboard for the download link")
			}
			st.Mutate(func(c *store.Config) { c.LastVersion = ver })
			_ = st.Save()
			syncEndpoints()
		}
		return has, ver
	}
	gw.SetUpdateCheck(checkUpdates)
	go func() {
		time.Sleep(45 * time.Second)
		checkUpdates()
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				checkUpdates()
			}
		}
	}()

	// announcement feed: pull the author's notices at boot and every 6h.
	// An empty feed URL disables the pull entirely.
	pullAnnouncements := func() {
		feed := strings.TrimSpace(st.Config().AnnouncementFeed)
		if feed == "" {
			gw.SetAnnouncements(nil)
			return
		}
		items, err := announce.Fetch(ctx, feed, lane.Client())
		if err != nil {
			logger.Warnf("Fetching announcements failed: %v", err)
			return
		}
		gw.SetAnnouncements(items)
		if len(items) > 0 {
			logger.Infof("Announcements updated: %d active", len(items))
		}
	}
	gw.SetAnnouncementPull(pullAnnouncements)
	go func() {
		time.Sleep(20 * time.Second)
		pullAnnouncements()
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pullAnnouncements()
			}
		}
	}()

	// anonymous usage heartbeat: fires only when a stats server is configured.
	// Payload is {installId, version, country} — nothing else leaves the machine.
	go func() {
		ping := func() {
			url := strings.TrimSpace(st.Config().StatsServerURL)
			if url == "" {
				return
			}
			_, _, eg := ln.Snapshot()
			body, _ := json.Marshal(map[string]any{
				"installId": st.Config().InstallID,
				"version":   gateway.Version,
				"country":   eg.Country,
			})
			req, err := http.NewRequest(http.MethodPost, strings.TrimRight(url, "/")+"/api/ping", bytes.NewReader(body))
			if err != nil {
				return
			}
			req.Header.Set("content-type", "application/json")
			client := *lane.Client()
			client.Timeout = 10 * time.Second
			resp, err := client.Do(req)
			if err == nil {
				resp.Body.Close()
			}
		}
		time.Sleep(90 * time.Second) // let the first egress detect finish
		ping()
		pt := time.NewTicker(6 * time.Hour)
		defer pt.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-pt.C:
				ping()
			}
		}
	}()

	if *noTray {
		logger.Infof("serving %s (dashboard %s)", gw.BaseURL(), dashURL)
		c := make(chan os.Signal, 1)
		// SIGTERM alongside os.Interrupt: container stop and systemd send
		// SIGTERM, and without a notifier for it the default action kills the
		// process before the flush below runs. On Windows SIGTERM is defined
		// by syscall (compiles; never delivered at runtime), so the tray
		// build's exit paths are untouched.
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		<-c
		cancel()
		gw.Stop()
		mgr.Stop()
		qoderHub.Stop()
		_ = st.FlushStats()
		return
	}

	// tray lives on its own locked thread on Windows; window.Run owns the
	// platform's UI thread (main) and hosts the tray there — on macOS AppKit
	// requires both objects on that one thread.

	window.Run(window.Options{
		Title:    "Zen Gate · local free-model gateway",
		URL:      dashURL,
		DataPath: st.Home + string(os.PathSeparator) + "webview",
		Width:    1160,
		Height:   820,
		Tray: &window.TrayOptions{
			DashboardURL: dashURL,
			OnQuit: func() {
				saveWindowState(st)
				cancel()
				gw.Stop()
				mgr.Stop() // before os.Exit — the deferred path never runs here
				qoderHub.Stop()
				_ = st.FlushStats()
				os.Exit(0)
			},
			OnReprobe: func() { go ln.ProbeRound(context.Background(), true) },
			OnShow: func() {
				windowHidden = false
				if mainHwnd != 0 {
					window.ShowWindowWin(mainHwnd)
					return
				}
				// Fallback mode (embedded window unavailable): there is no
				// window to focus, so the tray's 打开管理页 opens the browser.
				tray.Open(dashURL)
			},
		},
		Bounds: func() *window.Bounds {
			w := cfg.Window
			if w.W > 0 {
				return &window.Bounds{X: w.X, Y: w.Y, W: w.W, H: w.H, Maximized: w.Maximized}
			}
			return nil
		}(),
		OnReady: func(hwnd uintptr) {
			mainHwnd = hwnd
			saveWindowState(st) // persist migrated defaults + restored bounds
		},
		OnCloseButton: func() bool {
			saveWindowState(st)
			if st.Config().CloseToTray {
				windowHidden = true
				if mainHwnd != 0 {
					window.HideWindow(mainHwnd)
				}
				logger.Infof("The window is minimised to the tray")
				return false
			}
			return true
		},
	})

	// window closed → quit
	cancel()
	gw.Stop()
	mgr.Stop()
	qoderHub.Stop()
	_ = st.FlushStats()
	logger.Infof("zen-gate has exited")
}

// quotaNotesFromStore converts persisted quota notes back into the lane's
// shape for boot-time seeding.
func quotaNotesFromStore(in map[string]store.QuotaNote) map[string]lane.ThrottleNote {
	out := map[string]lane.ThrottleNote{}
	for m, n := range in {
		note := lane.ThrottleNote{ThrottledAt: n.ThrottledAt, CooldownUntil: n.CooldownUntil, LastOK: n.LastOK}
		for _, e := range n.Episodes {
			note.Episodes = append(note.Episodes, lane.ThrottleEpisode{Start: e.Start, End: e.End})
		}
		out[m] = note
	}
	return out
}

func saveWindowState(st *store.Store) {
	if mainHwnd == 0 {
		return
	}
	// A minimized window reports the sentinel off-screen rect; persisting it
	// would make the next launch open invisibly. Keep the last good bounds.
	if window.IsMinimized(mainHwnd) {
		return
	}
	x, y, r, b := window.GetBounds(mainHwnd)
	if r-x < 400 || b-y < 300 {
		return // collapsed or garbage rect — keep the last good state
	}
	st.Mutate(func(c *store.Config) {
		c.Window = store.WindowState{X: x, Y: y, W: r - x, H: b - y, Maximized: window.IsMaximized(mainHwnd)}
	})
	_ = st.Save()
}

func trayStatus(st *store.Store, ln *lane.Lane) string {
	days, _ := st.SnapshotStats()
	today := time.Now().Format("2006-01-02")
	tok := 0
	if d, ok := days[today]; ok {
		tok = d.Output
	}
	return fmt.Sprintf("Running · %d tok output today · %d models available", tok, len(ln.ServableModels()))
}

// writeCrash appends a panic value and the full goroutine stack to crash.log.
// Its only job is to make a -H=windowsgui crash leave evidence.
func writeCrash(p any) {
	defer func() { _ = recover() }() // a crash log must never crash the crash path
	f, err := os.OpenFile(filepath.Join(store.Home(), "crash.log"),
		os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "\n===== PANIC at %s =====\n%v\n\n%s\n",
		time.Now().Format(time.RFC3339), p, debug.Stack())
}
