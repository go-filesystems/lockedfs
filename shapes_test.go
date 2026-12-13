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
// subset of these, spelled as an anonymous struct in the generated
// shapes_table_test.go, so the table is every shape a driver can have.
type mOpen struct{}

func (mOpen) OpenFile(string) (filesystem.File, error) { return writableFile{}, nil }

type mTrunc struct{}

func (mTrunc) Truncate(string, int64) error { return nil }

type mLabel struct{}

func (mLabel) Label() string { return "TEST" }

var errSetLabel = errors.New("SetLabel reached the driver")

type mSetLabel struct{}

func (mSetLabel) SetLabel(string) error { return errSetLabel }

type mTimes struct{}

func (mTimes) Times(string) (filesystem.FileTimes, error) { return filesystem.FileTimes{}, nil }

var errMeta = errors.New("meta reached the driver")

type mMeta struct{}

func (mMeta) Chmod(string, os.FileMode) error            { return errMeta }
func (mMeta) Chown(string, uint32, uint32) error         { return errMeta }
func (mMeta) Chtimes(string, time.Time, time.Time) error { return errMeta }

var (
	errSymlink = errors.New("Symlink reached the driver")
	errLink    = errors.New("Link reached the driver")
	errGrow    = errors.New("GrowTo reached the driver")
	errResize  = errors.New("Resize reached the driver")
)

type mSymlink struct{}

func (mSymlink) Symlink(string, string) error { return errSymlink }

type mLink struct{}

func (mLink) Link(string, string) error { return errLink }

type mGrow struct{}

func (mGrow) GrowTo(int64) error { return errGrow }

type mResize struct{}

func (mResize) Resize(int64) error { return errResize }

// shapeCase is a driver and the bits of axes (the order of the axes table in
// shapes_gen_test.go) it has.
type shapeCase struct {
	mask int
	fsys filesystem.Filesystem
}

// Every shape answers exactly the capabilities of the driver it wraps (no more,
// no fewer), and each capability it answers reaches the driver.
func TestCapabilityTable(t *testing.T) {
	if len(shapeTable) != 768 {
		t.Fatalf("the table has %d shapes, want 768 (2^10 with SetLabel only beside Label)", len(shapeTable))
	}
	seen := map[int]bool{}
	for _, s := range shapeTable {
		if seen[s.mask] || !validMask(s.mask) {
			t.Fatalf("mask %#x is repeated or not a shape", s.mask)
		}
		seen[s.mask] = true
		for _, w := range []filesystem.Filesystem{Lock(s.fsys), LockImage(s.fsys, &countingImage{})} {
			has := [...]bool{
				asOK[filesystem.Opener](w), asOK[filesystem.Truncater](w), asOK[filesystem.LabelReader](w),
				asOK[filesystem.Labeller](w), asOK[filesystem.TimesReader](w), asOK[filesystem.MetadataSetter](w),
				asOK[filesystem.Symlinker](w), asOK[filesystem.HardLinker](w), asOK[filesystem.Grower](w),
				asOK[filesystem.Resizer](w),
			}
			for i, a := range axes {
				if has[i] != (s.mask&(1<<i) != 0) {
					t.Fatalf("%T: axis %s: wrapper answers %v, driver has %v", s.fsys, a.assert, has[i], !has[i])
				}
			}
			if mu, ok := Mutex(w); !ok || mu == nil {
				t.Errorf("%T: Mutex = %v, %v", s.fsys, mu, ok)
			}
			if _, ok := w.(interface{ Sync() error }); !ok {
				t.Errorf("%T: the wrapper has no Sync", s.fsys)
			}
			if has[0] {
				f, err := w.(filesystem.Opener).OpenFile("/x")
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := f.(filesystem.WritableFile); !ok || f.Size() != 42 {
					t.Errorf("%T: the handle lost WritableFile or Size", s.fsys)
				}
				_ = f.Close()
			}
			if has[1] {
				if err := w.(filesystem.Truncater).Truncate("/x", 0); err != nil {
					t.Error(err)
				}
			}
			if has[2] && w.(filesystem.LabelReader).Label() != "TEST" {
				t.Errorf("%T: Label lost", s.fsys)
			}
			if has[3] && !errors.Is(w.(filesystem.Labeller).SetLabel("x"), errSetLabel) {
				t.Errorf("%T: SetLabel did not reach the driver", s.fsys)
			}
			if has[4] {
				if _, err := w.(filesystem.TimesReader).Times("/x"); err != nil {
					t.Error(err)
				}
			}
			if has[5] {
				m := w.(filesystem.MetadataSetter)
				if !errors.Is(m.Chmod("/x", 0o644), errMeta) || !errors.Is(m.Chown("/x", 1, 1), errMeta) ||
					!errors.Is(m.Chtimes("/x", time.Time{}, time.Time{}), errMeta) {
					t.Errorf("%T: a metadata call did not reach the driver", s.fsys)
				}
			}
			if has[6] && !errors.Is(w.(filesystem.Symlinker).Symlink("/t", "/l"), errSymlink) {
				t.Errorf("%T: Symlink did not reach the driver", s.fsys)
			}
			if has[7] && !errors.Is(w.(filesystem.HardLinker).Link("/a", "/b"), errLink) {
				t.Errorf("%T: Link did not reach the driver", s.fsys)
			}
			if has[8] && !errors.Is(w.(filesystem.Grower).GrowTo(1<<20), errGrow) {
				t.Errorf("%T: GrowTo did not reach the driver", s.fsys)
			}
			if has[9] && !errors.Is(w.(filesystem.Resizer).Resize(1<<20), errResize) {
				t.Errorf("%T: Resize did not reach the driver", s.fsys)
			}
		}
	}
}

func asOK[T any](v any) bool { _, ok := v.(T); return ok }

// The five axes the first extraction dropped are the audit's finding: through
// the wrapper a driver that could create symlinks and hardlinks, set its label,
// grow or resize could not. Named, so a regression reads as what it is.
func TestTheWrapperKeepsSymlinkLinkLabelGrowResize(t *testing.T) {
	w := Lock(struct {
		plainFS
		mLabel
		mSetLabel
		mSymlink
		mLink
		mGrow
		mResize
	}{})
	if err := w.(filesystem.Symlinker).Symlink("/t", "/l"); !errors.Is(err, errSymlink) {
		t.Errorf("Symlink = %v", err)
	}
	if err := w.(filesystem.HardLinker).Link("/a", "/b"); !errors.Is(err, errLink) {
		t.Errorf("Link = %v", err)
	}
	if err := w.(filesystem.Labeller).SetLabel("x"); !errors.Is(err, errSetLabel) {
		t.Errorf("SetLabel = %v", err)
	}
	if err := w.(filesystem.Grower).GrowTo(1); !errors.Is(err, errGrow) {
		t.Errorf("GrowTo = %v", err)
	}
	if err := w.(filesystem.Resizer).Resize(1); !errors.Is(err, errResize) {
		t.Errorf("Resize = %v", err)
	}
}

// Each new axis takes the image's lock: a call in the driver while the caller
// holds the mutex would be a call outside it.
func TestTheNewAxesTakeTheLock(t *testing.T) {
	w := Lock(struct {
		plainFS
		mLabel
		mSetLabel
		mSymlink
		mLink
		mGrow
		mResize
	}{})
	mu, _ := Mutex(w)
	for name, call := range map[string]func(){
		"Symlink":  func() { _ = w.(filesystem.Symlinker).Symlink("/t", "/l") },
		"Link":     func() { _ = w.(filesystem.HardLinker).Link("/a", "/b") },
		"SetLabel": func() { _ = w.(filesystem.Labeller).SetLabel("x") },
		"GrowTo":   func() { _ = w.(filesystem.Grower).GrowTo(1) },
		"Resize":   func() { _ = w.(filesystem.Resizer).Resize(1) },
	} {
		mu.Lock()
		done := make(chan struct{})
		go func() { call(); close(done) }()
		select {
		case <-done:
			t.Errorf("%s ran while the caller held the wrapper's mutex", name)
		case <-time.After(20 * time.Millisecond):
		}
		mu.Unlock()
		<-done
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
