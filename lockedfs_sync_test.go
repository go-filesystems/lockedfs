// SPDX-License-Identifier: BSD-3-Clause

package lockedfs

import (
	"errors"
	"strings"
	"testing"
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
