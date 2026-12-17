package main

import (
	"testing"
	"time"
)

func TestTunKeepAliveRebuildsAfterTwoFailures(t *testing.T) {
	var k tunKeepAlive
	if k.result("a", false) {
		t.Fatal("one failed probe must not rebuild the tunnel")
	}
	if got := k.failsFor("a"); got != 1 {
		t.Fatalf("fails = %d, want 1", got)
	}
	if !k.result("a", false) {
		t.Fatal("the second failed probe must ask for a rebuild")
	}
	if got := k.failsFor("a"); got != 0 {
		t.Fatalf("fails = %d, want reset after a rebuild", got)
	}
	if k.result("a", true) {
		t.Fatal("a successful probe must never rebuild")
	}
	if k.result("b", false) {
		t.Fatal("the first failure of another point must not rebuild")
	}
	if !k.result("b", false) {
		t.Fatal("failures must be counted per access point")
	}
	k.reset()
	if got := k.failsFor("b"); got != 0 {
		t.Fatalf("fails after reset = %d, want 0", got)
	}
}

func TestTunKeepAliveProbesAtMostEvery90s(t *testing.T) {
	var k tunKeepAlive
	now := time.Now()
	if !k.shouldRun(now) {
		t.Fatal("first probe should run")
	}
	if k.shouldRun(now.Add(30 * time.Second)) {
		t.Fatal("a second probe inside the interval must wait")
	}
	if !k.shouldRun(now.Add(2 * time.Minute)) {
		t.Fatal("the probe must run again after the interval")
	}
}

// 重建之间的等待按指数退避增长：单次失败很快就会重试，连续失败则越来越慢。
func TestTunKeepAliveExponentialBackoff(t *testing.T) {
	var k tunKeepAlive
	now := time.Now()
	if !k.mayRebuild(now) {
		t.Fatal("首次重建应立即允许")
	}
	k.noteRebuild(now)
	if k.mayRebuild(now.Add(500 * time.Millisecond)) {
		t.Fatal("刚重建后不应立刻再重建")
	}
	// 第二次的等待应比第一次长
	first := k.nextRebuildAt.Sub(now)
	k.noteRebuild(now.Add(first + time.Millisecond))
	second := k.nextRebuildAt.Sub(now)
	if second <= first {
		t.Fatalf("退避没有增长：first=%v second=%v", first, second)
	}

	// 探活成功后回到最短等待。
	k.noteHealthy()
	if !k.mayRebuild(time.Now()) {
		t.Fatal("探活成功后应允许立即重建")
	}
}

func TestTunKeepAliveBackoffCaps(t *testing.T) {
	var k tunKeepAlive
	now := time.Now()
	var last time.Duration
	for i := 0; i < 20; i++ {
		k.noteRebuild(now)
		d := k.nextRebuildAt.Sub(now)
		if i > 0 && d < last {
			t.Fatalf("退避在增长后又变小：i=%d %v < %v", i, d, last)
		}
		last = d
		now = k.nextRebuildAt
	}
	if last > tunRebuildBackoff[len(tunRebuildBackoff)-1]*time.Second {
		t.Fatalf("退避超过了上限：%v", last)
	}
}
