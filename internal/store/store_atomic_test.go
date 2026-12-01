package store

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestWriteFileAtomicConcurrentSamePath T1（批⑩ P2-7a）：50 goroutine 并发写同一路径
// → 每个写者只碰自己的随机 tmp（旧固定 path+".tmp" 会互踩：后写者 O_TRUNC 清掉先写者
// 尚未 rename 的内容、失败清理还会把别人的 tmp 从脚下删掉），终态必须是某个写者的
// 完整载荷、零错误、零 .tmp 残留。旧实现「偶发红」，用大载荷+同帧起跑加压逼出来。
func TestWriteFileAtomicConcurrentSamePath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shared.yaml")
	const writers = 50
	payloadSize := 64 * 1024
	payloads := make([][]byte, writers)
	for i := range payloads {
		p := make([]byte, payloadSize)
		// 每字节带写者标记：任何交错写都无法与单一载荷逐字节全等
		for j := range p {
			p[j] = byte(i%255 + 1)
		}
		payloads[i] = p
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start // 屏障：50 个写者同帧起跑，最大化互踩窗口
			errs[i] = writeFileAtomic(path, payloads[i])
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	matched := false
	for _, p := range payloads {
		if bytes.Equal(got, p) {
			matched = true // rename 原子性保证终态是其中一个写者的完整载荷
			break
		}
	}
	if !matched {
		t.Fatalf("final content is not any single writer's payload (interleaved writes); len=%d", len(got))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "shared.yaml" {
		t.Fatalf("tmp leftover after concurrent writes: %v", entries)
	}
}

// TestWriteFileAtomicRenameFailureCleansOwnTmp T1 侧二：rename 失败注入（目标为目录）
// → 显式报错且零 tmp 残留（失败路径只清自己的随机 tmp，绝不误删他者）。
func TestWriteFileAtomicRenameFailureCleansOwnTmp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "blocker")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(target, []byte("data")); err == nil {
		t.Fatal("rename onto a directory: want error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "blocker" {
		t.Fatalf("tmp leftover after failed rename: %v", entries)
	}
}
