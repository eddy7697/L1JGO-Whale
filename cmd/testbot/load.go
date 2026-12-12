package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/world"
)

// loadConfig 是負載模式的設定（旗標解析結果）。
type loadConfig struct {
	Addr          string
	AllowRemote   bool
	Clients       int
	Duration      time.Duration
	Warmup        time.Duration
	Scenario      string
	AccountPrefix string
	AccountStart  int
	Password      string
	JSONPath      string
	Verbose       bool

	OpTimeout     time.Duration
	MoveInterval  time.Duration // 同一玩家兩步之間的最小間隔（避免觸發 PPS 上限）
	LoginTimeout  time.Duration
	LoginParallel int
	MaxEvents     int
	MaxSamples    int

	TradeGold      int32
	TradeItemID    int32
	TradeItemCount int32
	WhItemID       int32
	WhItemCount    int32
	WarehouseFee   int32
	NpcGfx         uint16
	NpcObjID       int32
	DataDir        string
}

const (
	scenarioMove      = "move"
	scenarioTrade     = "trade"
	scenarioWarehouse = "warehouse"
	scenarioMixed     = "mixed"
	scenarioWorld     = "world" // 由 world_runner.go 處理（-world-manifest）
)

// validateLoadConfig 檢查旗標組合；負載模式預設只允許 loopback。
func validateLoadConfig(cfg *loadConfig) error {
	if cfg.Clients < 2 || cfg.Clients%2 != 0 {
		return fmt.Errorf("-clients 必須為 >= 2 的偶數，收到 %d", cfg.Clients)
	}
	switch cfg.Scenario {
	case scenarioMove, scenarioTrade, scenarioWarehouse, scenarioMixed:
	default:
		return fmt.Errorf("-scenario 必須是 move/trade/warehouse/mixed，收到 %q", cfg.Scenario)
	}
	if cfg.Duration <= 0 {
		return fmt.Errorf("-duration 必須大於 0")
	}
	if cfg.Warmup < 0 {
		return fmt.Errorf("-warmup 不可為負")
	}
	if cfg.Password == "" {
		return fmt.Errorf("需要 -password 或環境變數 L1JGO_BOT_PASSWORD")
	}
	if cfg.TradeGold <= 0 || cfg.TradeItemCount <= 0 || cfg.WhItemCount <= 0 {
		return fmt.Errorf("交易金額／數量必須為正")
	}
	if cfg.MoveInterval < 0 {
		return fmt.Errorf("-move-interval 不可為負")
	}
	if cfg.Scenario == scenarioMixed && cfg.Clients < 6 {
		return fmt.Errorf("mixed 至少需要 6 個 client（三組 pair）")
	}
	if !cfg.AllowRemote {
		host, _, err := net.SplitHostPort(cfg.Addr)
		if err != nil {
			return fmt.Errorf("-addr 格式錯誤: %w", err)
		}
		if !isLoopbackHost(host) {
			return fmt.Errorf("負載模式預設只允許 loopback（%s）；確定要對遠端施壓請加 -allow-remote", host)
		}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loadItemNames 只載入負載會用到的物品名稱（封包不含 itemID，需以名稱對應）。
func loadItemNames(cfg *loadConfig) (*itemNameIndex, error) {
	table, err := data.LoadItemTable(
		cfg.DataDir+"/weapon_list.yaml",
		cfg.DataDir+"/armor_list.yaml",
		cfg.DataDir+"/etcitem_list.yaml",
	)
	if err != nil {
		return nil, fmt.Errorf("載入物品表失敗（-data-dir=%s）: %w", cfg.DataDir, err)
	}
	idx := newItemNameIndex()
	for _, id := range []int32{world.AdenaItemID, cfg.TradeItemID, cfg.WhItemID, 1} {
		info := table.Get(id)
		if info == nil {
			return nil, fmt.Errorf("物品表沒有 item %d", id)
		}
		idx.add(id, info.Name)
	}
	return idx, nil
}

// ---------------------------------------------------------------
// 執行狀態
// ---------------------------------------------------------------

type loadRun struct {
	cfg     *loadConfig
	names   *itemNameIndex
	clients []*botClient
	metrics map[string]*opMetrics
	events  *eventLog
	start   time.Time // 進入 warmup 的時間
	measure time.Time // 量測窗口開始
	stopAt  time.Time
	stopped atomic.Bool

	withdrawals atomic.Int64 // 含 warmup 的成功領出次數
	deposits    atomic.Int64
	trades      atomic.Int64
	moves       atomic.Int64
	disconnects atomic.Int64

	loginCounts opCounts
}

func (run *loadRun) op(name string) *opMetrics {
	return run.metrics[name]
}

func (run *loadRun) measured(at time.Time) bool {
	return !at.Before(run.measure)
}

func (run *loadRun) phase(at time.Time) string {
	if run.measured(at) {
		return "measured"
	}
	return "warmup"
}

func (run *loadRun) event(client *botClient, op, kind string, at time.Time, detail string) {
	run.events.add(loadEvent{
		At: at.Format(time.RFC3339Nano), Client: client.label, Op: op, Phase: run.phase(at), Kind: kind, Detail: detail,
	})
}

// finish 統一處理一次操作的結果登記。
func (run *loadRun) finish(client *botClient, op string, startedAt time.Time, err error) {
	m := run.op(op)
	latency := time.Since(startedAt)
	measured := run.measured(startedAt)
	switch {
	case err == nil:
		m.record(outcomeSuccess, latency, measured, startedAt)
	case errors.Is(err, errTimeout):
		m.record(outcomeTimeout, latency, measured, startedAt)
		run.event(client, op, "timeout", startedAt, err.Error())
	default:
		m.record(outcomeError, latency, measured, startedAt)
		if errors.Is(err, errClientClosed) {
			run.disconnects.Add(1)
		}
		run.event(client, op, "error", startedAt, err.Error())
	}
}

// runLoad 執行負載模式並回傳報告；回傳 error 表示整體失敗（登入、資產核對等）。
func runLoad(cfg *loadConfig) (*loadReport, error) {
	if err := validateLoadConfig(cfg); err != nil {
		return nil, err
	}
	names, err := loadItemNames(cfg)
	if err != nil {
		return nil, err
	}
	run := &loadRun{
		cfg:     cfg,
		names:   names,
		metrics: map[string]*opMetrics{},
		events:  newEventLog(cfg.MaxEvents),
	}
	for i, name := range []string{"move", "trade", "warehouse_deposit", "warehouse_withdraw", "warehouse_cycle"} {
		run.metrics[name] = newOpMetrics(cfg.MaxSamples, int64(i+1))
	}

	report := &loadReport{
		Scenario: cfg.Scenario, ServerAddr: cfg.Addr, Clients: cfg.Clients,
		WarmupS: cfg.Warmup.Seconds(), DurationS: cfg.Duration.Seconds(),
		Ops: map[string]opReport{}, Assets: map[string]assetReport{},
	}
	report.StartedAt = time.Now().Format(time.RFC3339)

	// 1. 登入
	if err := run.loginAll(); err != nil {
		report.Login = run.loginCounts
		report.Failure = err.Error()
		run.closeAll()
		return report, err
	}
	report.Login = run.loginCounts
	defer run.closeAll()

	// 2. 起始資產（登入後、warmup 前；倉庫組另加倉庫既有持有）
	assets := newAssetLedger(run, []int32{world.AdenaItemID, cfg.TradeItemID, cfg.WhItemID})
	groups := assignGroups(cfg.Scenario, cfg.Clients)
	if err := run.prepareWarehouse(groups, assets); err != nil {
		report.Failure = err.Error()
		return report, err
	}
	assets.snapshotStart()

	// 3. 執行
	run.start = time.Now()
	run.measure = run.start.Add(cfg.Warmup)
	run.stopAt = run.measure.Add(cfg.Duration)
	run.runScenario(groups)
	finishedAt := time.Now()
	measuredWindow := finishedAt.Sub(run.measure)
	if measuredWindow < 0 {
		measuredWindow = 0
	}

	// 4. 結束資產（含倉庫持有）
	var holdingsErr error
	if err := run.collectWarehouseHoldings(groups, assets); err != nil {
		holdingsErr = err
		run.events.add(loadEvent{At: time.Now().Format(time.RFC3339Nano), Op: "assets", Kind: "error", Detail: err.Error()})
	}

	// 5. 報告
	for name, m := range run.metrics {
		report.Ops[name] = m.report(measuredWindow)
	}
	report.MeasuredS = measuredWindow.Seconds()
	report.FinishedAt = finishedAt.Format(time.RFC3339)
	report.WorkloadStartedAt = run.start.Format(time.RFC3339Nano)
	report.MeasuredStartedAt = run.measure.Format(time.RFC3339Nano)
	report.MoveIntervalMS = float64(cfg.MoveInterval) / float64(time.Millisecond)
	for _, c := range run.clients {
		report.PacketBufferOverflows += c.overflows.Load()
	}
	report.Totals = loadTotals{
		TotalWarehouseWithdrawals: run.withdrawals.Load(),
		TotalWarehouseDeposits:    run.deposits.Load(),
		TotalTrades:               run.trades.Load(),
		TotalMoves:                run.moves.Load(),
	}
	report.Assets = assets.report(run)
	report.Events, report.EventsDropped = run.events.snapshot()
	report.Disconnects = run.disconnects.Load()
	report.OK, report.Failure = judgeReport(report, holdingsErr)
	if !report.OK {
		return report, errors.New(report.Failure)
	}
	return report, nil
}

// judgeReport 嚴格判定：任何操作錯誤／逾時（含 warmup）、資產不符、斷線、
// 倉庫持有讀取失敗或收包緩衝溢出都視為失敗。
func judgeReport(r *loadReport, holdingsErr error) (bool, string) {
	var reasons []string
	for _, k := range sortedKeys(r.Assets) {
		if !r.Assets[k].OK {
			reasons = append(reasons, "資產核對失敗 "+k)
		}
	}
	if holdingsErr != nil {
		reasons = append(reasons, "結束時倉庫持有讀取失敗: "+holdingsErr.Error())
	}
	if r.Disconnects > 0 {
		reasons = append(reasons, fmt.Sprintf("斷線 %d 次", r.Disconnects))
	}
	if r.PacketBufferOverflows > 0 {
		reasons = append(reasons, fmt.Sprintf("收包緩衝溢出 %d 次", r.PacketBufferOverflows))
	}
	for _, name := range sortedOpKeys(r.Ops) {
		op := r.Ops[name]
		if op.Errors > 0 || op.Timeouts > 0 || op.Warmup.Errors > 0 || op.Warmup.Timeouts > 0 {
			reasons = append(reasons, fmt.Sprintf("%s 錯誤=%d 逾時=%d（warmup 錯誤=%d 逾時=%d）",
				name, op.Errors, op.Timeouts, op.Warmup.Errors, op.Warmup.Timeouts))
		}
	}
	if len(reasons) == 0 {
		return true, ""
	}
	return false, strings.Join(reasons, "; ")
}

func sortedKeys(m map[string]assetReport) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedOpKeys(m map[string]opReport) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// loadTotals 含 warmup 的成功次數，供 fixture 端精確核對（例如領出手續費）。
type loadTotals struct {
	TotalWarehouseWithdrawals int64 `json:"total_warehouse_withdrawals"`
	TotalWarehouseDeposits    int64 `json:"total_warehouse_deposits"`
	TotalTrades               int64 `json:"total_trades"`
	TotalMoves                int64 `json:"total_moves"`
}

func (run *loadRun) closeAll() {
	for _, c := range run.clients {
		if c != nil {
			c.close()
		}
	}
}

// loginAll 以有限並行登入所有帳號；任一失敗即中止。
func (run *loadRun) loginAll() error {
	cfg := run.cfg
	run.clients = make([]*botClient, cfg.Clients)
	errs := make([]error, cfg.Clients)
	sem := make(chan struct{}, maxInt(1, cfg.LoginParallel))
	var wg sync.WaitGroup
	for i := 0; i < cfg.Clients; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			account := fmt.Sprintf("%s%03d", cfg.AccountPrefix, cfg.AccountStart+i)
			c, err := dialBot(cfg.Addr, account, i, run.names, cfg.Verbose)
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", account, err)
				return
			}
			if err := c.loginBot(account, cfg.Password, cfg.LoginTimeout); err != nil {
				c.close()
				errs[i] = fmt.Errorf("%s: %w", account, err)
				return
			}
			run.clients[i] = c
		}(i)
		time.Sleep(10 * time.Millisecond)
	}
	wg.Wait()
	var failed []string
	for i, err := range errs {
		run.loginCounts.Attempts++
		if err != nil {
			run.loginCounts.Errors++
			failed = append(failed, err.Error())
			run.events.add(loadEvent{At: time.Now().Format(time.RFC3339Nano), Client: fmt.Sprintf("#%d", i), Op: "login", Kind: "error", Detail: err.Error()})
			continue
		}
		run.loginCounts.Success++
	}
	if len(failed) > 0 {
		if len(failed) > 5 {
			failed = append(failed[:5], fmt.Sprintf("...共 %d 個失敗", len(failed)))
		}
		return fmt.Errorf("登入失敗: %s", strings.Join(failed, "; "))
	}
	return nil
}

// ---------------------------------------------------------------
// 分組
// ---------------------------------------------------------------

type pairGroup struct {
	scenario string
	a, b     int // client index
}

// assignGroups 固定分組：pair p=(2p,2p+1)。mixed 依 p%3 → move/trade/warehouse。
func assignGroups(scenario string, clients int) []pairGroup {
	var groups []pairGroup
	for p := 0; p < clients/2; p++ {
		g := pairGroup{scenario: scenario, a: 2 * p, b: 2*p + 1}
		if scenario == scenarioMixed {
			switch p % 3 {
			case 0:
				g.scenario = scenarioMove
			case 1:
				g.scenario = scenarioTrade
			default:
				g.scenario = scenarioWarehouse
			}
		}
		groups = append(groups, g)
	}
	return groups
}

func (run *loadRun) runScenario(groups []pairGroup) {
	ctx, cancel := context.WithDeadline(context.Background(), run.stopAt)
	defer cancel()
	var wg sync.WaitGroup
	for _, g := range groups {
		a, b := run.clients[g.a], run.clients[g.b]
		switch g.scenario {
		case scenarioMove:
			wg.Add(1)
			go func() { defer wg.Done(); run.moveLoop(ctx, a, b) }()
		case scenarioTrade:
			wg.Add(1)
			go func() { defer wg.Done(); run.tradeLoop(ctx, a, b) }()
		case scenarioWarehouse:
			wg.Add(2)
			go func() { defer wg.Done(); run.warehouseLoop(ctx, a) }()
			go func() { defer wg.Done(); run.warehouseLoop(ctx, b) }()
		}
	}
	wg.Wait()
	run.stopped.Store(true)
}

// ---------------------------------------------------------------
// 移動：由另一位玩家收到 S_MOVE_OBJECT 才算完成
// ---------------------------------------------------------------

// moveLoop：A 往西再往東、B 往東再往西，各一格；每步由對方確認廣播。
func (run *loadRun) moveLoop(ctx context.Context, a, b *botClient) {
	stepA := []byte{6, 2} // 西、東
	stepB := []byte{2, 6} // 東、西
	var lastA, lastB time.Time
	i := 0
	for ctx.Err() == nil {
		if !run.pace(ctx, lastA) {
			return
		}
		lastA = time.Now()
		if err := run.moveOnce(ctx, a, b, stepA[i%2]); err != nil && errors.Is(err, errClientClosed) {
			return
		}
		if !run.pace(ctx, lastB) {
			return
		}
		lastB = time.Now()
		if err := run.moveOnce(ctx, b, a, stepB[i%2]); err != nil && errors.Is(err, errClientClosed) {
			return
		}
		i++
	}
}

// pace 讓同一玩家兩步之間至少間隔 MoveInterval；ctx 結束回傳 false。
func (run *loadRun) pace(ctx context.Context, last time.Time) bool {
	if last.IsZero() || run.cfg.MoveInterval <= 0 {
		return ctx.Err() == nil
	}
	wait := time.Until(last.Add(run.cfg.MoveInterval))
	if wait <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(wait):
		return true
	}
}

func (run *loadRun) moveOnce(ctx context.Context, mover, observer *botClient, heading byte) error {
	started := time.Now()
	mover.clearBacklog()
	observer.clearBacklog()
	prevX, prevY := mover.x, mover.y
	err := mover.sendMove(heading)
	if err == nil {
		_, err = observer.waitFor(run.cfg.OpTimeout, func(rp *ReceivedPacket) bool {
			if rp.Opcode() != opMoveObject {
				return false
			}
			id, _, _, _ := parseMoveObject(rp)
			return id == mover.charID
		})
	}
	if err == nil {
		// 伺服器回彈自身 PutObject 代表移動被拒
		if rejected := mover.consumeSelfPutObject(); rejected {
			err = fmt.Errorf("移動被伺服器拒絕（收到自身 S_PUT_OBJECT 回彈）")
		}
	}
	if err == nil {
		mover.x = prevX + headingDeltaX[heading&7]
		mover.y = prevY + headingDeltaY[heading&7]
		mover.heading = heading
		run.moves.Add(1)
	}
	run.finish(mover, "move", started, err)
	return err
}

// headingDeltaX/Y 與伺服器 handler 的八方向位移相同。
var headingDeltaX = [8]int32{0, 1, 1, 1, 0, -1, -1, -1}
var headingDeltaY = [8]int32{-1, -1, 0, 1, 1, 1, 0, -1}

// consumeSelfPutObject 檢查目前 backlog／佇列中是否有自身回彈封包。
func (b *botClient) consumeSelfPutObject() bool {
	b.drainIntoBacklog()
	for i, rp := range b.backlog {
		if rp.Opcode() != opPutObject {
			continue
		}
		if _, _, id, _, _ := parsePutObjectHead(rp); id == b.charID {
			b.backlog = append(b.backlog[:i], b.backlog[i+1:]...)
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------
// 交易：同一對串行，不同對並行
// ---------------------------------------------------------------

func (run *loadRun) tradeLoop(ctx context.Context, a, b *botClient) {
	initiatorIsA := true
	for ctx.Err() == nil {
		var err error
		if initiatorIsA {
			err = run.tradeOnce(a, b)
		} else {
			err = run.tradeOnce(b, a)
		}
		if errors.Is(err, errClientClosed) {
			return
		}
		initiatorIsA = !initiatorIsA
	}
}

// tradeOnce 執行一次對稱交易：雙方各給金幣與藥水，完成後資產應不變。
func (run *loadRun) tradeOnce(init, resp *botClient) error {
	started := time.Now()
	err := run.tradeExchange(init, resp)
	if err != nil {
		// 失敗路徑：雙方取消，排空狀態
		_ = init.sendTradeCancel()
		_ = resp.sendTradeCancel()
		time.Sleep(200 * time.Millisecond)
		init.clearBacklog()
		resp.clearBacklog()
	} else {
		run.trades.Add(1)
	}
	run.finish(init, "trade", started, err)
	return err
}

func (run *loadRun) tradeExchange(init, resp *botClient) error {
	cfg := run.cfg
	timeout := cfg.OpTimeout
	init.clearBacklog()
	resp.clearBacklog()

	goldBefore := [2]int64{init.countOf(world.AdenaItemID), resp.countOf(world.AdenaItemID)}
	itemBefore := [2]int64{init.countOf(cfg.TradeItemID), resp.countOf(cfg.TradeItemID)}
	for i, c := range []*botClient{init, resp} {
		if goldBefore[i] < int64(cfg.TradeGold) {
			return fmt.Errorf("%s 金幣不足 %d < %d", c.label, goldBefore[i], cfg.TradeGold)
		}
		if itemBefore[i] < int64(cfg.TradeItemCount) {
			return fmt.Errorf("%s 物品 %d 不足 %d < %d", c.label, cfg.TradeItemID, itemBefore[i], cfg.TradeItemCount)
		}
	}

	// 1. 發起 → 對方收到 S_Message_YN(252)
	if err := init.sendAskTrade(); err != nil {
		return err
	}
	prompt, promptErr := resp.waitFor(timeout, func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opYesNo {
			return false
		}
		t, name := parseYesNo(rp)
		return t == 252 && name == init.charName
	})
	if promptErr != nil {
		return fmt.Errorf("等待交易確認視窗: %w%s", promptErr, init.recentChat())
	}
	// 2. 接受 → 雙方 S_TRADE
	if err := resp.send(godotAnswer(prompt, true)); err != nil {
		return err
	}
	for _, c := range []*botClient{init, resp} {
		if _, err := c.waitOpcode(timeout, opTradeOpen); err != nil {
			return fmt.Errorf("%s 等待交易視窗: %w", c.label, err)
		}
	}
	// 3. 雙方加入金幣與物品；各自等到自己側（panel 0）兩筆與對方側（panel 1）兩筆
	for _, c := range []*botClient{init, resp} {
		item := c.findStack(cfg.TradeItemID)
		if item == nil {
			return fmt.Errorf("%s 找不到交易物品 %d", c.label, cfg.TradeItemID)
		}
		if err := c.sendTradeAdd(0, cfg.TradeGold); err != nil {
			return err
		}
		if err := c.sendTradeAdd(item.ObjectID, cfg.TradeItemCount); err != nil {
			return err
		}
	}
	for _, c := range []*botClient{init, resp} {
		for panel := byte(0); panel <= 1; panel++ {
			for n := 0; n < 2; n++ {
				if _, err := c.waitFor(timeout, func(rp *ReceivedPacket) bool {
					return rp.Opcode() == opTradeAdd && rp.NewReader().ReadC() == panel
				}); err != nil {
					return fmt.Errorf("%s 等待交易物品列表(panel %d): %w", c.label, panel, err)
				}
			}
		}
	}
	// 4. 雙方確認 → S_TRADESTATUS 0
	for _, c := range []*botClient{init, resp} {
		if err := c.sendTradeAccept(); err != nil {
			return err
		}
	}
	for _, c := range []*botClient{init, resp} {
		rp, err := c.waitOpcode(timeout, opTradeStatus)
		if err != nil {
			return fmt.Errorf("%s 等待交易結果: %w", c.label, err)
		}
		if status := rp.NewReader().ReadC(); status != 0 {
			return fmt.Errorf("%s 交易被取消 (status=%d)%s", c.label, status, c.recentChat())
		}
	}
	// 5. 狀態驗證：對稱交換後金幣與物品應回到原值（等待歸還封包落地）
	deadline := time.Now().Add(timeout)
	for i, c := range []*botClient{init, resp} {
		for {
			if c.countOf(world.AdenaItemID) == goldBefore[i] && c.countOf(cfg.TradeItemID) == itemBefore[i] {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%s 交易後資產不符: 金幣 %d→%d 物品 %d→%d", c.label,
					goldBefore[i], c.countOf(world.AdenaItemID), itemBefore[i], c.countOf(cfg.TradeItemID))
			}
			// 吸收任一封包推進狀態
			_, err := c.waitFor(time.Until(deadline), func(*ReceivedPacket) bool { return true })
			if err != nil && !errors.Is(err, errTimeout) {
				return err
			}
		}
	}
	return nil
}

// recentChat 擷取 backlog 中的系統聊天（如「找不到交易對象」）作為錯誤補充。
func (b *botClient) recentChat() string {
	var msgs []string
	for _, rp := range b.backlog {
		switch rp.Opcode() {
		case opGlobalChat:
			r := rp.NewReader()
			_ = r.ReadC()
			msgs = append(msgs, r.ReadS())
		case opMessageCode:
			id, args := parseMessageCode(rp)
			msgs = append(msgs, fmt.Sprintf("msg#%d %v", id, args))
		}
	}
	if len(msgs) == 0 {
		return ""
	}
	if len(msgs) > 3 {
		msgs = msgs[len(msgs)-3:]
	}
	return " [" + strings.Join(msgs, " | ") + "]"
}

// ---------------------------------------------------------------
// 倉庫：存入 → 重新取得清單 → 領出，驗證背包回到原狀且扣手續費
// ---------------------------------------------------------------

type warehouseState struct {
	npcObjID int32
	opened   bool
}

var warehouseStates sync.Map // client index → *warehouseState

func (run *loadRun) warehouseFor(c *botClient) *warehouseState {
	v, _ := warehouseStates.LoadOrStore(c.index, &warehouseState{})
	return v.(*warehouseState)
}

// findWarehouseNpc 從可見物件快照找最近的倉庫 NPC（依 gfx）。
func (run *loadRun) findWarehouseNpc(c *botClient) (int32, error) {
	if run.cfg.NpcObjID != 0 {
		return run.cfg.NpcObjID, nil
	}
	c.drainIntoBacklog()
	if id := c.nearestObjectByGfx(run.cfg.NpcGfx); id != 0 {
		return id, nil
	}
	return 0, fmt.Errorf("%s 附近找不到 gfx=%d 的倉庫 NPC（可用 -warehouse-npc-id 指定）", c.label, run.cfg.NpcGfx)
}

// prepareWarehouse 登入後先找 NPC 並讀取倉庫既有持有（計入起始資產）。
func (run *loadRun) prepareWarehouse(groups []pairGroup, assets *assetLedger) error {
	for _, g := range groups {
		if g.scenario != scenarioWarehouse {
			continue
		}
		for _, idx := range []int{g.a, g.b} {
			c := run.clients[idx]
			st := run.warehouseFor(c)
			npc, err := run.findWarehouseNpc(c)
			if err != nil {
				return err
			}
			st.npcObjID = npc
			rows, _, err := run.openWarehouse(c, st)
			if err != nil {
				return fmt.Errorf("%s 開啟倉庫失敗: %w", c.label, err)
			}
			assets.addWarehouse(c, rows, true)
		}
	}
	return nil
}

// collectWarehouseHoldings 結束時讀取倉庫持有加入結束資產。
func (run *loadRun) collectWarehouseHoldings(groups []pairGroup, assets *assetLedger) error {
	var firstErr error
	for _, g := range groups {
		if g.scenario != scenarioWarehouse {
			continue
		}
		for _, idx := range []int{g.a, g.b} {
			c := run.clients[idx]
			st := run.warehouseFor(c)
			rows, _, err := run.openWarehouse(c, st)
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("%s 結束時讀取倉庫失敗: %w", c.label, err)
				}
				continue
			}
			assets.addWarehouse(c, rows, false)
		}
	}
	return firstErr
}

// openWarehouse 送 NPC 對話（首次）與 retrieve 動作，回傳倉庫清單。
func (run *loadRun) openWarehouse(c *botClient, st *warehouseState) ([]warehouseRow, int32, error) {
	timeout := run.cfg.OpTimeout
	if !st.opened {
		if err := c.sendNpcTalk(st.npcObjID); err != nil {
			return nil, 0, err
		}
		if _, err := c.waitOpcode(timeout, opHypertext); err != nil {
			return nil, 0, fmt.Errorf("等待倉庫對話: %w", err)
		}
		st.opened = true
	}
	if err := c.sendNpcAction(st.npcObjID, "retrieve"); err != nil {
		return nil, 0, err
	}
	rp, err := c.waitOpcode(timeout, opRetrieve)
	if err != nil {
		return nil, 0, fmt.Errorf("等待倉庫清單: %w%s", err, c.recentChat())
	}
	_, _, rows, fee := parseRetrieveList(rp)
	return rows, fee, nil
}

func (run *loadRun) warehouseLoop(ctx context.Context, c *botClient) {
	st := run.warehouseFor(c)
	for ctx.Err() == nil {
		if err := run.warehouseCycle(c, st); errors.Is(err, errClientClosed) {
			return
		}
	}
}

// warehouseCycle 一次存入＋領出；分別記錄 deposit／withdraw 與整體 cycle 延遲。
func (run *loadRun) warehouseCycle(c *botClient, st *warehouseState) error {
	cfg := run.cfg
	timeout := cfg.OpTimeout
	cycleStart := time.Now()
	c.clearBacklog()

	goldBefore := c.countOf(world.AdenaItemID)
	itemBefore := c.countOf(cfg.WhItemID)
	stack := c.findStack(cfg.WhItemID)
	if stack == nil || int64(stack.Count) < int64(cfg.WhItemCount) {
		err := fmt.Errorf("%s 背包物品 %d 不足以存入", c.label, cfg.WhItemID)
		run.finish(c, "warehouse_deposit", cycleStart, err)
		run.finish(c, "warehouse_cycle", cycleStart, err)
		time.Sleep(500 * time.Millisecond)
		return err
	}
	if goldBefore < int64(cfg.WarehouseFee) {
		err := fmt.Errorf("%s 金幣不足以支付領出手續費", c.label)
		run.finish(c, "warehouse_cycle", cycleStart, err)
		time.Sleep(500 * time.Millisecond)
		return err
	}

	// --- 存入 ---
	depositStart := time.Now()
	err := c.sendWarehouseOp(st.npcObjID, 2, stack.ObjectID, cfg.WhItemCount)
	if err == nil {
		_, err = c.waitFor(timeout, func(rp *ReceivedPacket) bool {
			switch rp.Opcode() {
			case opItemCount, opRemoveItem:
				return rp.NewReader().ReadD() == stack.ObjectID
			}
			return false
		})
		if err != nil {
			err = fmt.Errorf("等待存入背包更新: %w%s", err, c.recentChat())
		}
	}
	if err == nil {
		if got := c.countOf(cfg.WhItemID); got != itemBefore-int64(cfg.WhItemCount) {
			err = fmt.Errorf("存入後背包數量不符 %d→%d（預期 %d）", itemBefore, got, itemBefore-int64(cfg.WhItemCount))
		}
	}
	run.finish(c, "warehouse_deposit", depositStart, err)
	if err != nil {
		run.finish(c, "warehouse_cycle", cycleStart, err)
		return err
	}
	run.deposits.Add(1)

	// --- 重新取得清單，找出剛存入的列 ---
	withdrawStart := time.Now()
	rows, _, err := run.openWarehouse(c, st)
	var row *warehouseRow
	if err == nil {
		itemName := run.names.nameOf(cfg.WhItemID)
		for i := range rows {
			if rows[i].Name == itemName && rows[i].Count >= cfg.WhItemCount {
				row = &rows[i]
				break
			}
		}
		if row == nil {
			err = fmt.Errorf("倉庫清單中找不到 %s（%d 列）", itemName, len(rows))
		}
	}
	// --- 領出 ---
	if err == nil {
		err = c.sendWarehouseOp(st.npcObjID, 3, row.ObjectID, cfg.WhItemCount)
	}
	if err == nil {
		deadline := time.Now().Add(timeout)
		for {
			if c.countOf(cfg.WhItemID) == itemBefore && c.countOf(world.AdenaItemID) == goldBefore-int64(cfg.WarehouseFee) {
				break
			}
			if time.Now().After(deadline) {
				err = fmt.Errorf("領出後資產不符: 物品 %d→%d（預期 %d）金幣 %d→%d（預期 %d）%s",
					itemBefore, c.countOf(cfg.WhItemID), itemBefore,
					goldBefore, c.countOf(world.AdenaItemID), goldBefore-int64(cfg.WarehouseFee), c.recentChat())
				if c.countOf(cfg.WhItemID) == itemBefore-int64(cfg.WhItemCount) {
					err = fmt.Errorf("%w: %v", errTimeout, err)
				}
				break
			}
			_, werr := c.waitFor(time.Until(deadline), func(*ReceivedPacket) bool { return true })
			if werr != nil && !errors.Is(werr, errTimeout) {
				err = werr
				break
			}
		}
	}
	run.finish(c, "warehouse_withdraw", withdrawStart, err)
	if err == nil {
		run.withdrawals.Add(1)
	}
	run.finish(c, "warehouse_cycle", cycleStart, err)
	return err
}

// ---------------------------------------------------------------
// 資產帳本
// ---------------------------------------------------------------

type assetLedger struct {
	run     *loadRun
	itemIDs []int32
	start   map[int32]int64
	whStart map[int32]int64
	whEnd   map[int32]int64
}

func newAssetLedger(run *loadRun, itemIDs []int32) *assetLedger {
	uniq := map[int32]bool{}
	var ids []int32
	for _, id := range itemIDs {
		if !uniq[id] {
			uniq[id] = true
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return &assetLedger{run: run, itemIDs: ids, start: map[int32]int64{}, whStart: map[int32]int64{}, whEnd: map[int32]int64{}}
}

func (l *assetLedger) snapshotStart() {
	for _, id := range l.itemIDs {
		var total int64
		for _, c := range l.run.clients {
			total += c.countOf(id)
		}
		l.start[id] = total + l.whStart[id]
	}
}

func (l *assetLedger) addWarehouse(c *botClient, rows []warehouseRow, atStart bool) {
	target := l.whEnd
	if atStart {
		target = l.whStart
	}
	for _, row := range rows {
		if id := l.run.names.lookup(row.Name); id != 0 {
			target[id] += int64(row.Count)
		}
	}
}

// report 以 itemID 為鍵產生核對結果；金幣預期扣除領出手續費（含 warmup）。
func (l *assetLedger) report(run *loadRun) map[string]assetReport {
	out := map[string]assetReport{}
	for _, id := range l.itemIDs {
		var end int64
		for _, c := range run.clients {
			end += c.countOf(id)
		}
		end += l.whEnd[id]
		expected := l.start[id]
		if id == world.AdenaItemID {
			expected -= run.withdrawals.Load() * int64(run.cfg.WarehouseFee)
		}
		out[fmt.Sprintf("item_%d", id)] = assetReport{Start: l.start[id], End: end, Expected: expected, OK: end == expected}
	}
	return out
}

// ---------------------------------------------------------------
// 輸出
// ---------------------------------------------------------------

func printLoadSummary(r *loadReport) {
	fmt.Println("========================================")
	fmt.Printf("  負載結果  scenario=%s clients=%d warmup=%.0fs measured=%.1fs\n", r.Scenario, r.Clients, r.WarmupS, r.MeasuredS)
	fmt.Printf("  登入: %d/%d 成功\n", r.Login.Success, r.Login.Attempts)
	names := make([]string, 0, len(r.Ops))
	for name := range r.Ops {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		op := r.Ops[name]
		if op.Attempts == 0 && op.Warmup.Attempts == 0 {
			continue
		}
		fmt.Printf("  %-19s attempts=%d ok=%d err=%d timeout=%d  p50=%.1fms p95=%.1fms p99=%.1fms max=%.1fms  %.2f/s  (warmup ok=%d err=%d timeout=%d)\n",
			name, op.Attempts, op.Success, op.Errors, op.Timeouts,
			op.Latency.P50, op.Latency.P95, op.Latency.P99, op.Latency.Max, op.Throughput,
			op.Warmup.Success, op.Warmup.Errors, op.Warmup.Timeouts)
	}
	fmt.Printf("  totals: withdrawals=%d deposits=%d trades=%d moves=%d (含 warmup)\n",
		r.Totals.TotalWarehouseWithdrawals, r.Totals.TotalWarehouseDeposits, r.Totals.TotalTrades, r.Totals.TotalMoves)
	keys := make([]string, 0, len(r.Assets))
	for k := range r.Assets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a := r.Assets[k]
		mark := "✅"
		if !a.OK {
			mark = "❌"
		}
		fmt.Printf("  %s %s start=%d end=%d expected=%d\n", mark, k, a.Start, a.End, a.Expected)
	}
	if r.Disconnects > 0 {
		fmt.Printf("  ⚠️  斷線次數: %d\n", r.Disconnects)
	}
	if r.PacketBufferOverflows > 0 {
		fmt.Printf("  ⚠️  收包緩衝溢出: %d\n", r.PacketBufferOverflows)
	}
	if len(r.Events) > 0 {
		fmt.Printf("  事件 %d 筆（另略過 %d）：\n", len(r.Events), r.EventsDropped)
		for i, ev := range r.Events {
			if i >= 10 {
				fmt.Printf("    ... 其餘見 JSON\n")
				break
			}
			fmt.Printf("    [%s] %s %s %s: %s\n", ev.Phase, ev.Client, ev.Op, ev.Kind, ev.Detail)
		}
	}
	if r.OK {
		fmt.Println("  結果: PASS")
	} else {
		fmt.Printf("  結果: FAIL — %s\n", r.Failure)
	}
	fmt.Println("========================================")
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// loadPasswordFromEnv 旗標未給密碼時讀環境變數。
func loadPasswordFromEnv(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	return os.Getenv("L1JGO_BOT_PASSWORD")
}
