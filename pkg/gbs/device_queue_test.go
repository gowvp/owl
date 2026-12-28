package gbs

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestProgressRegistryRace 并发读写进度：轮询 goroutine 读快照、聚合 goroutine 更新，
// 在 go test -race 下必须无数据竞争（修复前共享指针字段被多协程读写）。
func TestProgressRegistryRace(t *testing.T) {
	prev := opProgressStore
	opProgressStore = &progressRegistry{entries: make(map[string]*progressEntry)}
	t.Cleanup(func() { opProgressStore = prev })

	const ch = "ch-race"
	const sn = "123456"
	progressInit(ch, "dev-1", &opProgress{QueryID: sn, Op: "recordinfo", State: "queued", QueuedAt: time.Now().Unix()})
	progressInit("ch-other", "dev-2", &opProgress{QueryID: "other", Op: "recordinfo", State: "queued"})

	var wg sync.WaitGroup
	// 写方：模拟设备回复页 + 状态推进
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				progressUpdate(ch, sn, func(p *opProgress) {
					p.Pages++
					p.Items += 10
					p.SumNum = 40
					p.State = "responding"
				})
				_ = progressSummary(ch, sn)
			}
		}(i)
	}
	// 读方：模拟 HTTP 进度轮询（含错误通道归属）
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if p, ok := GetOpProgress(ch, sn); ok {
					_ = p.Pages + p.Items + p.SumNum
				}
				// 归属不符必须视为不存在
				if _, ok := GetOpProgress("ch-other", sn); ok {
					t.Errorf("通道归属不符不应返回进度")
					return
				}
			}
		}()
	}
	wg.Wait()

	p, ok := progressGet(ch, sn)
	if !ok {
		t.Fatal("应能读到进度快照")
	}
	if p.Pages != 8*50 || p.Items != 8*50*10 || p.SumNum != 40 || p.State != "responding" {
		t.Fatalf("并发更新后进度应累加完整: %+v", p)
	}
	// 快照隔离：对返回值的修改不得影响存储
	p.Pages = 0
	if again, _ := progressGet(ch, sn); again.Pages != 8*50 {
		t.Fatalf("返回快照不得共享存储: %+v", again)
	}
}

// TestProgressOwnershipAndExpiry 通道归属校验 + 已结束进度过期清理
func TestProgressOwnershipAndExpiry(t *testing.T) {
	prev := opProgressStore
	prevTTL := opProgressFinishedTTL
	opProgressStore = &progressRegistry{entries: make(map[string]*progressEntry)}
	opProgressFinishedTTL = 10 * time.Millisecond
	t.Cleanup(func() {
		opProgressStore = prev
		opProgressFinishedTTL = prevTTL
	})

	progressInit("chA", "devA", &opProgress{QueryID: "100", Op: "recordinfo", State: "queued"})
	progressInit("chB", "devB", &opProgress{QueryID: "200", Op: "recordinfo", State: "queued"})

	if _, ok := GetOpProgress("chA", "100"); !ok {
		t.Fatal("通道匹配应能查询进度")
	}
	if _, ok := GetOpProgress("chB", "100"); ok {
		t.Fatal("通道不符必须拒绝（防越权查看他人进度）")
	}
	if _, ok := GetOpProgress("chA", "999"); ok {
		t.Fatal("不存在的 sn 应返回不存在")
	}

	// 结束态（done）记录过期后应被清理；运行中的记录不得被清理
	progressUpdate("chA", "100", func(p *opProgress) { p.State = "done" })
	time.Sleep(20 * time.Millisecond)
	// 重置节流窗口以便立即清理
	opProgressStore.mu.Lock()
	opProgressStore.lastSweep = time.Time{}
	opProgressStore.mu.Unlock()
	if _, ok := GetOpProgress("chA", "100"); ok {
		t.Fatal("已结束并过期的进度记录应被清理")
	}
	if _, ok := GetOpProgress("chB", "200"); !ok {
		t.Fatal("运行中的进度不得被清理")
	}

	// 未结束的记录即使久置也不清理（清理只针对 done/failed）
	progressUpdate("chB", "200", func(p *opProgress) { p.State = "sent" })
	time.Sleep(20 * time.Millisecond)
	opProgressStore.mu.Lock()
	opProgressStore.lastSweep = time.Time{}
	opProgressStore.mu.Unlock()
	if _, ok := progressGet("chB", "200"); !ok {
		t.Fatalf("运行中（sent）记录不应被过期清理")
	}
	// 更新使用错误归属通道必须被忽略
	progressUpdate("chB", "200", func(p *opProgress) { p.State = "done" })
	progressUpdate("chA", "200", func(p *opProgress) { p.LastMsg = "hijack" })
	if p, _ := progressGet("chB", "200"); p.LastMsg == "hijack" {
		t.Fatalf("错误归属通道不得更新进度: %+v", p)
	}
}

// TestProgressSummary 摘要文本带上当前状态与页数
func TestProgressSummary(t *testing.T) {
	prev := opProgressStore
	opProgressStore = &progressRegistry{entries: make(map[string]*progressEntry)}
	t.Cleanup(func() { opProgressStore = prev })

	progressInit("ch", "dev", &opProgress{QueryID: "9", Op: "recordinfo", State: "queued", QueuedAt: 1})
	progressUpdate("ch", "9", func(p *opProgress) { p.Pages = 1; p.SumNum = 3; p.Items = 2; p.State = "responding" })
	got := progressSummary("ch", "9")
	want := fmt.Sprintf("recordinfo query_id=9 state=responding pages=1/3 items=2")
	if got != want {
		t.Fatalf("摘要错误: got %q want %q", got, want)
	}
	if progressSummary("other", "9") != "" {
		t.Fatal("通道归属不符时摘要应为空")
	}
}

// TestProgressTerminalNoRevert 终态不可回退：done/failed 之后迟到帧不得把进度改回中间态
// （评审意见：迟到响应可能使终态回退）。
func TestProgressTerminalNoRevert(t *testing.T) {
	const sn = "900001"
	progressInit("chT", "devT", &opProgress{QueryID: sn, Op: "recordinfo", State: "queued"})
	progressUpdate("chT", sn, func(p *opProgress) {
		p.State = "failed"
		p.LastMsg = "timeout"
	})
	progressUpdate("chT", sn, func(p *opProgress) {
		p.State = "responding"
		p.Pages++
	})
	p, ok := GetOpProgress("chT", sn)
	if !ok {
		t.Fatal("进度记录不应消失")
	}
	if p.State != "failed" || p.Pages != 0 {
		t.Fatalf("终态不应被迟到更新回退: state=%s pages=%d", p.State, p.Pages)
	}
}

// TestProgressQueryIDIsolation 回归（评审 #85 二次）：进度身份是与 SIP SN 无关的 queryID。
// 同通道并发两次检索各自按 queryID 精确查询互不覆盖；同名 queryID 在途时拒绝重复登记，
// 结束后同名重试允许重新登记；不再有「按通道取最近一次」的模糊入口（会把 A 的进度串成 B 的）。
func TestProgressQueryIDIsolation(t *testing.T) {
	prev := opProgressStore
	opProgressStore = &progressRegistry{entries: make(map[string]*progressEntry)}
	t.Cleanup(func() { opProgressStore = prev })

	// 两个通道同名 queryID 互不影响
	if !progressInit("chA", "devA", &opProgress{QueryID: "q-1", Op: "recordinfo", State: "queued"}) {
		t.Fatal("首次登记应成功")
	}
	if !progressInit("chB", "devB", &opProgress{QueryID: "q-1", Op: "recordinfo", State: "queued"}) {
		t.Fatal("另一通道同名 queryID 应独立登记")
	}
	progressUpdate("chA", "q-1", func(p *opProgress) { p.Pages = 3; p.State = "responding" })
	if pB, ok := GetOpProgress("chB", "q-1"); !ok || pB.Pages != 0 {
		t.Fatalf("chA 的更新不得影响 chB，实际 %+v ok=%v", pB, ok)
	}

	// 同通道并发两次检索：A 在 responding，B 排队，按 queryID 各自取到自己的进度
	if !progressInit("chA", "devA", &opProgress{QueryID: "q-2", Op: "recordinfo", State: "queued"}) {
		t.Fatal("同通道不同 queryID 应可并发登记")
	}
	pA, ok := GetOpProgress("chA", "q-1")
	if !ok || pA.State != "responding" || pA.Pages != 3 {
		t.Fatalf("A 的进度应按 queryID q-1 取到（responding/pages=3），实际 %+v ok=%v", pA, ok)
	}
	pB2, ok := GetOpProgress("chA", "q-2")
	if !ok || pB2.State != "queued" {
		t.Fatalf("B 的进度应按 queryID q-2 取到（queued），实际 %+v ok=%v", pB2, ok)
	}

	// 同通道同名 queryID 在途时拒绝重复登记（避免两次检索共用一份进度互相覆盖）
	if progressInit("chA", "devA", &opProgress{QueryID: "q-2", Op: "recordinfo", State: "queued"}) {
		t.Fatal("在途的同名 queryID 重复登记应被拒绝")
	}
	// 该次检索结束后同名重试允许重新登记，且进度重置
	progressUpdate("chA", "q-2", func(p *opProgress) { p.State = "done"; p.Pages = 5 })
	if !progressInit("chA", "devA", &opProgress{QueryID: "q-2", Op: "recordinfo", State: "queued"}) {
		t.Fatal("已结束的同名 queryID 应允许重新登记（重试场景）")
	}
	if p, _ := GetOpProgress("chA", "q-2"); p.State != "queued" || p.Pages != 0 {
		t.Fatalf("重新登记后进度应重置，实际 %+v", p)
	}
}
