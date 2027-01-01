//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

package memory

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type retryScanDir struct {
	users []UserRef
}

func (d *retryScanDir) GetUser(context.Context, uint) (UserRef, error) {
	return UserRef{}, ErrUserNotFound
}

func (d *retryScanDir) ListEnabledUsers(context.Context) ([]UserRef, error) {
	return append([]UserRef(nil), d.users...), nil
}

type retryMockRepo struct {
	mu        sync.Mutex
	dueIDs    []uint
	dueErr    error
	gotNow    time.Time
	gotLimit  int
	listCalls int
}

func (r *retryMockRepo) GetByUserID(context.Context, uint) (*MappingRecord, error) {
	return nil, ErrMappingNotFound
}

func (r *retryMockRepo) Acquire(context.Context, uint, string, time.Time) (bool, error) {
	return false, nil
}

func (r *retryMockRepo) Update(context.Context, uint, string, map[string]any) (bool, error) {
	return false, nil
}

func (r *retryMockRepo) ListDueUserIDs(_ context.Context, now time.Time, limit int) ([]uint, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gotNow = now
	r.gotLimit = limit
	r.listCalls++
	if r.dueErr != nil {
		return nil, r.dueErr
	}
	return append([]uint(nil), r.dueIDs...), nil
}

// TestProvisionerEnqueueDueRetries 验证 enqueueDueRetries 用当前 UTC 时间与 limit=200 拉取到期用户并逐个投递队列，错误时只告警不中断。
func TestProvisionerEnqueueDueRetries(t *testing.T) {
	repo := &retryMockRepo{dueIDs: []uint{11, 12, 13}}
	cfg := Config{AutoProvision: true}
	p := NewProvisioner(cfg, ProvisionerDeps{Repo: repo})
	p.enqueueDueRetries(context.Background())

	if repo.gotLimit != 200 {
		t.Fatalf("ListDueUserIDs limit = %d, want 200", repo.gotLimit)
	}
	if repo.gotNow.IsZero() || repo.gotNow.Location() != time.UTC {
		t.Fatalf("ListDueUserIDs now = %v, want non-zero UTC time", repo.gotNow)
	}
	want := []uint{11, 12, 13}
	for _, id := range want {
		select {
		case got := <-p.queue:
			if got != id {
				t.Fatalf("queued user = %d, want %d", got, id)
			}
		default:
			t.Fatalf("queue missing user %d", id)
		}
	}

	// Repo 报错时不 panic、不投递额外任务。
	repo.dueErr = errors.New("db unavailable")
	p.enqueueDueRetries(context.Background())
	if len(p.queue) != 0 {
		t.Fatalf("queue len after error = %d, want 0", len(p.queue))
	}
}

// TestProvisionerRunInitialScanNoDropOverQueueCap 验证超过 1024 队列容量的存量扫描不丢用户：队列满时阻塞，腾出空间后继续投递。
func TestProvisionerRunInitialScanNoDropOverQueueCap(t *testing.T) {
	const total = 1100
	users := make([]UserRef, 0, total)
	for i := 1; i <= total; i++ {
		users = append(users, UserRef{ID: uint(i), Username: "u", Enabled: true})
	}
	p := NewProvisioner(Config{AutoProvision: true}, ProvisionerDeps{Dir: &retryScanDir{users: users}})

	p.wg.Add(1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.runInitialScan()
	}()

	// 队列无消费者，扫描应填满 1024 后阻塞而不是丢弃剩余 76 个用户。
	deadline := time.Now().Add(2 * time.Second)
	for len(p.queue) < provisionQueueCap && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(p.queue) != provisionQueueCap {
		t.Fatalf("queue len = %d, want %d", len(p.queue), provisionQueueCap)
	}
	select {
	case <-done:
		t.Fatal("runInitialScan finished without blocking on full queue (dropped users?)")
	case <-time.After(50 * time.Millisecond):
	}

	seen := make(map[uint]bool, total)
	for i := 0; i < total; i++ {
		select {
		case id := <-p.queue:
			seen[id] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out draining initial scan at %d users (got %d unique)", i, len(seen))
		}
	}
	<-done
	if len(seen) != total {
		t.Fatalf("unique scanned users = %d, want %d", len(seen), total)
	}
}

// TestProvisionerRunInitialScanStopWhileBlocked 验证队列满阻塞期间收到 stopCh 能及时退出。
func TestProvisionerRunInitialScanStopWhileBlocked(t *testing.T) {
	users := make([]UserRef, 0, 1100)
	for i := 1; i <= 1100; i++ {
		users = append(users, UserRef{ID: uint(i), Enabled: true})
	}
	p := NewProvisioner(Config{AutoProvision: true}, ProvisionerDeps{Dir: &retryScanDir{users: users}})
	p.wg.Add(1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.runInitialScan()
	}()
	deadline := time.Now().Add(2 * time.Second)
	for len(p.queue) < provisionQueueCap && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	close(p.stopCh)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runInitialScan did not exit on stopCh while queue full")
	}
}
