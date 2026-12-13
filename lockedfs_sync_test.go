// SPDX-License-Identifier: BSD-3-Clause

package lockedfs

import (
	"errors"
	"os"
	"strings"
	"testing"

	filesystem "github.com/go-filesystems/interface"
)

// countingImage stands for the image file a driver writes through.
type countingImage struct {
	n   int
	err error
}

func (c *countingImage) Sync() error { c.n++; return c.err }

type syncer interface{ Sync() error }

// failOnceImage is an image whose fsync fails once and then succeeds, as the
// kernel does after an EIO (fsyncgate: the error is reported once, then
// forgotten, though the data that failed is not on the medium).
type failOnceImage struct{ n int }

func (f *failOnceImage) Sync() error {
	f.n++
	if f.n == 1 {
		return errors.New("EIO")
	}
	return nil
}

// The first failed image fsync is latched: every later Sync is refused with it,
// the image is not asked again, and a retried COMMIT or FLUSH is never told its
// data is durable. A new wrapper (the share reopened on reload) starts clean.
func TestLockedFSImageFsyncFailureIsSticky(t *testing.T) {
	img := &failOnceImage{}
	s := lockFSImage(plainFS{}, img).(syncer)
	first := s.Sync()
	if first == nil {
		t.Fatal("control: the first fsync did not fail")
	}
	for i := 0; i < 2; i++ {
		err := s.Sync()
		if err == nil || !strings.Contains(err.Error(), first.Error()) {
			t.Fatalf("Sync #%d after a failed fsync = %v, want the latched EIO", i+2, err)
		}
	}
	if img.n != 1 {
		t.Errorf("the image was fsynced %d times; a latched failure is not retried", img.n)
	}
	if err := lockFSImage(plainFS{}, &failOnceImage{n: 1}).(syncer).Sync(); err != nil {
		t.Errorf("a reopened share (new wrapper) did not start clean: %v", err)
	}
}

// ownSyncFS is a driver with a Sync of its own, as hfsplus's Volume is.
type ownSyncFS struct {
	plainFS
	n   int
	err error
}

func (o *ownSyncFS) Sync() error { o.n++; return o.err }

// flakySyncFS is a driver whose own Sync fails once and then succeeds, as a
// kernel fsync does after an EIO (fsyncgate).
type flakySyncFS struct {
	plainFS
	mOpen
	n int
}

func (f *flakySyncFS) Sync() error {
	f.n++
	if f.n == 1 {
		return errors.New("EIO from the driver")
	}
	return nil
}

// Audit L9: the driver's own Sync was returned without touching the latch, so a
// failed Sync followed by a retry acknowledged durability. It is latched now,
// on the filesystem's Sync and on a handle's Sync alike.
func TestDriverSyncFailureIsLatched(t *testing.T) {
	d := &flakySyncFS{}
	w := lockFSImage(d, nil)
	first := w.(syncer).Sync()
	if first == nil {
		t.Fatal("control: the driver's first Sync did not fail")
	}
	for i := 0; i < 2; i++ {
		if err := w.(syncer).Sync(); err == nil || !errors.Is(err, first) {
			t.Fatalf("retry #%d after a failed driver Sync = %v, want the latched error", i+1, err)
		}
	}
	if d.n != 1 {
		t.Errorf("the driver was synced %d times; a latched failure is not retried", d.n)
	}
	f, err := w.(filesystem.Opener).OpenFile("/x")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.(filesystem.WritableFile).Sync(); !errors.Is(err, first) {
		t.Errorf("a handle Sync after the driver's failed = %v, want the latched error", err)
	}
}

// A Sync on a closed image says nothing about the data: it is returned but not
// latched, on the filesystem's path as on a handle's.
func TestClosedImageSyncIsNotLatched(t *testing.T) {
	d := &ownSyncFS{err: os.ErrClosed}
	w := lockFSImage(d, nil).(syncer)
	if err := w.Sync(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Sync = %v", err)
	}
	d.err = nil
	if err := w.Sync(); err != nil {
		t.Errorf("Sync after a closed-image error = %v, want nil: it must not latch", err)
	}
}

// A failed handle Sync must also stop the filesystem's Sync when there is
// nothing else to sync (no driver Sync, no image): success there would be the
// same lie.
func TestHandleSyncFailureLatchesAFilesystemWithNothingToSync(t *testing.T) {
	boom := errors.New("EIO from the handle")
	w := Lock(struct {
		plainFS
		failSyncOpen
	}{plainFS{}, failSyncOpen{boom}})
	f, err := w.(filesystem.Opener).OpenFile("/x")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.(filesystem.WritableFile).Sync(); !errors.Is(err, boom) {
		t.Fatalf("control: handle Sync = %v", err)
	}
	if err := w.(syncer).Sync(); !errors.Is(err, boom) {
		t.Errorf("filesystem Sync after a failed handle Sync = %v, want the latched error", err)
	}
}

type failSyncOpen struct{ err error }

func (o failSyncOpen) OpenFile(string) (filesystem.File, error) {
	return failSyncFile{err: o.err}, nil
}

type failSyncFile struct {
	writableFile
	err error
}

func (f failSyncFile) Sync() error { return f.err }

// A driver with no Sync of its own is synced by fsyncing the image it writes
// through (fat32, exfat, ext4, ntfs, ufs write each change through to the file),
// and a failure is returned; a driver with a Sync keeps using its own, so the
// image is not synced twice; a share with no image (a directory) has nothing to
// sync.
func TestLockedFSSyncFsyncsTheImageOfADriverWithoutASync(t *testing.T) {
	img := &countingImage{}
	s := lockFSImage(plainFS{}, img).(syncer)
	if err := s.Sync(); err != nil || img.n != 1 {
		t.Fatalf("Sync = %v, image fsynced %d times, want nil and 1", err, img.n)
	}
	img.err = errors.New("EIO")
	if err := s.Sync(); !errors.Is(err, img.err) {
		t.Errorf("a failing image fsync was returned as %v", err)
	}

	img2 := &countingImage{}
	d := &ownSyncFS{}
	if err := lockFSImage(d, img2).(syncer).Sync(); err != nil || d.n != 1 || img2.n != 0 {
		t.Errorf("a driver with a Sync: err %v, driver synced %d, image fsynced %d; want nil, 1, 0", err, d.n, img2.n)
	}

	if err := lockFSImage(plainFS{}, nil).(syncer).Sync(); err != nil {
		t.Errorf("Sync with no image and no driver Sync = %v, want nil", err)
	}
}
