package vpn

import (
	"context"
	"net"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qy/easyconnect/internal/model"
)

func tunnelApps() []App {
	return []App{{
		ID:   "app-1",
		Name: "内部数据库",
		Addresses: []AppAddress{
			{Protocol: "tcp", Host: "10.1.2.3", Port: "3306"},
		},
	}}
}

// probeNow clears the probe throttle so a test can run several rounds back to
// back.
func probeNow(m *Manager, id string) {
	m.mu.Lock()
	if ep := m.points[id]; ep != nil {
		ep.lastProbe = time.Time{}
	}
	m.mu.Unlock()
	m.probeAll(true)
}

// A busy tunnel still gets the periodic heartbeat: a tunnel that carries
// traffic can be half dead (one direction or one session gone), and a probe
// that only runs while idle never notices that.
func TestHeartbeatProbesBusyTunnelToo(t *testing.T) {
	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: true,
	})
	cfg.Settings.HealthIntervalSec = 60
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})
	sess := conn.session("a")
	m.mu.Lock()
	m.points["a"].info.Apps = tunnelApps()
	m.mu.Unlock()

	// Traffic was just carried; the heartbeat still probes next period.
	m.noteTraffic("a")
	probeNow(m, "a")

	sess.mu.Lock()
	dials := len(sess.dials)
	sess.mu.Unlock()
	if dials == 0 {
		t.Fatal("busy tunnel was not probed by the heartbeat")
	}
	if v, _ := m.View("a"); v.TunnelState != "" {
		t.Errorf("tunnel state = %q, want empty", v.TunnelState)
	}
}

// The heartbeat period is the only gate: a probe within the period is skipped,
// one after it runs, regardless of how recently real traffic flowed.
func TestHeartbeatRespectsPeriod(t *testing.T) {
	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: true,
	})
	cfg.Settings.HealthIntervalSec = 60
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})
	sess := conn.session("a")
	m.mu.Lock()
	m.points["a"].info.Apps = tunnelApps()
	// Claim a probe just happened: the next one must wait a full period.
	m.points["a"].lastProbe = time.Now()
	m.mu.Unlock()

	m.probeAll(true)
	sess.mu.Lock()
	first := len(sess.dials)
	sess.mu.Unlock()
	if first != 0 {
		t.Fatalf("probe ran inside the period (%d dials)", first)
	}

	m.mu.Lock()
	m.points["a"].lastProbe = time.Now().Add(-61 * time.Second)
	m.mu.Unlock()
	m.probeAll(true)
	sess.mu.Lock()
	second := len(sess.dials)
	sess.mu.Unlock()
	if second == 0 {
		t.Fatal("probe did not run after the period elapsed")
	}
}

func TestHeartbeatMarksDeadTunnelAndSchedulesRebuild(t *testing.T) {
	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: true,
	})
	cfg.Settings.HealthIntervalSec = 60
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})
	sess := conn.session("a")
	sess.dialErr = errors.New("tunnel closed by server")

	m.mu.Lock()
	m.points["a"].info.Apps = tunnelApps()
	m.mu.Unlock()

	probeNow(m, "a")
	v, _ := m.View("a")
	if v.TunnelState != "degraded" || v.TunnelFails != 1 {
		t.Fatalf("after one failure: state=%q fails=%d, want degraded/1", v.TunnelState, v.TunnelFails)
	}
	if v.State != StateOnline {
		t.Fatalf("state = %v, want still online after first failure", v.State)
	}

	probeNow(m, "a")
	probeNow(m, "a")
	v, _ = m.View("a")
	if v.State != StateError || v.TunnelState != "dead" {
		t.Fatalf("after three failures: state=%v tunnel=%q, want error/dead", v.State, v.TunnelState)
	}
	if !strings.Contains(v.Error, "隧道已失效") {
		t.Errorf("error = %q, want it to say the tunnel died while the login stays valid", v.Error)
	}
	m.mu.Lock()
	retryAt := m.points["a"].retryAt
	m.mu.Unlock()
	if retryAt.IsZero() {
		t.Error("no automatic rebuild was scheduled")
	}
}

type unprobeableSession struct {
	*fakeSession
}

func (u unprobeableSession) Probe(context.Context) error { return errProbeUnavailable }

func TestUnprobeableTunnelIsNotAFailure(t *testing.T) {
	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: true,
	})
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})
	// No application address and no remote DNS: nothing to probe through.
	m.mu.Lock()
	m.points["a"].sess = unprobeableSession{m.points["a"].sess.(*fakeSession)}
	m.points["a"].lastTraffic = time.Time{}
	m.mu.Unlock()

	m.probeAll(true)
	v, _ := m.View("a")
	if v.TunnelState != "" || v.TunnelFails != 0 {
		t.Fatalf("tunnel state = %q fails = %d, want untouched", v.TunnelState, v.TunnelFails)
	}
	if v.State != StateOnline {
		t.Fatalf("state = %v, want online", v.State)
	}
}

func TestKeepAliveTargetSkipsDomainsAndRanges(t *testing.T) {
	apps := []App{{Addresses: []AppAddress{
		{Protocol: "tcp", Host: "db.internal.example", Port: "3306"},
		{Protocol: "tcp", Host: "10.0.0.1-10.0.0.9", Port: "443"},
		{Protocol: "tcp", Host: "10.1.2.3", Port: "3306"},
	}}}
	if got, want := keepAliveTarget(apps), "10.1.2.3:3306"; got != want {
		t.Fatalf("keepAliveTarget = %q, want %q", got, want)
	}
	if got := keepAliveTarget(nil); got != "" {
		t.Fatalf("keepAliveTarget(nil) = %q, want empty", got)
	}
}


// 隧道重建的等待按指数增长，而不是固定次数后放弃。
func TestTunnelRebuildDelayGrows(t *testing.T) {
	prev := time.Duration(0)
	for n := 1; n <= len(tunnelRebuildDelays)+3; n++ {
		d := tunnelRebuildDelay(n)
		if d < prev {
			t.Fatalf("第 %d 次重建的等待 %v 小于上一次 %v", n, d, prev)
		}
		prev = d
	}
	if tunnelRebuildDelay(1) != tunnelRebuildDelays[0] {
		t.Fatalf("首次等待 = %v，想要 %v", tunnelRebuildDelay(1), tunnelRebuildDelays[0])
	}
	// 超过表长后沿用最后一次的等待，不再增长。
	last := tunnelRebuildDelay(len(tunnelRebuildDelays) + 1)
	if got := tunnelRebuildDelay(len(tunnelRebuildDelays) + 100); got != last {
		t.Fatalf("超过表长后应保持最后一次等待，got=%v want=%v", got, last)
	}
}

// 登录态巡检：默认 120 秒一次；TUN 接管（GUI 没有本地 session）时也要
// 能巡检，否则会话过期只能靠隧道失败反推。
func TestSessionMonitorCoversTunServedPoint(t *testing.T) {
	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: true,
	})
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})

	// 默认监测间隔是 120 秒（而不是 300）。
	if got := m.points["a"].cfg.MonitorIntervalSeconds(); got != 120 {
		t.Fatalf("默认监测间隔 = %d，想要 120", got)
	}
	// TUN 接管后 ep.sess 为空但 tunServed 为真：仍应被巡检选中。
	m.SetTunServed([]string{"a"})
	m.mu.RLock()
	ep := m.points["a"]
	served := ep.tunServed
	hasSess := ep.sess != nil
	m.mu.RUnlock()
	if !served || hasSess {
		t.Fatalf("TUN 接管状态不对：tunServed=%v sess!=nil=%v", served, hasSess)
	}
}

// TUN 接管时必须清掉 aliveAt：否则接管后的第一次巡检会被
// 「距上次检测不足一个周期」跳过，刚接管时的会话失效要等一整周期。
func TestSetTunServedClearsAliveAt(t *testing.T) {
	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: true,
	})
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})
	// 模拟刚检测过：aliveAt 是现在，aliveState 有效。
	m.mu.Lock()
	m.points["a"].aliveAt = time.Now()
	m.points["a"].aliveState = "有效"
	m.mu.Unlock()

	m.SetTunServed([]string{"a"})
	m.mu.RLock()
	ep := m.points["a"]
	aliveAt := ep.aliveAt
	state := ep.aliveState
	m.mu.RUnlock()
	if !aliveAt.IsZero() {
		t.Fatalf("接管后 aliveAt 应清零，实际 %v", aliveAt)
	}
	if state != "由 TUN 接管" {
		t.Fatalf("接管后 aliveState = %q", state)
	}
}

// TUN 关闭（SetTunServed(nil)）后，点不再有隧道也没有本地会话，不能继续
// 显示「在线」——否则 Connect 会把它当已在线跳过，成为永久僵尸。
func TestTunOffDoesNotLeaveZombieOnline(t *testing.T) {
	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: true,
	})
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})

	m.SetTunServed([]string{"a"})
	// 关闭 TUN：点交回来，应立刻进 Connecting（不是继续 Online）。
	m.SetTunServed(nil)
	m.mu.RLock()
	ep := m.points["a"]
	served := ep.tunServed
	st := ep.state
	m.mu.RUnlock()
	if served {
		t.Fatal("关闭 TUN 后 tunServed 应为 false")
	}
	if st == StateOnline {
		t.Fatalf("关闭 TUN 后点仍是 Online（僵尸状态）")
	}
	// 重新登录应能走通：连接器再次被调用。
	waitFor(t, "online again", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})
}

// aliveSession 是一个可指定 CheckAlive 结果的假会话。
type aliveSession struct {
	*fakeSession
	valid bool
}

func (a *aliveSession) CheckAlive(ctx context.Context) (AliveStatus, error) {
	return AliveStatus{Valid: a.valid, Code: 0, Message: "test"}, nil
}

// 服务端判定会话失效时，页面上的「在线」必须立刻消失：不能等第二次
// 失败才把 state 改成 Error（那会让用户盯着一个假的绿点）。
func TestSessionInvalidReflectsInStateImmediately(t *testing.T) {
	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: true,
	})
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})

	sess := conn.session("a")
	alive := &aliveSession{fakeSession: sess, valid: false}
	m.mu.Lock()
	m.points["a"].sess = alive
	m.mu.Unlock()

	// 第一次检测就应把 state 从 Online 改走。
	m.checkSession("a", "A", alive)
	v, _ := m.View("a")
	if v.State == StateOnline {
		t.Fatal("会话失效后页面仍显示 Online")
	}
	if v.Alive != "已失效" {
		t.Fatalf("Alive = %q，想要 已失效", v.Alive)
	}
}

// 第一次失败后 state 已是 Error，但该点仍要被 checkSessions 选中做复核；
// 第二次失败才 markInvalid 并安排重连。
func TestSessionInvalidStillRechecksAfterFirstFailure(t *testing.T) {
	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: true,
	})
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})

	sess := conn.session("a")
	alive := &aliveSession{fakeSession: sess, valid: false}
	m.mu.Lock()
	m.points["a"].sess = alive
	m.points["a"].aliveAt = time.Time{}
	m.mu.Unlock()

	// 第一次失败：state 变 Error（不再显示在线），但会安排 10 秒后复核。
	m.checkSession("a", "A", alive)
	v, _ := m.View("a")
	if v.State == StateOnline {
		t.Fatal("第一次失败后不应仍显示 Online")
	}
	m.mu.RLock()
	retryAt := m.points["a"].aliveRetryAt
	fails := m.points["a"].aliveFails
	aliveAt := m.points["a"].aliveAt
	m.mu.RUnlock()
	if fails != 1 || retryAt.IsZero() {
		t.Fatalf("第一次失败后 fails=%d retryAt=%v", fails, retryAt)
	}

	// 复核应仍会选中这个点（把时间拨到复核时间之后）。
	m.mu.Lock()
	m.points["a"].aliveRetryAt = time.Now().Add(-time.Second)
	m.points["a"].aliveAt = time.Time{}
	m.mu.Unlock()
	_ = aliveAt
	m.checkSessions()
	waitFor(t, "second failure", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.points["a"].aliveFails >= 2
	})
}

// TUN 关闭后点要重新登录，而它原来的 SOCKS5 代理还占着端口：必须先关掉
// 旧代理再 Connect，否则新登录会以「address already in use」失败。
func TestTunOffReleasesSocksPortBeforeReconnect(t *testing.T) {
	// 先拿一个空闲端口，再让接入点用它。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	conn := &fakeConnector{}
	cfg := testConfig(model.AccessPoint{
		ID: "a", Name: "A", Server: "a.example", Port: 443, Username: "u", InPool: false,
		SocksPort: port,
	})
	cfg.Points[0].SocksPort = port // testConfig 会把 SocksPort 归零
	m := newTestManager(t, conn.Connect, cfg)
	m.Connect("a")
	waitFor(t, "online", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})

	// 交给 TUN：proxy 保留（改成 directDial），仍占着端口。
	m.SetTunServed([]string{"a"})
	m.mu.RLock()
	bound := m.points["a"].proxy != nil
	m.mu.RUnlock()
	if !bound {
		t.Fatal("TUN 接管后应保留 independent SOCKS proxy")
	}

	// 关闭 TUN：应关掉旧 proxy 并重新登录成功。
	m.SetTunServed(nil)
	waitFor(t, "online again after TUN off", func() bool {
		v, _ := m.View("a")
		return v.State == StateOnline
	})
}
