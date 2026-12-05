package app

import (
	"fmt"
	"runtime"
	"testing"
	"weak"
)

// TestImageNotKeptAfterTurn checks that no closure and no queue slot keeps the image of a
// message after its turn ends. Before the fix, each topic key kept its last image.
func TestImageNotKeptAfterTurn(t *testing.T) {
	const keys, size = 8, 2 << 20 // 2 MB for each image; a weak pointer needs 64 KB or more
	h := newImageHarness(t)
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	ptrs := make([]weak.Pointer[byte], 0, keys)
	for i := range keys {
		data := make([]byte, size)
		for j := range data {
			data[j] = byte(j*31 + i)
		}
		ptrs = append(ptrs, weak.Make(&data[0]))
		// Use the topic key form of BenchmarkImageMemoryKept: one key for each topic.
		h.Send(t, fmt.Sprintf("telegram:group:-1001234:%d", i+1), data)
	}
	h.WaitIdle(t)
	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if kept := int64(after.HeapInuse) - int64(before.HeapInuse); kept >= 4<<20 {
		t.Fatalf("%d bytes stay in the heap after %d image turns, want less than 4 MiB", kept, keys)
	}
	for i, p := range ptrs {
		if p.Value() != nil {
			t.Fatalf("the image of topic %d is still in memory after its turn", i+1)
		}
	}
}
