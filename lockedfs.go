// SPDX-License-Identifier: BSD-3-Clause

// Package lockedfs serialises a go-filesystems driver behind one mutex while
// keeping exactly the optional capabilities the driver had, and latches the
// first failed fsync of the image so a retry cannot report success
// (fsyncgate).
package lockedfs

//go:generate go test -run TestShapesAreGenerated -update .

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	filesystem "github.com/go-filesystems/interface"
)

// One image, three servers, one lock.
//
// A go-filesystems driver wraps a single *os.File and the interface promises
// NOTHING about concurrent path-based calls: only File.ReadAt and
// non-overlapping File.WriteAt are documented as safe. Every server in this
// family knows that and serialises the driver itself -- smb holds a lock for a
// whole command, webdav has an fsmu, nfs has an fsmu.
//
// Each of them holds ITS OWN lock, and none of them knows about the others.
// Serving one image over three protocols at once therefore has no common lock
// anywhere, which is a promise nobody made being relied on by three callers at
// once.
//
// MEASURED, so as not to overstate it: eight goroutines writing files through
// an UNWRAPPED fat32 driver, under -race, produce no race today -- its write
// path does not share the state that would show one. This wrapper is therefore
// insurance on a contract, not a reproduction of a defect: the interface says
// a driver need not be safe, ext4 and ntfs are not fat32, and a driver update
// is not a thing this program should have to re-audit.
//
// The optional capabilities are carried through rather than hidden: a driver
// that answers Opener gets a locked File back, and a driver whose File answers
// WritableFile keeps its positional writes -- the difference between those and
// the whole-file fallback was measured at ~70x, so losing them to a wrapper
// would be a performance defect disguised as safety.
type lockedFS struct {
	mu   *sync.Mutex
	fsys filesystem.Filesystem
	// img is the image file the driver reads and writes through, when there is
	// one: what Sync fsyncs for a driver with no Sync of its own.
	img interface{ Sync() error }
	// imgErr is the first error a sync of the image returned (the driver's own
	// Sync, the image's, or a handle's), kept for as long as this wrapper lives
	// (until the share's image is reopened). A retried fsync after an EIO can
	// succeed because the kernel reports the error once and forgets it
	// (fsyncgate), without the data that failed being on the medium, so it must
	// not be answered as durable. Guarded by mu.
	imgErr *error
}

// Lock wraps a driver so that every caller shares one lock. See lockFS.
func Lock(fsys filesystem.Filesystem) filesystem.Filesystem { return lockFS(fsys) }

// LockImage is Lock for a driver that reads and writes through img: a flush
// on a driver with no Sync of its own fsyncs img, and the first failure of
// that fsync (or of a handle's or the driver's Sync) is latched for the life
// of the wrapper. See lockFSImage.
func LockImage(fsys filesystem.Filesystem, img interface{ Sync() error }) filesystem.Filesystem {
	return lockFSImage(fsys, img)
}

// Mutex returns the one mutex behind a filesystem that Lock or LockImage
// returned, whatever capabilities it carries, and false for any other value. A
// caller that must run something exclusive with every call on the image (a
// driver setting that cannot run beside a mutator) takes it; it must not call
// back into the wrapper while holding it.
func Mutex(fsys filesystem.Filesystem) (*sync.Mutex, bool) {
	if l, ok := fsys.(interface{ lock() *sync.Mutex }); ok {
		return l.lock(), true
	}
	return nil, false
}

// lockFS wraps a driver so that every server shares one lock. It returns
// something that answers exactly the capabilities the driver answered: the ten
// optional axes (Opener, Truncater, LabelReader, Labeller, TimesReader,
// MetadataSetter, Symlinker, HardLinker, Grower, Resizer), each spelled as one
// of the shapes in shapes_gen.go.
func lockFS(fsys filesystem.Filesystem) filesystem.Filesystem { return lockFSImage(fsys, nil) }

// lockFSImage is lockFS for a driver that reads and writes through img (the
// share's image file): a client's flush on a driver with no Sync of its own
// fsyncs img. That is truthful for every image driver this program serves: fat32,
// exfat, ext4, ntfs and ufs write each change through to the file as it is made
// (none holds writes back in memory), and hfsplus has its own Sync, preferred.
// A directory share has no image, and its Sync stays nil.
func lockFSImage(fsys filesystem.Filesystem, img interface{ Sync() error }) filesystem.Filesystem {
	return newShape(lockedFS{mu: new(sync.Mutex), fsys: fsys, img: img, imgErr: new(error)}, fsys)
}

// lock is the one mutex of the image, reached through whichever shape wraps it.
func (l lockedFS) lock() *sync.Mutex { return l.mu }

// The Filesystem itself. Every method takes the lock and releases it: nothing
// here is held across a call into anything else, so this cannot deadlock with
// a server's own lock.
func (l lockedFS) Close() error { l.mu.Lock(); defer l.mu.Unlock(); return l.fsys.Close() }

// refused is what a Sync answers once the image's latch is set.
func refused(first error) error {
	return fmt.Errorf("an earlier fsync of the image failed, so its data cannot be reported durable until the share is reopened: %w", first)
}

// record sets the image's latch to the first failure of a sync and returns err
// as it came. The caller holds the image mutex. A sync on something that was
// closed says nothing about the image: latching it would fail every later sync
// on healthy handles.
func record(imgErr *error, err error) error {
	if err != nil && !errors.Is(err, os.ErrClosed) {
		*imgErr = err
	}
	return err
}

// Sync is what a client's flush reaches (SMB FLUSH, NFS COMMIT, SFTP
// fsync@openssh.com), under the image's lock: the driver's own Sync when it has
// one (hfsplus's Volume.Sync makes the work of the mounted and lazy durability
// levels durable), else an fsync of the image file the driver writes through, so
// the acknowledgement is truthful for fat32, exfat, ext4, ntfs and ufs too. With
// neither (a directory share) there is nothing to sync. In every case the
// image's latch is consulted first and set by the first failure, so no Sync of
// the image reports success after one failed.
func (l lockedFS) Sync() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if *l.imgErr != nil {
		return refused(*l.imgErr)
	}
	if s, ok := l.fsys.(interface{ Sync() error }); ok {
		return record(l.imgErr, s.Sync())
	}
	if l.img != nil {
		return record(l.imgErr, l.img.Sync())
	}
	return nil
}

func (l lockedFS) ReadFile(p string) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fsys.ReadFile(p)
}

func (l lockedFS) ListDir(p string) ([]filesystem.DirEntry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fsys.ListDir(p)
}

func (l lockedFS) Stat(p string) (filesystem.Stat, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fsys.Stat(p)
}

func (l lockedFS) WriteFile(p string, data []byte, perm os.FileMode) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fsys.WriteFile(p, data, perm)
}

func (l lockedFS) ReadLink(p string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fsys.ReadLink(p)
}

func (l lockedFS) MkDir(p string, perm os.FileMode) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fsys.MkDir(p, perm)
}

func (l lockedFS) DeleteFile(p string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fsys.DeleteFile(p)
}

func (l lockedFS) DeleteDir(p string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fsys.DeleteDir(p)
}

func (l lockedFS) Rename(from, to string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fsys.Rename(from, to)
}

// The optional capabilities, each in its own type so the shapes in shapes_gen.go
// can assemble every combination. Each takes the one lock around the one call.
type lockedOpener struct {
	l  lockedFS
	up filesystem.Opener
}

func (o lockedOpener) OpenFile(p string) (filesystem.File, error) {
	o.l.mu.Lock()
	defer o.l.mu.Unlock()
	f, err := o.up.OpenFile(p)
	if err != nil {
		return nil, err
	}
	if w, ok := f.(filesystem.WritableFile); ok {
		return lockedWritableFile{o.l.mu, w, o.l.imgErr}, nil
	}
	return lockedFile{o.l.mu, f}, nil
}

type lockedTruncater struct {
	l  lockedFS
	up filesystem.Truncater
}

func (t lockedTruncater) Truncate(p string, n int64) error {
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	return t.up.Truncate(p, n)
}

type lockedLabel struct {
	l  lockedFS
	up filesystem.LabelReader
}

func (b lockedLabel) Label() string {
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	return b.up.Label()
}

// lockedSetLabel is the write half of Labeller. Labeller embeds LabelReader, so
// a driver that has it also has lockedLabel's axis: the two never collide, the
// read half is Label and this one is SetLabel.
type lockedSetLabel struct {
	l  lockedFS
	up filesystem.Labeller
}

func (b lockedSetLabel) SetLabel(label string) error {
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	return b.up.SetLabel(label)
}

// lockedTimes serialises Times with every other call on the image.
type lockedTimes struct {
	l  lockedFS
	up filesystem.TimesReader
}

func (t lockedTimes) Times(p string) (filesystem.FileTimes, error) {
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	return t.up.Times(p)
}

// lockedMeta serialises Chmod, Chown and Chtimes with every other call on the
// image. They write, and the lock is one mutex, so that is the exclusive one.
// It has been carried since smb v0.10.0: its SET_INFO calls Chtimes, so a
// wrapper that hid it made every image drop a client's access and write times.
type lockedMeta struct {
	l  lockedFS
	up filesystem.MetadataSetter
}

func (m lockedMeta) Chmod(p string, perm os.FileMode) error {
	m.l.mu.Lock()
	defer m.l.mu.Unlock()
	return m.up.Chmod(p, perm)
}

func (m lockedMeta) Chown(p string, uid, gid uint32) error {
	m.l.mu.Lock()
	defer m.l.mu.Unlock()
	return m.up.Chown(p, uid, gid)
}

func (m lockedMeta) Chtimes(p string, atime, mtime time.Time) error {
	m.l.mu.Lock()
	defer m.l.mu.Unlock()
	return m.up.Chtimes(p, atime, mtime)
}

// lockedSymlinker, lockedLinker, lockedGrower and lockedResizer carry the four
// write capabilities the first extraction forgot: a share served through the
// wrapper lost symlink and hardlink creation and growing, whatever the driver
// could do.
type lockedSymlinker struct {
	l  lockedFS
	up filesystem.Symlinker
}

func (s lockedSymlinker) Symlink(target, linkPath string) error {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	return s.up.Symlink(target, linkPath)
}

type lockedLinker struct {
	l  lockedFS
	up filesystem.HardLinker
}

func (h lockedLinker) Link(oldPath, newPath string) error {
	h.l.mu.Lock()
	defer h.l.mu.Unlock()
	return h.up.Link(oldPath, newPath)
}

type lockedGrower struct {
	l  lockedFS
	up filesystem.Grower
}

func (g lockedGrower) GrowTo(newSizeBytes int64) error {
	g.l.mu.Lock()
	defer g.l.mu.Unlock()
	return g.up.GrowTo(newSizeBytes)
}

type lockedResizer struct {
	l  lockedFS
	up filesystem.Resizer
}

func (r lockedResizer) Resize(newSize int64) error {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	return r.up.Resize(newSize)
}

// A file handle is locked too: ReadAt on a driver's File seeks the same
// underlying descriptor as every path-based call.
//
// A filesystem.HostFile (a handle that IS a host file, osfs's) is not carried:
// its Read and Seek move a descriptor position the lock cannot guard, and the
// interface says an image driver must not return one. It comes back as a
// plain File.
type lockedFile struct {
	mu *sync.Mutex
	up filesystem.File
}

func (f lockedFile) ReadAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up.ReadAt(p, off)
}
func (f lockedFile) Close() error { f.mu.Lock(); defer f.mu.Unlock(); return f.up.Close() }
func (f lockedFile) Size() int64  { f.mu.Lock(); defer f.mu.Unlock(); return f.up.Size() }

type lockedWritableFile struct {
	mu *sync.Mutex
	up filesystem.WritableFile
	// imgErr is the image's latch (see lockedFS.imgErr), shared with the
	// filesystem wrapper: a handle's own Sync that fails is recorded there, so a
	// later COMMIT or Sync on the same image cannot succeed on an fsync the
	// kernel has forgotten the error of (fsyncgate).
	imgErr *error
}

func (f lockedWritableFile) ReadAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up.ReadAt(p, off)
}
func (f lockedWritableFile) WriteAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up.WriteAt(p, off)
}
func (f lockedWritableFile) Truncate(n int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up.Truncate(n)
}

// Sync records the first failure in the image's latch, under the image mutex, and
// refuses once it is set: until the share is reopened, no Sync of this image
// (this handle's, another's, or the filesystem's) reports success.
func (f lockedWritableFile) Sync() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if *f.imgErr != nil {
		return refused(*f.imgErr)
	}
	return record(f.imgErr, f.up.Sync())
}
func (f lockedWritableFile) Close() error { f.mu.Lock(); defer f.mu.Unlock(); return f.up.Close() }
func (f lockedWritableFile) Size() int64  { f.mu.Lock(); defer f.mu.Unlock(); return f.up.Size() }
