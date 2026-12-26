package settings

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/jsonx"
)

type fileOps struct {
	sync   func(*os.File) error
	rename func(from, to string) error
	write  func(ops fileOps, path string, content []byte) error
}

func defaultFileOps() fileOps {
	return fileOps{sync: (*os.File).Sync, rename: os.Rename, write: replaceFile}
}

func resolve(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	if target, err := os.Readlink(path); err == nil {
		if filepath.IsAbs(target) {
			return target
		}
		return filepath.Join(filepath.Dir(path), target)
	}
	return path
}

func replaceFile(ops fileOps, path string, content []byte) (err error) {
	target := resolve(path)
	tmp := filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".tmp")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	existing, statErr := os.Stat(target)
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = file.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err = file.Write(content); err != nil {
		return err
	}
	if statErr == nil {
		if err = keepOwner(file, existing); err != nil {
			return err
		}
	}
	if err = ops.sync(file); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = ops.rename(tmp, target); err != nil {
		return err
	}
	if dir, openErr := os.Open(filepath.Dir(target)); openErr == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func keepOwner(file *os.File, existing fs.FileInfo) error {
	created, err := file.Stat()
	if err != nil {
		return err
	}
	was, ok := existing.Sys().(*syscall.Stat_t)
	is, ok2 := created.Sys().(*syscall.Stat_t)
	if ok && ok2 && (was.Uid != is.Uid || was.Gid != is.Gid) {
		if err := file.Chown(int(was.Uid), int(was.Gid)); err != nil {
			return err
		}
	}
	return file.Chmod(private(existing.Mode()))
}

// private removes the access of everybody but the owner and the group, because the settings
// hold the Tesla tokens and the login.
func private(mode fs.FileMode) fs.FileMode { return mode.Perm() &^ 0o007 }

func (s *Store) makePrivate(path string) {
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() == private(info.Mode()) {
		return
	}
	if err := os.Chmod(path, private(info.Mode())); err != nil {
		s.log.Warnf("Other users of this computer can read %s: %v", path, err)
	}
}

func cannotBeSwapped(err error) bool {
	for _, code := range []syscall.Errno{syscall.EACCES, syscall.EPERM, syscall.EBUSY, syscall.EXDEV} {
		if errors.Is(err, code) {
			return true
		}
	}
	return false
}

// save writes data so that a crash leaves either the old or the new file. A truncated
// system.json would load as defaults, which turns off Basic Auth and the overload token.
// A file that is a bind mount of its own cannot be swapped, so that one is written in place.
func (s *Store) save(path string, data any) error {
	if s.damaged[path] {
		return damagedFile(path)
	}
	content, err := jsonx.Marshal(data, "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	err = s.files.write(s.files, path, content)
	if err == nil || !cannotBeSwapped(err) {
		return err
	}
	s.log.Warnf("Cannot replace %s (%v) — writing in place.", path, err)
	return os.WriteFile(path, content, 0o600)
}
