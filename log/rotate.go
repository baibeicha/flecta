package log

import (
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// rotator — файловый writer с ротацией по размеру и нумерованными бэкапами.
type rotator struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	backups  int
	compress bool

	f    *os.File
	size int64
}

func newRotator(path string, maxMB, backups int, compress bool) (*rotator, error) {
	if maxMB <= 0 {
		maxMB = 100
	}
	if backups <= 0 {
		backups = 5
	}
	r := &rotator{
		path:     path,
		maxBytes: int64(maxMB) << 20,
		backups:  backups,
		compress: compress,
	}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

// Права файлов и каталога: логи содержат токены, PII и DSN, поэтому доступ к
// ним не должен получать ни один локальный пользователь. 0o600 для файлов и
// 0o700 для каталога — как у private-key файлов.
const (
	logFileMode fs.FileMode = 0o600
	logDirMode  fs.FileMode = 0o700
)

func (r *rotator) open() error {
	if dir := filepath.Dir(r.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, logDirMode); err != nil {
			return err
		}
	}
	// #nosec G304 -- путь приходит из конфига логирования, не из запроса.
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, logFileMode)
	if err != nil {
		return err
	}
	// Файл, созданный прежней версией с 0644, подтягиваем к 0600.
	if err := f.Chmod(logFileMode); err != nil {
		_ = f.Close()
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	r.f = f
	r.size = fi.Size()
	return nil
}

func (r *rotator) backupPath(i int) string {
	if r.compress {
		return fmt.Sprintf("%s.%d.gz", r.path, i)
	}
	return fmt.Sprintf("%s.%d", r.path, i)
}

func (r *rotator) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return 0, os.ErrClosed
	}
	if r.size > 0 && r.size+int64(len(p)) > r.maxBytes {
		if err := r.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *rotator) rotate() error {
	if err := r.f.Close(); err != nil {
		return err
	}
	_ = os.Remove(r.backupPath(r.backups))
	for i := r.backups - 1; i >= 1; i-- {
		_ = os.Rename(r.backupPath(i), r.backupPath(i+1))
	}
	if r.compress {
		if err := gzipFile(r.path, r.backupPath(1)); err != nil {
			return err
		}
		if err := os.Remove(r.path); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if err := os.Rename(r.path, r.backupPath(1)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return r.open()
}

// Close закрывает файл.
func (r *rotator) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

func gzipFile(src, dst string) error {
	// #nosec G304 -- src/dst построены из пути лога в конфиге.
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	// os.Create дал бы 0666&umask (обычно 0644): бэкап лога обязан быть 0600.
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, logFileMode)
	if err != nil {
		return err
	}
	defer out.Close()
	if err := out.Chmod(logFileMode); err != nil {
		return err
	}

	zw := gzip.NewWriter(out)
	if _, err := io.Copy(zw, in); err != nil {
		_ = zw.Close()
		return err
	}
	return zw.Close()
}
