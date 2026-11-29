// SPDX-License-Identifier: BSD-3-Clause

package lockedfs

import (
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	filesystem "github.com/go-filesystems/interface"
)

// One mixin per optional capability. A driver of any shape is plainFS plus a
// subset of these, spelled as an anonymous struct, so the table below is every
// one of the 2^5 shapes a driver can have.
type mOpen struct{}

func (mOpen) OpenFile(string) (filesystem.File, error) { return writableFile{}, nil }

type mTrunc struct{}

func (mTrunc) Truncate(string, int64) error { return nil }

type mLabel struct{}

func (mLabel) Label() string { return "TEST" }

type mTimes struct{}

func (mTimes) Times(string) (filesystem.FileTimes, error) { return filesystem.FileTimes{}, nil }

var errMeta = errors.New("meta reached the driver")

type mMeta struct{}

func (mMeta) Chmod(string, os.FileMode) error            { return errMeta }
func (mMeta) Chown(string, uint32, uint32) error         { return errMeta }
func (mMeta) Chtimes(string, time.Time, time.Time) error { return errMeta }

type shape struct {
	fsys                          filesystem.Filesystem
	open, trunc, label, tms, meta bool
}

// shapes is the capability table: every combination of the five optional
// interfaces, each paired with what the wrapper must answer.
var shapes = []shape{
	{struct{ plainFS }{}, false, false, false, false, false},
	{struct {
		plainFS
		mOpen
	}{}, true, false, false, false, false},
	{struct {
		plainFS
		mTrunc
	}{}, false, true, false, false, false},
	{struct {
		plainFS
		mOpen
		mTrunc
	}{}, true, true, false, false, false},
	{struct {
		plainFS
		mLabel
	}{}, false, false, true, false, false},
	{struct {
		plainFS
		mOpen
		mLabel
	}{}, true, false, true, false, false},
	{struct {
		plainFS
		mTrunc
		mLabel
	}{}, false, true, true, false, false},
	{struct {
		plainFS
		mOpen
		mTrunc
		mLabel
	}{}, true, true, true, false, false},
	{struct {
		plainFS
		mTimes
	}{}, false, false, false, true, false},
	{struct {
		plainFS
		mOpen
		mTimes
	}{}, true, false, false, true, false},
	{struct {
		plainFS
		mTrunc
		mTimes
	}{}, false, true, false, true, false},
	{struct {
		plainFS
		mOpen
		mTrunc
		mTimes
	}{}, true, true, false, true, false},
	{struct {
		plainFS
		mLabel
		mTimes
	}{}, false, false, true, true, false},
	{struct {
		plainFS
		mOpen
		mLabel
		mTimes
	}{}, true, false, true, true, false},
	{struct {
		plainFS
		mTrunc
		mLabel
		mTimes
	}{}, false, true, true, true, false},
	{struct {
		plainFS
		mOpen
		mTrunc
		mLabel
		mTimes
	}{}, true, true, true, true, false},
	{struct {
		plainFS
		mMeta
	}{}, false, false, false, false, true},
	{struct {
		plainFS
		mOpen
		mMeta
	}{}, true, false, false, false, true},
	{struct {
		plainFS
		mTrunc
		mMeta
	}{}, false, true, false, false, true},
	{struct {
		plainFS
		mOpen
		mTrunc
		mMeta
	}{}, true, true, false, false, true},
	{struct {
		plainFS
		mLabel
		mMeta
	}{}, false, false, true, false, true},
	{struct {
		plainFS
		mOpen
		mLabel
		mMeta
	}{}, true, false, true, false, true},
	{struct {
		plainFS
		mTrunc
		mLabel
		mMeta
	}{}, false, true, true, false, true},
	{struct {
		plainFS
		mOpen
		mTrunc
		mLabel
		mMeta
	}{}, true, true, true, false, true},
	{struct {
		plainFS
		mTimes
		mMeta
	}{}, false, false, false, true, true},
	{struct {
		plainFS
		mOpen
		mTimes
		mMeta
	}{}, true, false, false, true, true},
	{struct {
		plainFS
		mTrunc
		mTimes
		mMeta
	}{}, false, true, false, true, true},
	{struct {
		plainFS
		mOpen
		mTrunc
		mTimes
		mMeta
	}{}, true, true, false, true, true},
	{struct {
		plainFS
		mLabel
		mTimes
		mMeta
	}{}, false, false, true, true, true},
	{struct {
		plainFS
		mOpen
		mLabel
		mTimes
		mMeta
	}{}, true, false, true, true, true},
	{struct {
		plainFS
		mTrunc
		mLabel
		mTimes
		mMeta
	}{}, false, true, true, true, true},
	{struct {
		plainFS
		mOpen
		mTrunc
		mLabel
		mTimes
		mMeta
	}{}, true, true, true, true, true},
}

// Every shape answers exactly the capabilities of the driver it wraps (no more,
// no fewer), and each capability it answers reaches the driver.
func TestCapabilityTable(t *testing.T) {
	if len(shapes) != 32 {
		t.Fatalf("the table has %d shapes, want 2^5 = 32", len(shapes))
	}
	for _, s := range shapes {
		for _, w := range []filesystem.Filesystem{Lock(s.fsys), LockImage(s.fsys, &countingImage{})} {
			_, open := w.(filesystem.Opener)
			_, trunc := w.(filesystem.Truncater)
			_, label := w.(filesystem.LabelReader)
			_, tms := w.(filesystem.TimesReader)
			_, meta := w.(filesystem.MetadataSetter)
			if open != s.open || trunc != s.trunc || label != s.label || tms != s.tms || meta != s.meta {
				t.Fatalf("%T: got open=%v trunc=%v label=%v times=%v meta=%v, want %v %v %v %v %v",
					s.fsys, open, trunc, label, tms, meta, s.open, s.trunc, s.label, s.tms, s.meta)
			}
			if mu, ok := Mutex(w); !ok || mu == nil {
				t.Errorf("%T: Mutex = %v, %v", s.fsys, mu, ok)
			}
			if _, ok := w.(interface{ Sync() error }); !ok {
				t.Errorf("%T: the wrapper has no Sync", s.fsys)
			}
			if s.open {
				f, err := w.(filesystem.Opener).OpenFile("/x")
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := f.(filesystem.WritableFile); !ok || f.Size() != 42 {
					t.Errorf("%T: the handle lost WritableFile or Size", s.fsys)
				}
				_ = f.Close()
			}
			if s.trunc {
				if err := w.(filesystem.Truncater).Truncate("/x", 0); err != nil {
					t.Error(err)
				}
			}
			if s.label && w.(filesystem.LabelReader).Label() != "TEST" {
				t.Errorf("%T: Label lost", s.fsys)
			}
			if s.tms {
				if _, err := w.(filesystem.TimesReader).Times("/x"); err != nil {
					t.Error(err)
				}
			}
			if s.meta {
				m := w.(filesystem.MetadataSetter)
				if !errors.Is(m.Chmod("/x", 0o644), errMeta) || !errors.Is(m.Chown("/x", 1, 1), errMeta) ||
					!errors.Is(m.Chtimes("/x", time.Time{}, time.Time{}), errMeta) {
					t.Errorf("%T: a metadata call did not reach the driver", s.fsys)
				}
			}
		}
	}
}

// A handle that can only read stays read-only through the wrapper.
func TestReadOnlyHandleStaysReadOnly(t *testing.T) {
	w := Lock(struct {
		plainFS
		roOpen
	}{})
	f, err := w.(filesystem.Opener).OpenFile("/x")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.(filesystem.WritableFile); ok {
		t.Fatal("a read-only handle came back writable")
	}
	if n, err := f.ReadAt(make([]byte, 1), 0); n != 0 || err != nil {
		t.Errorf("ReadAt = %d, %v", n, err)
	}
}

type roOpen struct{}

func (roOpen) OpenFile(string) (filesystem.File, error) { return plainReadOnlyFile{}, nil }

// An OpenFile error is passed through, not wrapped into a handle.
func TestOpenFileErrorPassesThrough(t *testing.T) {
	w := Lock(struct {
		plainFS
		failOpen
	}{})
	if f, err := w.(filesystem.Opener).OpenFile("/x"); f != nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("OpenFile = %v, %v", f, err)
	}
}

type failOpen struct{}

func (failOpen) OpenFile(string) (filesystem.File, error) { return nil, os.ErrNotExist }

// Run under -race: many goroutines through every wrapped call, handles included,
// on a driver that has no lock of its own.
func TestConcurrentUseUnderRace(t *testing.T) {
	c := &counter{}
	w := Lock(struct {
		*counter
		mOpen
		mMeta
	}{c, mOpen{}, mMeta{}})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				_, _ = w.ReadFile("/x")
				f, _ := w.(filesystem.Opener).OpenFile("/x")
				_, _ = f.(filesystem.WritableFile).WriteAt([]byte{1}, 0)
				_ = f.(filesystem.WritableFile).Sync()
				_ = w.(filesystem.MetadataSetter).Chmod("/x", 0)
			}
		})
	}
	wg.Wait()
	if c.overlapped {
		t.Error("two calls were inside the driver at once")
	}
}

// Mutex is the lock the wrapper itself takes, and only for a wrapper.
func TestMutexIsTheWrappersLock(t *testing.T) {
	if mu, ok := Mutex(plainFS{}); ok || mu != nil {
		t.Errorf("Mutex of an unwrapped driver = %v, %v", mu, ok)
	}
	c := &counter{}
	w := Lock(c)
	mu, _ := Mutex(w)
	mu.Lock()
	done := make(chan struct{})
	go func() { _, _ = w.ReadFile("/x"); close(done) }()
	select {
	case <-done:
		t.Error("a call ran while the caller held the wrapper's mutex")
	case <-time.After(50 * time.Millisecond):
	}
	mu.Unlock()
	<-done
}

// Lock keeps no image: its Sync is nil, and LockImage's latches (covered in
// lockedfs_sync_test.go).
func TestLockHasNoImage(t *testing.T) {
	if err := Lock(plainFS{}).(interface{ Sync() error }).Sync(); err != nil {
		t.Errorf("Sync = %v, want nil", err)
	}
}
