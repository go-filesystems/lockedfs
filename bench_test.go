// SPDX-License-Identifier: BSD-3-Clause

package lockedfs

import (
	"testing"

	filesystem "github.com/go-filesystems/interface"
)

// The wrapper sits on every I/O: its cost over the bare driver is one
// uncontended mutex pair and nothing allocated.
func BenchmarkBare(b *testing.B) {
	d := struct {
		plainFS
		mOpen
	}{}
	f, _ := d.OpenFile("/x")
	w := f.(filesystem.WritableFile)
	buf := make([]byte, 4096)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = w.WriteAt(buf, 0)
	}
}

func BenchmarkLockedHandleWriteAt(b *testing.B) {
	f, _ := Lock(struct {
		plainFS
		mOpen
	}{}).(filesystem.Opener).OpenFile("/x")
	w := f.(filesystem.WritableFile)
	buf := make([]byte, 4096)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = w.WriteAt(buf, 0)
	}
}

func BenchmarkLockedStat(b *testing.B) {
	w := Lock(plainFS{})
	b.ReportAllocs()
	for b.Loop() {
		_, _ = w.Stat("/x")
	}
}
